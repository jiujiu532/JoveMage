package httpapi

// 本文件实现 Phase C3a Auth Users 域 HTTP 写 handler：
// POST /api/auth/users（create）与 POST|DELETE /api/auth/users/{key_id}（update/delete）。
//
// 与 C1 Settings / C2 Proxy 写一致：
//   - 统一 owner gate（control.Manager.WithWrite(control.DomainAuthUsers, ...)），
//     Control 未装配 / owner 未 active+go / flag 关闭时返回 503 write_not_enabled；
//     AuthUsers 仓库未装配且存储后端非 JSON 时返回 503 storage_backend_unsupported。
//   - 先 RequireAdmin，再解析/校验 body（malformed JSON 即使 flag 关闭也返回 400），
//     再调用唯一 domain service；update 空 patch 返回 400 不写盘、不要求 owner。
//   - 错误映射为非 /v1 的 {"detail": {...}} envelope：generation/idempotency/
//     secret_replay 冲突 → 409；业务校验 → 400；key 不存在 → 404；取消 → 503；
//     其余 → 500（500 不回显内部路径）。
//
// 安全约束：
//   - raw key 仅在首次 create 成功响应返回；update 的 key 由管理员在请求中提供，
//     服务只保存 hash，响应不回显。secret-bearing create 的幂等重放 → 409
//     secret_replay_unavailable。
//   - create/update/delete 只管理 role=user；外部预置 stored admin 返回 404。

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/control"
	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/state"
	"github.com/jiujiu532/jovemage/internal/storage"
)

// handleAuthUsersList 兼容 Python GET /api/auth/users：只返回 role=user 密钥的公开投影。
// 若 AuthUsers 写仓库已装配，读路径也复用其严格 reload/fail-closed 语义，避免 GET
// 在损坏文件时把数据误报为空列表；只读/非 JSON fallback 仍使用现有 reader。
// 投影不含 key_hash 或任何明文 key/token。
func (s *Server) handleAuthUsersList(w http.ResponseWriter, r *http.Request) {
	if _, err := auth.RequireAdmin(s.Config, r, s.storage()); err != nil {
		protocol.WriteError(w, r, err.Status, err.Detail)
		return
	}
	if s.AuthUsers != nil {
		items, _, err := s.AuthUsers.List(r.Context())
		if err != nil {
			s.writeAuthUsersReadError(w, r, err)
			return
		}
		protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{"items": items})
		return
	}
	items := make([]map[string]any, 0)
	for _, raw := range s.storage().LoadAuthKeys() {
		if item := auth.PublicUserKey(s.registry(), raw); item != nil {
			items = append(items, item)
		}
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{"items": items})
}

// handleAuthUsersCreate 处理 POST /api/auth/users：创建 role=user 密钥。
func (s *Server) handleAuthUsersCreate(w http.ResponseWriter, r *http.Request) {
	identity, err := auth.RequireAdmin(s.Config, r, s.storage())
	if err != nil {
		protocol.WriteError(w, r, err.Status, err.Detail)
		return
	}
	actor := auth.Actor{ID: identity.ID}

	create, meta, parseErr := parseAuthUserCreate(r)
	if parseErr != nil {
		s.writeAuthUsersError(w, r, http.StatusBadRequest, "invalid_request", parseErr.Error(), nil)
		return
	}
	if !s.authUsersWriteReady(w, r) {
		return
	}
	var result auth.AuthUserResult
	gateErr := s.Control.WithWrite(control.DomainAuthUsers, r.Context(), func(ctx context.Context) error {
		var innerErr error
		result, innerErr = s.AuthUsers.Create(ctx, create, meta, actor)
		return innerErr
	})
	if gateErr != nil {
		s.handleAuthUsersGateError(w, r, gateErr)
		return
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, result)
}

// handleAPIAuthUsersByID 兼容 Python POST|DELETE /api/auth/users/{key_id}。
func (s *Server) handleAPIAuthUsersByID(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		s.handleAuthUsersUpdate(w, r)
	case http.MethodDelete:
		s.handleAuthUsersDelete(w, r)
	default:
		s.methodNotAllowed(w, r)
	}
}

