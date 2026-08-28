package httpapi

// 本文件实现 Phase C2 Proxy 域 HTTP 写 handler：POST /api/proxy/profiles|groups
// （upsert）与 DELETE /api/proxy/profiles/{profile_id}|groups/{group_id}。
//
// 与 C1 Settings 写一致：
//   - 统一 owner gate（control.Manager.WithWrite(control.DomainProxy, ...)），
//     Control 未装配 / owner 未 active+go / flag 关闭时返回 503 write_not_enabled。
//   - 错误映射为非 /v1 的 {"detail": {...}} envelope：generation/idempotency/引用
//     冲突 → 409；业务校验 → 400；对象不存在 → 404；取消 → 503；其余 → 500
//     （500 不回显内部路径）。
//   - 写成功后重建内存注册表（reloadProxyRegistry），保证 /api/proxy 聚合与
//     runtime 投影与写状态同源。
//
// 兼容 Vue admin 客户端：saveProfile/saveGroup 发送 flat body
// （id/name/proxy|url/no_proxy|nodes/enabled/notes/create_only），
// deleteProfile/deleteGroup 走路径参数；响应包含 profile/profiles|group/groups 与
// deleted，供 Vue 直接回显。删除带引用保护（账号/账号组/默认出口/fallback/runtime
// 仍引用时拒绝，见 proxy.CheckDeleteReference）。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/control"
	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/state"
)

// handleAPIProxyProfileUpsert 处理 POST /api/proxy/profiles（创建或更新命名 profile）。
func (s *Server) handleAPIProxyProfileUpsert(w http.ResponseWriter, r *http.Request) {
	s.handleProxyUpsert(w, r, "profile")
}

// handleAPIProxyGroupUpsert 处理 POST /api/proxy/groups（创建或更新 proxy group）。
func (s *Server) handleAPIProxyGroupUpsert(w http.ResponseWriter, r *http.Request) {
	s.handleProxyUpsert(w, r, "group")
}

// handleProxyUpsert 是 profile/group upsert 的公共 handler。
func (s *Server) handleProxyUpsert(w http.ResponseWriter, r *http.Request, kind string) {
	identity, err := auth.RequireAdmin(s.Config, r, s.storage())
	if err != nil {
		protocol.WriteError(w, r, err.Status, err.Detail)
		return
	}
	actor := ""
	if identity != nil {
		actor = identity.ID
	}

	var (
		profileInput proxy.ProfileInput
		groupInput   proxy.GroupInput
		meta         config.ProxyWriteMeta
	)
	var parseErr error
	if kind == "profile" {
		profileInput, meta, parseErr = parseProxyProfileInput(r)
	} else {
		groupInput, meta, parseErr = parseProxyGroupInput(r)
	}
	if parseErr != nil {
		s.writeProxyError(w, r, http.StatusBadRequest, "invalid_request", parseErr.Error(), nil)
		return
	}

	if s.Control == nil {
		s.writeProxyError(w, r, http.StatusServiceUnavailable, "write_not_enabled",
			"Proxy 写入未启用：控制面未装配（owner 未激活或 Go 写 flag 关闭）", nil)
		return
	}

	var result config.ProxyUpdateResult
	gateErr := s.Control.WithWriteResource(control.DomainProxy, configResource(s.Config, control.DomainProxy), r.Context(), func(ctx context.Context) error {
		var innerErr error
		if kind == "profile" {
			result, innerErr = s.Config.UpsertProxyProfile(ctx, profileInput, meta, actor)
		} else {
			result, innerErr = s.Config.UpsertProxyGroup(ctx, groupInput, meta, actor)
		}
		return innerErr
	})
	if gateErr != nil {
		var denied *state.WriteDeniedError
		if errors.As(gateErr, &denied) {
			s.writeProxyError(w, r, http.StatusServiceUnavailable, "write_not_enabled",
				"Proxy 写入未启用：owner 未激活或 Go 写 flag 关闭", nil)
			return
		}
		if errors.Is(gateErr, context.Canceled) || errors.Is(gateErr, context.DeadlineExceeded) {
			s.writeProxyError(w, r, http.StatusServiceUnavailable, "cancelled", "Proxy 写入已取消", nil)
			return
		}
		s.writeProxyUpdateError(w, r, gateErr)
		return
	}
	s.reloadProxyRegistry()
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, result)
}

// handleAPIProxyProfileDelete 处理 DELETE /api/proxy/profiles/{profile_id}。
func (s *Server) handleAPIProxyProfileDelete(w http.ResponseWriter, r *http.Request) {
	s.handleProxyDelete(w, r, "profile", r.PathValue("profile_id"))
}

// handleAPIProxyGroupDelete 处理 DELETE /api/proxy/groups/{group_id}。
func (s *Server) handleAPIProxyGroupDelete(w http.ResponseWriter, r *http.Request) {
	s.handleProxyDelete(w, r, "group", r.PathValue("group_id"))
}

