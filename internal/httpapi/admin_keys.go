package httpapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/ops"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/usage"
)

func keyUsageSummaryMap(u usage.APIKeyUsageSummary) map[string]any {
	return map[string]any{
		"total_calls":   u.TotalCalls,
		"success_calls": u.SuccessCalls,
		"failed_calls":  u.FailedCalls,
	}
}

// handleAPIKeys 路由 GET|HEAD|POST /api/keys。
func (s *Server) handleAPIKeys(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		s.handleAPIKeysList(w, r)
	case http.MethodPost:
		s.handleAPIKeysCreate(w, r)
	default:
		s.methodNotAllowed(w, r)
	}
}

// handleAPIKeyByID 路由 PATCH|POST|DELETE /api/keys/{id}。
func (s *Server) handleAPIKeyByID(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPatch, http.MethodPost:
		s.handleAPIKeysUpdate(w, r)
	case http.MethodDelete:
		s.handleAPIKeysDelete(w, r)
	default:
		s.methodNotAllowed(w, r)
	}
}

type sqlAPIKeyUsageSummarizer interface {
	SummarizeByAPIKey(ctx context.Context) (map[string]usage.APIKeyUsageSummary, error)
}

func (s *Server) loadAPIKeyUsageSummaries(ctx context.Context) (map[string]usage.APIKeyUsageSummary, error) {
	if s != nil {
		s.runtimeMu.RLock()
		usageRepo := s.UsageRepo
		s.runtimeMu.RUnlock()
		if summarizer, ok := usageRepo.(sqlAPIKeyUsageSummarizer); ok && summarizer != nil {
			return summarizer.SummarizeByAPIKey(ctx)
		}
	}
	return usage.SummarizeByAPIKey(s.storage().LoadChannelUsage()), nil
}

// handleAPIKeysList 处理 GET|HEAD /api/keys：返回脱敏应用密钥列表及每把密钥独立的 usage_summary。
func (s *Server) handleAPIKeysList(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	if s.Keys == nil && s.domainNotReady(storage.DomainAuthKeys) {
		s.writeBusinessStorageNotReady(w, r, storage.DomainAuthKeys)
		return
	}
	usageMap, usageErr := s.loadAPIKeyUsageSummaries(r.Context())
	if usageErr != nil {
		s.writeAPIKeysReadError(w, r, usageErr)
		return
	}

	if s.Keys != nil {
		items, gen, err := s.Keys.List(r.Context())
		if err != nil {
			s.writeAPIKeysReadError(w, r, err)
			return
		}
		attachKeyUsageSummaries(items, usageMap)
		protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{
			"items":      items,
			"generation": gen,
		})
		return
	}

	items := make([]map[string]any, 0)
	for _, raw := range s.storage().LoadAuthKeys() {
		if item := auth.PublicAPIKey(s.registry(), raw); item != nil {
			items = append(items, item)
		}
	}
	attachKeyUsageSummaries(items, usageMap)
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{
		"items":      items,
		"generation": uint64(0),
	})
}