// handleAuthUsersUpdate 处理 POST /api/auth/users/{key_id}：更新 role=user 密钥。
func (s *Server) handleAuthUsersUpdate(w http.ResponseWriter, r *http.Request) {
	keyID := r.PathValue("key_id")
	identity, err := auth.RequireAdmin(s.Config, r, s.storage())
	if err != nil {
		protocol.WriteError(w, r, err.Status, err.Detail)
		return
	}
	actor := auth.Actor{ID: identity.ID}

	patch, meta, parseErr := parseAuthUserUpdate(r)
	if parseErr != nil {
		s.writeAuthUsersError(w, r, http.StatusBadRequest, "invalid_request", parseErr.Error(), nil)
		return
	}
	// 空 patch：不写盘、不要求 owner gate（对齐 Python「还没有检测到改动」）。
	if len(patch.Fields) == 0 {
		s.writeAuthUsersError(w, r, http.StatusBadRequest, "validation_error", "还没有检测到改动，请修改后再保存", nil)
		return
	}
	if !s.authUsersWriteReady(w, r) {
		return
	}
	var result auth.AuthUserResult
	gateErr := s.Control.WithWrite(control.DomainAuthUsers, r.Context(), func(ctx context.Context) error {
		var innerErr error
		result, innerErr = s.AuthUsers.Update(ctx, keyID, patch, meta, actor)
		return innerErr
	})
	if gateErr != nil {
		s.handleAuthUsersGateError(w, r, gateErr)
		return
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, result)
}

// handleAuthUsersDelete 处理 DELETE /api/auth/users/{key_id}：删除 role=user 密钥。
func (s *Server) handleAuthUsersDelete(w http.ResponseWriter, r *http.Request) {
	keyID := r.PathValue("key_id")
	identity, err := auth.RequireAdmin(s.Config, r, s.storage())
	if err != nil {
		protocol.WriteError(w, r, err.Status, err.Detail)
		return
	}
	actor := auth.Actor{ID: identity.ID}

	meta, parseErr := parseAuthUserDeleteMeta(r)
	if parseErr != nil {
		s.writeAuthUsersError(w, r, http.StatusBadRequest, "invalid_request", parseErr.Error(), nil)
		return
	}
	if !s.authUsersWriteReady(w, r) {
		return
	}
	var result auth.AuthUserResult
	gateErr := s.Control.WithWrite(control.DomainAuthUsers, r.Context(), func(ctx context.Context) error {
		var innerErr error
		result, innerErr = s.AuthUsers.Delete(ctx, keyID, meta, actor)
		return innerErr
	})
	if gateErr != nil {
		s.handleAuthUsersGateError(w, r, gateErr)
		return
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, result)
}

// authUsersWriteReady 校验写入口可用的 owner/backend 前提；不满足时写出错误并返回 false。
func (s *Server) authUsersWriteReady(w http.ResponseWriter, r *http.Request) bool {
	if s.Control == nil || s.Control.Owner(control.DomainAuthUsers) == nil {
		// Control 未装配，或已装配但不含 auth_users 域（部分域 manager）：
		// 统一按「未启用」处理，避免 WithWrite 的 unknown-domain 错误落成 500。
		s.writeAuthUsersError(w, r, http.StatusServiceUnavailable, "write_not_enabled",
			"Auth Users 写入未启用：控制面未装配（owner 未激活或 Go 写 flag 关闭）", nil)
		return false
	}
	if s.AuthUsers == nil {
		if s.storage() != nil && !storage.JSONCompatible(s.storage().Backend().Type) {
			s.writeAuthUsersError(w, r, http.StatusServiceUnavailable, "storage_backend_unsupported",
				"Auth Users 写入仅支持 JSON 存储后端", nil)
			return false
		}
		s.writeAuthUsersError(w, r, http.StatusServiceUnavailable, "write_not_enabled",
			"Auth Users 写入未启用：owner 未激活或 Go 写 flag 关闭", nil)
		return false
	}
	return true
}

// handleAuthUsersGateError 处理 control.WithWrite 返回的错误。
func (s *Server) handleAuthUsersGateError(w http.ResponseWriter, r *http.Request, gateErr error) {
	var denied *state.WriteDeniedError
	if errors.As(gateErr, &denied) {
		s.writeAuthUsersError(w, r, http.StatusServiceUnavailable, "write_not_enabled",
			"Auth Users 写入未启用：owner 未激活或 Go 写 flag 关闭", nil)
		return
	}
	if errors.Is(gateErr, context.Canceled) || errors.Is(gateErr, context.DeadlineExceeded) {
		s.writeAuthUsersError(w, r, http.StatusServiceUnavailable, "cancelled", "Auth Users 写入已取消", nil)
		return
	}
	s.writeAuthUsersUpdateError(w, r, gateErr)
}