// handleProxyDelete 是 profile/group 删除的公共 handler。删除带引用保护：
// 仍被账号/账号组/默认出口/fallback/runtime proxy 引用时返回 409。
func (s *Server) handleProxyDelete(w http.ResponseWriter, r *http.Request, kind, id string) {
	if r.Method != http.MethodDelete {
		s.methodNotAllowed(w, r)
		return
	}
	identity, err := auth.RequireAdmin(s.Config, r, s.storage())
	if err != nil {
		protocol.WriteError(w, r, err.Status, err.Detail)
		return
	}
	actor := ""
	if identity != nil {
		actor = identity.ID
	}

	meta, parseErr := parseProxyDeleteMeta(r)
	if parseErr != nil {
		s.writeProxyError(w, r, http.StatusBadRequest, "invalid_request", parseErr.Error(), nil)
		return
	}

	if s.Control == nil {
		s.writeProxyError(w, r, http.StatusServiceUnavailable, "write_not_enabled",
			"Proxy 写入未启用：控制面未装配（owner 未激活或 Go 写 flag 关闭）", nil)
		return
	}

	accounts := s.storage().LoadAccounts()
	var result config.ProxyUpdateResult
	gateErr := s.Control.WithWriteResource(control.DomainProxy, configResource(s.Config, control.DomainProxy), r.Context(), func(ctx context.Context) error {
		var innerErr error
		if kind == "profile" {
			result, innerErr = s.Config.DeleteProxyProfile(ctx, id, accounts, meta, actor)
		} else {
			result, innerErr = s.Config.DeleteProxyGroup(ctx, id, accounts, meta, actor)
		}
		return innerErr
	})
	if gateErr != nil {
		var denied *state.WriteDeniedError
		if errors.As(gateErr, &denied) {
			s.writeProxyError(w, r, http.StatusServiceUnavailable, "write_not_enabled",
				"Proxy 写入未启用：owner 未激活或 Go 写 flag 关闭", nil)
			return
		}
		if errors.Is(gateErr, context.Canceled) || errors.Is(gateErr, context.DeadlineExceeded) {
			s.writeProxyError(w, r, http.StatusServiceUnavailable, "cancelled", "Proxy 写入已取消", nil)
			return
		}
		s.writeProxyUpdateError(w, r, gateErr)
		return
	}
	s.reloadProxyRegistry()
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, result)
}

// writeProxyUpdateError 把 config.Store proxy 写返回的错误映射为 HTTP 语义。
func (s *Server) writeProxyUpdateError(w http.ResponseWriter, r *http.Request, err error) {
	var stale *config.StaleConfigError
	if errors.As(err, &stale) {
		s.writeProxyError(w, r, http.StatusConflict, "stale_config",
			"Proxy 写入被拒绝：配置已被外部修改，需运维恢复配置基线后重试", nil)
		return
	}
	var generation *config.GenerationConflictError
	if errors.As(err, &generation) {
		s.writeProxyError(w, r, http.StatusConflict, "generation_conflict", generation.Error(), &generation.Current)
		return
	}
	var idemConflict *config.IdempotencyConflictError
	if errors.As(err, &idemConflict) {
		s.writeProxyError(w, r, http.StatusConflict, "idempotency_conflict", idemConflict.Error(), nil)
		return
	}
	var reference *proxy.ReferenceError
	if errors.As(err, &reference) {
		s.writeProxyError(w, r, http.StatusConflict, "reference_conflict", reference.Error(), nil)
		return
	}
	var notFound *config.ProxyNotFoundError
	if errors.As(err, &notFound) {
		s.writeProxyError(w, r, http.StatusNotFound, "not_found", notFound.Error(), nil)
		return
	}
	var validation *config.ProxyValidationError
	if errors.As(err, &validation) {
		s.writeProxyError(w, r, http.StatusBadRequest, "validation_error", validation.Error(), nil)
		return
	}
	var proxyValidation *proxy.ValidationError
	if errors.As(err, &proxyValidation) {
		s.writeProxyError(w, r, http.StatusBadRequest, "validation_error", proxyValidation.Error(), nil)
		return
	}
	var unavailable *config.ConfigUnavailableError
	if errors.As(err, &unavailable) {
		s.writeProxyError(w, r, http.StatusServiceUnavailable, "proxy_unavailable",
			"Proxy 写入暂不可用：存储恢复失败或状态不可验证", nil)
		return
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		s.writeProxyError(w, r, http.StatusServiceUnavailable, "cancelled", "Proxy 写入已取消", nil)
		return
	}
	// 500 不回显内部错误/绝对路径，仅记录日志供诊断。
	if s.Logger != nil {
		s.Logger.Error(map[string]any{"event": "proxy_write_failed", "error": err.Error()})
	}
	s.writeProxyError(w, r, http.StatusInternalServerError, "proxy_write_failed", "Proxy 写入失败，请稍后重试", nil)
}

// writeProxyError 输出非 /v1 的 {"detail": {...}} 错误体（对齐 Settings 写错误）。
func (s *Server) writeProxyError(w http.ResponseWriter, r *http.Request, status int, code, message string, generation *uint64) {
	detail := map[string]any{
		"error": message,
		"code":  code,
	}
	if generation != nil {
		detail["generation"] = *generation
	}
	protocol.WriteJSONFor(w, r.Method, status, map[string]any{"detail": detail})
}