// handleAPIKeysCreate 处理 POST /api/keys：创建新应用密钥，完整明文 key 仅在本次响应返回一次。
func (s *Server) handleAPIKeysCreate(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	identity, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	create, meta, parseErr := parseAPIKeyCreate(r)
	if parseErr != nil {
		s.recordRejectedSyncAudit(r, identity, "keys", "key_create", "api_key", "", "", "invalid_request", "创建应用 API 密钥请求格式错误")
		s.writeAPIKeysError(w, r, http.StatusBadRequest, "invalid_request", parseErr.Error(), nil)
		return
	}
	if !s.apiKeysWriteReady(w, r) {
		return
	}
	_, isSQL := s.Keys.(*auth.SQLKeyRepository)
	auditCtx, txAudit, auditOK := s.beginSQLTxAudit(w, r, identity, isSQL, ops.SyncOperationInput{
		Module:         "keys",
		Action:         "key_create",
		TargetType:     "api_key",
		TargetLabel:    strings.TrimSpace(create.Name),
		ScopeKind:      ops.ScopeKindSingle,
		IdempotencyKey: meta.IdempotencyKey,
		RequestFingerprint: computeAuditRequestFingerprint("keys", "key_create", map[string]any{
			"name":             strings.TrimSpace(create.Name),
			"enabled":          create.Enabled,
			"allowed_channels": create.AllowedChannels,
			"allowed_routes":   create.AllowedRoutes,
			"ip_allow":         create.IPAllow,
			"ip_deny":          create.IPDeny,
		}),
		Summary: "创建应用 API 密钥",
	})
	if !auditOK {
		return
	}
	result, err := s.Keys.Create(auditCtx, create, meta, auth.Actor{ID: identity.ID})
	if err != nil {
		st, code := classifyAPIKeyWriteErr(err)
		txAudit.RecordFailure(r, err, st, code, "创建应用 API 密钥未完成")
		s.writeAPIKeysWriteError(w, r, err)
		return
	}
	txAudit.FinalizeFallback(w, r, result.Idempotent, ops.FinalizeSyncInput{
		Status:      ops.OpStatusSucceeded,
		TargetID:    cleanString(result.Item["id"]),
		TargetLabel: cleanString(result.Item["name"]),
		Diff: map[string]any{
			"name":       cleanString(result.Item["name"]),
			"key_prefix": cleanString(result.Item["key_prefix"]),
			"enabled":    result.Item["enabled"],
		},
		Summary: fmt.Sprintf("创建应用 API 密钥 %s", cleanString(result.Item["name"])),
	})
	s.enrichAPIKeyResultUsage(r.Context(), &result)
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, result)
}

// handleAPIKeysUpdate 处理 PATCH|POST /api/keys/{id}：修改名称、渠道范围、IP 名单或启停状态。
func (s *Server) handleAPIKeysUpdate(w http.ResponseWriter, r *http.Request) {
	identity, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	keyID := strings.TrimSpace(r.PathValue("id"))
	patch, meta, isValidationErr, parseErr := parseAPIKeyUpdate(r)
	if parseErr != nil {
		code := "invalid_request"
		if isValidationErr {
			code = "validation_error"
		}
		s.recordRejectedSyncAudit(r, identity, "keys", "key_update", "api_key", keyID, keyID, code, "更新应用 API 密钥校验未通过")
		s.writeAPIKeysError(w, r, http.StatusBadRequest, code, parseErr.Error(), nil)
		return
	}
	if len(patch.Fields) == 0 {
		s.recordRejectedSyncAudit(r, identity, "keys", "key_update", "api_key", keyID, keyID, "validation_error", "更新应用 API 密钥未包含有效修改字段")
		s.writeAPIKeysError(w, r, http.StatusBadRequest, "validation_error", "还没有检测到改动，请修改后再保存", nil)
		return
	}
	if !s.apiKeysWriteReady(w, r) {
		return
	}
	_, isSQL := s.Keys.(*auth.SQLKeyRepository)
	auditCtx, txAudit, auditOK := s.beginSQLTxAudit(w, r, identity, isSQL, ops.SyncOperationInput{
		Module:         "keys",
		Action:         "key_update",
		TargetType:     "api_key",
		TargetID:       keyID,
		TargetLabel:    keyID,
		ScopeKind:      ops.ScopeKindSingle,
		IdempotencyKey: meta.IdempotencyKey,
		RequestFingerprint: computeAuditRequestFingerprint("keys", "key_update", map[string]any{
			"key_id":           keyID,
			"fields":           patch.Fields,
			"name":             patch.Name,
			"enabled":          patch.Enabled,
			"allowed_channels": patch.Scope,
			"allowed_routes":   patch.AllowedRoutes,
			"ip_allow":         patch.IPAllow,
			"ip_deny":          patch.IPDeny,
		}),
		Summary: "更新应用 API 密钥 " + keyID,
	})
	if !auditOK {
		return
	}
	result, err := s.Keys.Update(auditCtx, keyID, patch, meta, auth.Actor{ID: identity.ID})
	if err != nil {
		st, code := classifyAPIKeyWriteErr(err)
		txAudit.RecordFailure(r, err, st, code, "更新应用 API 密钥未完成")
		s.writeAPIKeysWriteError(w, r, err)
		return
	}
	txAudit.FinalizeFallback(w, r, result.Idempotent, ops.FinalizeSyncInput{
		Status:      ops.OpStatusSucceeded,
		TargetID:    keyID,
		TargetLabel: cleanString(result.Item["name"]),
		Summary:     fmt.Sprintf("更新应用 API 密钥 %s", cleanString(result.Item["name"])),
	})
	s.enrichAPIKeyResultUsage(r.Context(), &result)
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, result)
}