// writeAuthUsersUpdateError 把 AuthUserRepository 写返回的错误映射为 HTTP 语义。
func (s *Server) writeAuthUsersUpdateError(w http.ResponseWriter, r *http.Request, err error) {
	var generation *auth.GenerationConflictError
	if errors.As(err, &generation) {
		s.writeAuthUsersError(w, r, http.StatusConflict, "generation_conflict", generation.Error(), &generation.Current)
		return
	}
	var idemConflict *auth.IdempotencyConflictError
	if errors.As(err, &idemConflict) {
		s.writeAuthUsersError(w, r, http.StatusConflict, "idempotency_conflict", idemConflict.Error(), nil)
		return
	}
	var replay *auth.SecretReplayUnavailableError
	if errors.As(err, &replay) {
		s.writeAuthUsersError(w, r, http.StatusConflict, "secret_replay_unavailable",
			"该创建请求已提交过：密钥只在首次响应返回，请用新的密钥名称重新创建", &replay.CurrentGeneration)
		return
	}
	var notFound *auth.NotFoundError
	if errors.As(err, &notFound) {
		s.writeAuthUsersError(w, r, http.StatusNotFound, "not_found", notFound.Message, nil)
		return
	}
	var validation *auth.ValidationError
	if errors.As(err, &validation) {
		s.writeAuthUsersError(w, r, http.StatusBadRequest, "validation_error", validation.Message, nil)
		return
	}
	var stale *auth.StaleAuthKeysError
	if errors.As(err, &stale) {
		s.writeAuthUsersError(w, r, http.StatusConflict, "stale_auth_keys",
			"Auth Users 数据已被外部修改，请刷新后重试", nil)
		return
	}
	var unavailable *auth.AuthFenceUnavailableError
	if errors.As(err, &unavailable) {
		s.writeAuthUsersError(w, r, http.StatusServiceUnavailable, "auth_users_unavailable",
			"Auth Users 持久化状态无法确认，写入已安全关闭", nil)
		return
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		s.writeAuthUsersError(w, r, http.StatusServiceUnavailable, "cancelled", "Auth Users 写入已取消", nil)
		return
	}
	// 500 不回显内部错误/绝对路径，仅记录日志供诊断。
	if s.Logger != nil {
		s.Logger.Error(map[string]any{"event": "auth_users_write_failed", "error": err.Error()})
	}
	s.writeAuthUsersError(w, r, http.StatusInternalServerError, "auth_users_write_failed", "Auth Users 写入失败，请稍后重试", nil)
}

// writeAuthUsersReadError 把 AuthUserRepository 读（List）返回的错误映射为 HTTP
// 语义。读路径只可能返回取消或数据损坏错误；损坏文件是 fail-closed 的 500，使用
// 读语义 code，避免把 GET 读失败误报成「写入失败」。
func (s *Server) writeAuthUsersReadError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		s.writeAuthUsersError(w, r, http.StatusServiceUnavailable, "cancelled", "Auth Users 读取已取消", nil)
		return
	}
	if s.Logger != nil {
		s.Logger.Error(map[string]any{"event": "auth_users_read_failed", "error": err.Error()})
	}
	s.writeAuthUsersError(w, r, http.StatusInternalServerError, "auth_users_read_failed", "Auth Users 数据读取失败，请检查存储文件", nil)
}

// writeAuthUsersError 输出非 /v1 的 {"detail": {...}} 错误体（对齐 Settings/Proxy 写错误）。
func (s *Server) writeAuthUsersError(w http.ResponseWriter, r *http.Request, status int, code, message string, generation *uint64) {
	detail := map[string]any{
		"error": message,
		"code":  code,
	}
	if generation != nil {
		detail["generation"] = *generation // 保留 C1/C2 兼容字段
		detail["current_generation"] = *generation
	}
	protocol.WriteJSONFor(w, r.Method, status, map[string]any{"detail": detail})
}