// parseProxyProfileInput 解析 POST /api/proxy/profiles 的 flat body
// （对齐 Vue ProxyProfilePayload：id/name/proxy/no_proxy/enabled/notes/create_only）。
func parseProxyProfileInput(r *http.Request) (proxy.ProfileInput, config.ProxyWriteMeta, error) {
	var raw map[string]any
	meta, err := readProxyWriteBody(r, &raw)
	if err != nil {
		return proxy.ProfileInput{}, meta, err
	}
	return proxy.ProfileInput{
		ID:         cleanString(raw["id"]),
		Name:       cleanString(raw["name"]),
		Proxy:      cleanString(raw["proxy"]),
		NoProxy:    cleanString(raw["no_proxy"]),
		Enabled:    bodyBool(raw["enabled"], true),
		Notes:      cleanString(raw["notes"]),
		CreateOnly: bodyBool(raw["create_only"], false),
	}, meta, nil
}

// parseProxyGroupInput 解析 POST /api/proxy/groups 的 flat body
// （对齐 Vue ProxyGroupPayload：id/name/strategy/rotation_interval_minutes/enabled/
// notes/nodes/create_only）。nodes 为节点对象数组。
func parseProxyGroupInput(r *http.Request) (proxy.GroupInput, config.ProxyWriteMeta, error) {
	var raw map[string]any
	meta, err := readProxyWriteBody(r, &raw)
	if err != nil {
		return proxy.GroupInput{}, meta, err
	}
	input := proxy.GroupInput{
		ID:                      cleanString(raw["id"]),
		Name:                    cleanString(raw["name"]),
		Strategy:                cleanString(raw["strategy"]),
		RotationIntervalMinutes: bodyFloat(raw["rotation_interval_minutes"], 0),
		Enabled:                 bodyBool(raw["enabled"], true),
		Notes:                   cleanString(raw["notes"]),
		CreateOnly:              bodyBool(raw["create_only"], false),
	}
	nodes, _ := raw["nodes"].([]any)
	for _, item := range nodes {
		nodeMap, ok := item.(map[string]any)
		if !ok {
			continue
		}
		input.Nodes = append(input.Nodes, proxy.NodeInput{
			ID:                    cleanString(nodeMap["id"]),
			Name:                  cleanString(nodeMap["name"]),
			URL:                   cleanString(nodeMap["url"]),
			Enabled:               bodyBool(nodeMap["enabled"], true),
			ImageConcurrencyLimit: int(bodyFloat(nodeMap["image_concurrency_limit"], 0)),
			Notes:                 cleanString(nodeMap["notes"]),
		})
	}
	return input, meta, nil
}

// parseProxyDeleteMeta 解析 DELETE 请求体（可空）：仅接受 expected_generation /
// idempotency_key 控制元信息，其余字段忽略。
func parseProxyDeleteMeta(r *http.Request) (config.ProxyWriteMeta, error) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		return config.ProxyWriteMeta{}, fmt.Errorf("读取请求体失败：%v", err)
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return config.ProxyWriteMeta{}, nil
	}
	var raw map[string]any
	if err := jsonio.Unmarshal(body, &raw); err != nil {
		return config.ProxyWriteMeta{}, fmt.Errorf("请求体必须是 JSON 对象：%v", err)
	}
	return proxyWriteMetaFrom(raw)
}

// readProxyWriteBody 读取并解析 upsert 请求体（jsonio.Unmarshal 保留大数），
// 同时解析 expected_generation / idempotency_key 控制元信息。
func readProxyWriteBody(r *http.Request, out *map[string]any) (config.ProxyWriteMeta, error) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		return config.ProxyWriteMeta{}, fmt.Errorf("读取请求体失败：%v", err)
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return config.ProxyWriteMeta{}, fmt.Errorf("请求体不能为空")
	}
	var raw map[string]any
	if err := jsonio.Unmarshal(body, &raw); err != nil {
		return config.ProxyWriteMeta{}, fmt.Errorf("请求体必须是 JSON 对象：%v", err)
	}
	if raw == nil {
		raw = map[string]any{}
	}
	*out = raw
	return proxyWriteMetaFrom(raw)
}

// proxyWriteMetaFrom 从 body 中提取写控制元信息（不写入 config.json）。
func proxyWriteMetaFrom(raw map[string]any) (config.ProxyWriteMeta, error) {
	meta := config.ProxyWriteMeta{}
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

// bodyBool 解析请求体布尔字段；nil/缺失时返回 fallback。
func bodyBool(value any, fallback bool) bool {
	switch typed := value.(type) {
	case nil:
		return fallback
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
		switch strings.ToLower(strings.TrimSpace(typed)) {
		case "1", "true", "yes", "on":
			return true
		case "0", "false", "no", "off":
			return false
		}
	}
	return fallback
}

// bodyFloat 解析请求体数值字段；nil/缺失/非法时返回 fallback。
func bodyFloat(value any, fallback float64) float64 {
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
		var n float64
		if _, err := fmt.Sscanf(strings.TrimSpace(typed), "%g", &n); err == nil {
			return n
		}
	}
	return fallback
}