// handleAPIKeyRotate 处理 POST /api/keys/{id}/rotate：轮换应用密钥，保留稳定 id 与历史用量归属不变。
func (s *Server) handleAPIKeyRotate(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		s.methodNotAllowed(w, r)
		return
	}
	identity, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	keyID := strings.TrimSpace(r.PathValue("id"))
	meta, parseErr := parseOptionalAPIKeyControlMeta(r)
	if parseErr != nil {
		s.recordRejectedSyncAudit(r, identity, "keys", "key_rotate", "api_key", keyID, keyID, "invalid_request", "轮换应用 API 密钥请求格式错误")
		s.writeAPIKeysError(w, r, http.StatusBadRequest, "invalid_request", parseErr.Error(), nil)
		return
	}
	if !s.apiKeysWriteReady(w, r) {
		return
	}
	_, isSQL := s.Keys.(*auth.SQLKeyRepository)
	auditCtx, txAudit, auditOK := s.beginSQLTxAudit(w, r, identity, isSQL, ops.SyncOperationInput{
		Module:             "keys",
		Action:             "key_rotate",
		TargetType:         "api_key",
		TargetID:           keyID,
		TargetLabel:        keyID,
		ScopeKind:          ops.ScopeKindSingle,
		IdempotencyKey:     meta.IdempotencyKey,
		RequestFingerprint: computeAuditRequestFingerprint("keys", "key_rotate", map[string]any{"key_id": keyID}),
		Summary:            "轮换应用 API 密钥 " + keyID,
	})
	if !auditOK {
		return
	}
	result, err := s.Keys.Rotate(auditCtx, keyID, meta, auth.Actor{ID: identity.ID})
	if err != nil {
		st, code := classifyAPIKeyWriteErr(err)
		txAudit.RecordFailure(r, err, st, code, "轮换应用 API 密钥未完成")
		s.writeAPIKeysWriteError(w, r, err)
		return
	}
	txAudit.FinalizeFallback(w, r, result.Idempotent, ops.FinalizeSyncInput{
		Status:      ops.OpStatusSucceeded,
		TargetID:    keyID,
		TargetLabel: cleanString(result.Item["name"]),
		Diff: map[string]any{
			"credential": map[string]any{"changed": true},
			"key_prefix": cleanString(result.Item["key_prefix"]),
		},
		Summary: fmt.Sprintf("轮换应用 API 密钥 %s", cleanString(result.Item["name"])),
	})
	s.enrichAPIKeyResultUsage(r.Context(), &result)
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, result)
}

// handleAPIKeysDelete 处理 DELETE /api/keys/{id}：删除指定应用密钥。
func (s *Server) handleAPIKeysDelete(w http.ResponseWriter, r *http.Request) {
	identity, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	keyID := strings.TrimSpace(r.PathValue("id"))
	meta, parseErr := parseOptionalAPIKeyControlMeta(r)
	if parseErr != nil {
		s.recordRejectedSyncAudit(r, identity, "keys", "key_delete", "api_key", keyID, keyID, "invalid_request", "删除应用 API 密钥请求格式错误")
		s.writeAPIKeysError(w, r, http.StatusBadRequest, "invalid_request", parseErr.Error(), nil)
		return
	}
	if !s.apiKeysWriteReady(w, r) {
		return
	}
	_, isSQL := s.Keys.(*auth.SQLKeyRepository)
	auditCtx, txAudit, auditOK := s.beginSQLTxAudit(w, r, identity, isSQL, ops.SyncOperationInput{
		Module:             "keys",
		Action:             "key_delete",
		TargetType:         "api_key",
		TargetID:           keyID,
		TargetLabel:        keyID,
		ScopeKind:          ops.ScopeKindSingle,
		IdempotencyKey:     meta.IdempotencyKey,
		RequestFingerprint: computeAuditRequestFingerprint("keys", "key_delete", map[string]any{"key_id": keyID}),
		Summary:            "删除应用 API 密钥 " + keyID,
	})
	if !auditOK {
		return
	}
	result, err := s.Keys.Delete(auditCtx, keyID, meta, auth.Actor{ID: identity.ID})
	if err != nil {
		st, code := classifyAPIKeyWriteErr(err)
		txAudit.RecordFailure(r, err, st, code, "删除应用 API 密钥未完成")
		s.writeAPIKeysWriteError(w, r, err)
		return
	}
	txAudit.FinalizeFallback(w, r, result.Idempotent, ops.FinalizeSyncInput{
		Status:      ops.OpStatusSucceeded,
		TargetID:    keyID,
		TargetLabel: keyID,
		Diff:        map[string]any{"deleted": true},
		Summary:     "删除应用 API 密钥 " + keyID,
	})
	s.enrichAPIKeyResultUsage(r.Context(), &result)
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, result)
}