// parseAuthUserCreate 解析 POST /api/auth/users 请求体
// （对齐 Vue：{name, allowed_channels?} + expected_generation/idempotency_key 元信息）。
func parseAuthUserCreate(r *http.Request) (auth.AuthUserCreate, auth.DomainWriteMeta, error) {
	var raw map[string]any
	meta, err := readAuthWriteBody(r, &raw)
	if err != nil {
		return auth.AuthUserCreate{}, meta, err
	}
	create := auth.AuthUserCreate{}
	if nameValue, ok := raw["name"]; ok && nameValue != nil {
		name, isString := nameValue.(string)
		if !isString {
			return create, meta, fmt.Errorf("name 字段必须是字符串")
		}
		create.Name = name
	}
	if scopeValue, ok := raw["allowed_channels"]; ok {
		create.AllowedChannels = scopeValue
	}
	return create, meta, nil
}

// parseAuthUserUpdate 解析 POST /api/auth/users/{key_id} 请求体，使用字段存在 bitmap
// 区分「未传」与显式 null/[]：name/enabled/key 仅在非 null 时纳入；allowed_channels
// 只要显式提供即纳入（null/[] = 全部渠道）。
func parseAuthUserUpdate(r *http.Request) (auth.AuthUserPatch, auth.DomainWriteMeta, error) {
	var raw map[string]any
	meta, err := readAuthWriteBody(r, &raw)
	if err != nil {
		return auth.AuthUserPatch{}, meta, err
	}
	patch := auth.AuthUserPatch{Fields: map[string]bool{}}
	if nameValue, ok := raw["name"]; ok && nameValue != nil {
		name, isString := nameValue.(string)
		if !isString {
			return patch, meta, fmt.Errorf("name 字段必须是字符串")
		}
		patch.Name = &name
		patch.Fields["name"] = true
	}
	if enabledValue, ok := raw["enabled"]; ok && enabledValue != nil {
		enabled, isBool := enabledValue.(bool)
		if !isBool {
			return patch, meta, fmt.Errorf("enabled 字段必须是布尔值")
		}
		patch.Enabled = &enabled
		patch.Fields["enabled"] = true
	}
	if keyValue, ok := raw["key"]; ok && keyValue != nil {
		key, isString := keyValue.(string)
		if !isString {
			return patch, meta, fmt.Errorf("key 字段必须是字符串")
		}
		patch.Key = &key
		patch.Fields["key"] = true
	}
	if scopeValue, ok := raw["allowed_channels"]; ok {
		patch.Scope = scopeValue
		patch.Fields["allowed_channels"] = true
	}
	return patch, meta, nil
}

// parseAuthUserDeleteMeta 解析 DELETE 请求体（可空）：仅接受 expected_generation /
// idempotency_key 控制元信息，其余字段忽略。
func parseAuthUserDeleteMeta(r *http.Request) (auth.DomainWriteMeta, error) {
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
	return authWriteMetaFrom(raw)
}

// readAuthWriteBody 读取并解析 auth 写请求体（jsonio.Unmarshal 保留大数），同时解析
// expected_generation / idempotency_key 控制元信息。
func readAuthWriteBody(r *http.Request, out *map[string]any) (auth.DomainWriteMeta, error) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		return auth.DomainWriteMeta{}, fmt.Errorf("读取请求体失败：%v", err)
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return auth.DomainWriteMeta{}, fmt.Errorf("请求体不能为空")
	}
	var raw map[string]any
	if err := jsonio.Unmarshal(body, &raw); err != nil {
		return auth.DomainWriteMeta{}, fmt.Errorf("请求体必须是 JSON 对象：%v", err)
	}
	if raw == nil {
		return auth.DomainWriteMeta{}, fmt.Errorf("请求体必须是 JSON 对象")
	}
	*out = raw
	return authWriteMetaFrom(raw)
}

// authWriteMetaFrom 从 body 中提取写控制元信息（不写入 auth_keys.json）。
func authWriteMetaFrom(raw map[string]any) (auth.DomainWriteMeta, error) {
	meta := auth.DomainWriteMeta{}
	if genValue, ok := raw["expected_generation"]; ok {
		gen, err := parseUint64(genValue)
		if err != nil {
			return meta, fmt.Errorf("expected_generation 必须是正整数：%v", err)
		}
		meta.ExpectedGeneration = &gen
	}
	if keyValue, ok := raw["idempotency_key"]; ok {
		meta.IdempotencyKey = strings.TrimSpace(cleanString(keyValue))
	}
	return meta, nil
}