func classifyAPIKeyWriteErr(err error) (status, code string) {
	if errors.Is(err, storage.ErrAuditIdempotencyConflict) {
		return ops.OpStatusRejected, "idempotency_conflict"
	}
	var generation *auth.GenerationConflictError
	if errors.As(err, &generation) {
		return ops.OpStatusRejected, "generation_conflict"
	}
	var idemConflict *auth.IdempotencyConflictError
	if errors.As(err, &idemConflict) {
		return ops.OpStatusRejected, "idempotency_conflict"
	}
	var replay *auth.SecretReplayUnavailableError
	if errors.As(err, &replay) {
		return ops.OpStatusRejected, "secret_replay_unavailable"
	}
	var notFound *auth.NotFoundError
	if errors.As(err, &notFound) {
		return ops.OpStatusRejected, "not_found"
	}
	var validation *auth.ValidationError
	if errors.As(err, &validation) {
		return ops.OpStatusRejected, "validation_error"
	}
	var unavailable *auth.KeyUnavailableError
	if errors.As(err, &unavailable) {
		return ops.OpStatusFailed, "api_keys_unavailable"
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return ops.OpStatusFailed, "cancelled"
	}
	return ops.OpStatusFailed, "api_keys_write_failed"
}

func (s *Server) enrichAPIKeyResultUsage(ctx context.Context, result *auth.APIKeyResult) {
	if result == nil {
		return
	}
	usageMap, err := s.loadAPIKeyUsageSummaries(ctx)
	if err != nil {
		usageMap = map[string]usage.APIKeyUsageSummary{}
	}
	if result.Item != nil {
		id := cleanString(result.Item["id"])
		result.Item["usage_summary"] = keyUsageSummaryMap(usageMap[id])
	}
	attachKeyUsageSummaries(result.Items, usageMap)
}

func attachKeyUsageSummaries(items []map[string]any, usageMap map[string]usage.APIKeyUsageSummary) {
	for _, item := range items {
		if item == nil {
			continue
		}
		id := cleanString(item["id"])
		item["usage_summary"] = keyUsageSummaryMap(usageMap[id])
	}
}

func (s *Server) apiKeysWriteReady(w http.ResponseWriter, r *http.Request) bool {
	if s != nil && s.Keys != nil {
		return true
	}
	if s != nil && s.domainNotReady(storage.DomainAuthKeys) {
		s.writeBusinessStorageNotReady(w, r, storage.DomainAuthKeys)
		return false
	}
	if s != nil && s.storage() != nil && !storage.JSONCompatible(s.storage().Backend().Type) {
		s.writeAPIKeysError(w, r, http.StatusServiceUnavailable, "storage_backend_unsupported",
			"API 密钥写入仅支持 JSON 存储后端", nil)
		return false
	}
	s.writeAPIKeysError(w, r, http.StatusServiceUnavailable, "write_not_enabled",
		"API 密钥写入未启用：仓库未装配", nil)
	return false
}

func (s *Server) writeAPIKeysWriteError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, storage.ErrAuditIdempotencyConflict) {
		s.writeAPIKeysError(w, r, http.StatusConflict, "idempotency_conflict", "相同的幂等键已用于不同参数的请求", nil)
		return
	}
	if errors.Is(err, storage.ErrAuditUnavailable) {
		s.writeAuditUnavailable(w, r)
		return
	}
	var generation *auth.GenerationConflictError
	if errors.As(err, &generation) {
		s.writeAPIKeysError(w, r, http.StatusConflict, "generation_conflict", generation.Error(), &generation.Current)
		return
	}
	var idemConflict *auth.IdempotencyConflictError
	if errors.As(err, &idemConflict) {
		s.writeAPIKeysError(w, r, http.StatusConflict, "idempotency_conflict", idemConflict.Error(), nil)
		return
	}
	var replay *auth.SecretReplayUnavailableError
	if errors.As(err, &replay) {
		s.writeAPIKeysError(w, r, http.StatusConflict, "secret_replay_unavailable",
			"该请求已提交过：密钥明文仅在首次成功响应返回一次，不可重放", &replay.CurrentGeneration)
		return
	}
	var notFound *auth.NotFoundError
	if errors.As(err, &notFound) {
		s.writeAPIKeysError(w, r, http.StatusNotFound, "not_found", notFound.Message, nil)
		return
	}
	var validation *auth.ValidationError
	if errors.As(err, &validation) {
		s.writeAPIKeysError(w, r, http.StatusBadRequest, "validation_error", validation.Message, nil)
		return
	}
	var unavailable *auth.KeyUnavailableError
	if errors.As(err, &unavailable) {
		s.writeAPIKeysError(w, r, http.StatusServiceUnavailable, "api_keys_unavailable",
			"API 密钥持久化状态无法确认，写入已安全关闭", nil)
		return
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		s.writeAPIKeysError(w, r, http.StatusServiceUnavailable, "cancelled", "API 密钥写入已取消", nil)
		return
	}
	if s.Logger != nil {
		s.Logger.Error(map[string]any{"event": "api_keys_write_failed"})
	}
	s.writeAPIKeysError(w, r, http.StatusInternalServerError, "api_keys_write_failed", "API 密钥写入失败，请稍后重试", nil)
}

func (s *Server) writeAPIKeysReadError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		s.writeAPIKeysError(w, r, http.StatusServiceUnavailable, "cancelled", "API 密钥读取已取消", nil)
		return
	}
	if s.Logger != nil {
		s.Logger.Error(map[string]any{"event": "api_keys_read_failed"})
	}
	s.writeAPIKeysError(w, r, http.StatusInternalServerError, "api_keys_read_failed", "API 密钥数据读取失败，请检查存储文件", nil)
}

func (s *Server) writeAPIKeysError(w http.ResponseWriter, r *http.Request, status int, code, message string, generation *uint64) {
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

func parseAPIKeyCreate(r *http.Request) (auth.APIKeyCreate, auth.DomainWriteMeta, error) {
	var raw map[string]any
	meta, err := readAPIKeyRequiredBody(r, &raw)
	if err != nil {
		return auth.APIKeyCreate{}, meta, err
	}
	if _, hasRole := raw["role"]; hasRole {
		return auth.APIKeyCreate{}, meta, errors.New("不支持设置 role 字段：API 密钥为无角色独立应用凭据")
	}
	create := auth.APIKeyCreate{}
	if nameValue, ok := raw["name"]; ok && nameValue != nil {
		name, isString := nameValue.(string)
		if !isString {
			return create, meta, errors.New("name 字段必须是字符串")
		}
		create.Name = name
	}
	if enabledValue, ok := raw["enabled"]; ok && enabledValue != nil {
		enabled, isBool := enabledValue.(bool)
		if !isBool {
			return create, meta, errors.New("enabled 字段必须是布尔值")
		}
		create.Enabled = &enabled
	}
	if scopeValue, ok := raw["allowed_channels"]; ok {
		create.AllowedChannels = scopeValue
	}
	if routesValue, ok := raw["allowed_routes"]; ok {
		create.AllowedRoutes = routesValue
	}
	if allowValue, ok := raw["ip_allow"]; ok {
		list, err := parseStrictRawIPSlice("ip_allow", allowValue)
		if err != nil {
			return create, meta, err
		}
		create.IPAllow = list
	}
	if denyValue, ok := raw["ip_deny"]; ok {
		list, err := parseStrictRawIPSlice("ip_deny", denyValue)
		if err != nil {
			return create, meta, err
		}
		create.IPDeny = list
	}
	return create, meta, nil
}

func parseAPIKeyUpdate(r *http.Request) (auth.APIKeyPatch, auth.DomainWriteMeta, bool, error) {
	var raw map[string]any
	meta, err := readAPIKeyRequiredBody(r, &raw)
	if err != nil {
		return auth.APIKeyPatch{}, meta, false, err
	}
	if _, hasRole := raw["role"]; hasRole {
		return auth.APIKeyPatch{}, meta, true, errors.New("不支持修改 role 字段：API 密钥为无角色独立应用凭据")
	}
	if _, hasKey := raw["key"]; hasKey {
		return auth.APIKeyPatch{}, meta, true, errors.New("不支持提交自定义密钥明文，请使用轮换接口 POST /api/keys/{id}/rotate")
	}
	patch := auth.APIKeyPatch{Fields: map[string]bool{}}
	if nameValue, ok := raw["name"]; ok && nameValue != nil {
		name, isString := nameValue.(string)
		if !isString {
			return patch, meta, false, errors.New("name 字段必须是字符串")
		}
		patch.Name = &name
		patch.Fields["name"] = true
	}
	if enabledValue, ok := raw["enabled"]; ok && enabledValue != nil {
		enabled, isBool := enabledValue.(bool)
		if !isBool {
			return patch, meta, false, errors.New("enabled 字段必须是布尔值")
		}
		patch.Enabled = &enabled
		patch.Fields["enabled"] = true
	}
	if scopeValue, ok := raw["allowed_channels"]; ok {
		patch.Scope = scopeValue
		patch.Fields["allowed_channels"] = true
	}
	if routesValue, ok := raw["allowed_routes"]; ok {
		patch.AllowedRoutes = routesValue
		patch.Fields["allowed_routes"] = true
	}
	if allowValue, ok := raw["ip_allow"]; ok {
		list, err := parseStrictRawIPSlice("ip_allow", allowValue)
		if err != nil {
			return patch, meta, true, err
		}
		patch.IPAllow = list
		patch.Fields["ip_allow"] = true
	}
	if denyValue, ok := raw["ip_deny"]; ok {
		list, err := parseStrictRawIPSlice("ip_deny", denyValue)
		if err != nil {
			return patch, meta, true, err
		}
		patch.IPDeny = list
		patch.Fields["ip_deny"] = true
	}
	return patch, meta, false, nil
}

func parseOptionalAPIKeyControlMeta(r *http.Request) (auth.DomainWriteMeta, error) {
	if r == nil || r.Body == nil {
		return auth.DomainWriteMeta{}, nil
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		return auth.DomainWriteMeta{}, fmt.Errorf("读取请求体失败：%v", err)
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return auth.DomainWriteMeta{}, nil
	}
	var raw map[string]any
	if err := jsonio.Unmarshal(body, &raw); err != nil || raw == nil {
		return auth.DomainWriteMeta{}, fmt.Errorf("请求体必须是 JSON 对象：%v", err)
	}
	return apiKeyWriteMetaFrom(raw)
}

func readAPIKeyRequiredBody(r *http.Request, out *map[string]any) (auth.DomainWriteMeta, error) {
	if r == nil || r.Body == nil {
		return auth.DomainWriteMeta{}, errors.New("请求体不能为空")
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		return auth.DomainWriteMeta{}, fmt.Errorf("读取请求体失败：%v", err)
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return auth.DomainWriteMeta{}, errors.New("请求体不能为空")
	}
	var raw map[string]any
	if err := jsonio.Unmarshal(body, &raw); err != nil {
		return auth.DomainWriteMeta{}, fmt.Errorf("请求体必须是 JSON 对象：%v", err)
	}
	if raw == nil {
		return auth.DomainWriteMeta{}, errors.New("请求体必须是 JSON 对象")
	}
	*out = raw
	return apiKeyWriteMetaFrom(raw)
}

func apiKeyWriteMetaFrom(raw map[string]any) (auth.DomainWriteMeta, error) {
	meta := auth.DomainWriteMeta{}
	if genValue, ok := raw["expected_generation"]; ok {
		gen, err := parseUint64(genValue)
		if err != nil {
			return meta, fmt.Errorf("expected_generation 必须是非负整数：%v", err)
		}
		meta.ExpectedGeneration = &gen
	}
	if keyValue, ok := raw["idempotency_key"]; ok && keyValue != nil {
		keyStr, isStr := keyValue.(string)
		if !isStr {
			return meta, errors.New("idempotency_key 字段必须是字符串")
		}
		meta.IdempotencyKey = strings.TrimSpace(keyStr)
	}
	return meta, nil
}
