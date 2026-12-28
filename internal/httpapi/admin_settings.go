package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/storage"
)

// 本文件实现 Settings POST 写 handler：兼容旧 Vue flat POST 与新 DTO
// （{"patch":..., "expected_generation":..., "idempotency_key":...}）+ 错误映射。
// 空 patch 不写盘。

type nodeMutationCheckError struct {
	err error
}

func (e *nodeMutationCheckError) Error() string { return e.err.Error() }
func (e *nodeMutationCheckError) Unwrap() error { return e.err }

// handleAPISettingsPost 处理 POST /api/settings。
func (s *Server) handleAPISettingsPost(w http.ResponseWriter, r *http.Request) {
	identity, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	actor := ""
	if identity != nil {
		actor = identity.ID
	}

	req, parseErr := parseSettingsUpdate(r)
	if parseErr != nil {
		s.writeSettingsError(w, r, http.StatusBadRequest, "invalid_request", parseErr.Error(), nil)
		return
	}

	cfg := s.config()
	if s == nil || cfg == nil {
		s.writeSettingsError(w, r, http.StatusServiceUnavailable, "write_not_enabled",
			"Settings 写入未启用：配置存储未装配", nil)
		return
	}

	// P1-Q4：支持复用 POST /api/settings 同步更新全局 ip_access / trusted_proxies（持久化至 SQL jm_system_policies）。
	ipUpdate, ipValidationErr, ipParseErr := parseIPPolicyUpdateMap(req.Patch, false)
	if ipParseErr != nil {
		code := "invalid_request"
		if ipValidationErr {
			code = "validation_error"
		}
		s.writeSettingsError(w, r, http.StatusBadRequest, code, ipParseErr.Error(), nil)
		return
	}
	if ipUpdate.hasAnyPolicyField() && s.ipPolicyStore() == nil {
		if s.domainNotReady(storage.DomainAuthKeys) {
			s.writeBusinessStorageNotReady(w, r, storage.DomainAuthKeys)
			return
		}
		s.writeSettingsError(w, r, http.StatusServiceUnavailable, "write_not_enabled",
			"IP 访问控制策略仓储未装配", nil)
		return
	}

	filteredSettings := config.FilterSettingsPatch(req.Patch)
	var prevImageStorage config.ImageStorageConfig
	_, hasImageStoragePatch := filteredSettings["image_storage"]
	if hasImageStoragePatch {
		prevImageStorage = cfg.ImageStorageConfig()
	}

	var result config.SettingsUpdateResult
	if len(filteredSettings) > 0 || !ipUpdate.hasAnyPolicyField() {
		var updateErr error
		if hasImageStoragePatch {
			if replicas := s.media().Replicas; replicas != nil {
				// P4-Q3 闭环 node_in_use TOCTOU：持有节点变更写锁并借助 Store.Update 的 BeforeCommit，
				// 在 writeMu 内基于实时 prevRaw/nextRaw 完成关联引用与位置锁定核验后再原子落盘。
				req.BeforeCommit = func(prevRaw, nextRaw map[string]any) error {
					prevCfg := config.ParseImageStorageConfig(prevRaw["image_storage"])
					nextCfg := config.ParseImageStorageConfig(nextRaw["image_storage"])
					prevImageStorage = prevCfg
					if err := replicas.ValidateNodeMutation(r.Context(), prevCfg, nextCfg); err != nil {
						return &nodeMutationCheckError{err: err}
					}
					return nil
				}
				updateErr = replicas.WithNodeMutationLock(func() error {
					var err error
					result, err = cfg.Update(r.Context(), *req, actor)
					return err
				})
			} else {
				result, updateErr = cfg.Update(r.Context(), *req, actor)
			}
		} else {
			result, updateErr = cfg.Update(r.Context(), *req, actor)
		}
		if updateErr != nil {
			if errors.Is(updateErr, media.ErrNodeHasReferences) {
				s.writeSettingsError(w, r, http.StatusConflict, "node_in_use", updateErr.Error(), nil)
				return
			}
			var checkErr *nodeMutationCheckError
			if errors.As(updateErr, &checkErr) {
				s.writeSettingsError(w, r, http.StatusServiceUnavailable, "node_reference_check_failed", "WebDAV 节点关联检查失败，请检查数据库连接后重试", nil)
				return
			}
			s.writeSettingsUpdateError(w, r, updateErr)
			return
		}
		if len(filteredSettings) > 0 {
			s.reloadProxyRegistry()
		}
		// 若管理员重新启用了曾被禁用的 WebDAV 节点，自动唤醒该节点下处于 paused_node_disabled 的补传任务。
		if hasImageStoragePatch && !result.Idempotent {
			if syncCtrl := s.mediaSync(); syncCtrl != nil {
				updatedImgCfg := cfg.ImageStorageConfig()
				for _, node := range updatedImgCfg.Nodes {
					if !node.Enabled {
						continue
					}
					if prevNode, ok := prevImageStorage.NodeByID(node.ID); ok && !prevNode.Enabled {
						_, _ = syncCtrl.ResumePausedJobsForNode(r.Context(), node.ID)
					}
				}
			}
		}
	} else {
		pubCfg, gen := cfg.PublicWithGeneration()
		result = config.SettingsUpdateResult{
			Config:             pubCfg,
			Generation:         gen,
			PreviousGeneration: gen,
			ApplyMode:          config.ApplyModeHot,
		}
	}

	if ipUpdate.hasAnyPolicyField() {
		savedRule, _, savedProxies, _, err := s.applyParsedIPPolicyUpdate(r.Context(), s.ipPolicyStore(), ipUpdate)
		if err != nil {
			s.writeIPPolicyStoreError(w, r, err)
			return
		}
		if result.Config != nil {
			result.Config["ip_access"] = map[string]any{
				"allow": nonNilStrings(savedRule.Allow),
				"deny":  nonNilStrings(savedRule.Deny),
			}
			result.Config["trusted_proxies"] = nonNilStrings(savedProxies)
		}
	} else if err := s.enrichSettingsWithIPPolicy(r.Context(), result.Config); err != nil {
		s.writeIPPolicyStoreError(w, r, err)
		return
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, result)
}

// writeSettingsUpdateError 把 Store.Update 返回的错误映射为 HTTP 语义：
// generation/idempotency 冲突 → 409；业务校验 → 400；取消 → 503；其余 → 500。
func (s *Server) writeSettingsUpdateError(w http.ResponseWriter, r *http.Request, err error) {
	var generation *config.GenerationConflictError
	if errors.As(err, &generation) {
		s.writeSettingsError(w, r, http.StatusConflict, "generation_conflict", generation.Error(), &generation.Current)
		return
	}
	var idemConflict *config.IdempotencyConflictError
	if errors.As(err, &idemConflict) {
		s.writeSettingsError(w, r, http.StatusConflict, "idempotency_conflict", idemConflict.Error(), nil)
		return
	}
	var validation *config.SettingsValidationError
	if errors.As(err, &validation) {
		s.writeSettingsError(w, r, http.StatusBadRequest, "validation_error", validation.Error(), nil)
		return
	}
	var unavailable *config.ConfigUnavailableError
	if errors.As(err, &unavailable) {
		s.writeSettingsError(w, r, http.StatusServiceUnavailable, "settings_unavailable",
			"Settings 写入暂不可用：存储恢复失败或状态不可验证", nil)
		return
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		s.writeSettingsError(w, r, http.StatusServiceUnavailable, "cancelled", "Settings 写入已取消", nil)
		return
	}
	// 500 不回显内部错误/绝对路径，仅记录日志供诊断。
	if s.Logger != nil {
		s.Logger.Error(map[string]any{"event": "settings_write_failed", "error": err.Error()})
	}
	s.writeSettingsError(w, r, http.StatusInternalServerError, "settings_write_failed", "Settings 写入失败，请稍后重试", nil)
}

// writeSettingsError 输出非 /v1 的 {"detail": {...}} 错误体（对齐 Python
// HTTPException detail 语义），可携带 generation 观察信息。
func (s *Server) writeSettingsError(w http.ResponseWriter, r *http.Request, status int, code, message string, generation *uint64) {
	detail := map[string]any{
		"error": message,
		"code":  code,
	}
	if generation != nil {
		detail["generation"] = *generation
	}
	protocol.WriteJSONFor(w, r.Method, status, map[string]any{"detail": detail})
}

// parseSettingsUpdate 解析 Settings 写请求体。
//
//   - 新 DTO：{"patch": {...}, "expected_generation": N, "idempotency_key": "..."}
//     → patch 为白名单字段集合，expected_generation/idempotency_key 只作为控制元信息。
//   - 旧 Vue flat POST：无 patch 包装时整个 body 视为 patch。
//
// expected_generation 只接受非负整数（JSON number 或字符串）。
func parseSettingsUpdate(r *http.Request) (*config.SettingsUpdateRequest, error) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("读取请求体失败：%v", err)
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return &config.SettingsUpdateRequest{Patch: map[string]any{}}, nil
	}
	var raw map[string]any
	// 用 jsonio.Unmarshal（UseNumber）解析请求体，保证 >2^53 的数值字段以 json.Number
	// 原样进入 patch/expected_generation，避免 encoding/json 默认 float64 丢精度。
	if err := jsonio.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("请求体必须是 JSON 对象：%v", err)
	}
	if raw == nil {
		raw = map[string]any{}
	}
	req := &config.SettingsUpdateRequest{}
	if patchValue, ok := raw["patch"]; ok {
		patchMap, isMap := patchValue.(map[string]any)
		if !isMap {
			return nil, fmt.Errorf("patch 字段必须是 JSON 对象")
		}
		req.Patch = patchMap
		if genValue, ok := raw["expected_generation"]; ok {
			gen, parseErr := parseUint64(genValue)
			if parseErr != nil {
				return nil, fmt.Errorf("expected_generation 必须是正整数：%v", parseErr)
			}
			req.ExpectedGeneration = &gen
		}
		if keyValue, ok := raw["idempotency_key"]; ok {
			req.IdempotencyKey = strings.TrimSpace(cleanString(keyValue))
		}
	} else {
		// 兼容旧 Vue flat POST：整个 body 即 patch。
		req.Patch = raw
	}
	if req.Patch == nil {
		req.Patch = map[string]any{}
	}
	return req, nil
}

// parseUint64 把 JSON 数字/字符串/整数安全解析为 uint64，拒绝负数与非整数。
func parseUint64(value any) (uint64, error) {
	switch typed := value.(type) {
	case float64:
		if typed < 0 || typed != float64(int64(typed)) {
			return 0, fmt.Errorf("不是非负整数")
		}
		return uint64(typed), nil
	case json.Number:
		return strconv.ParseUint(strings.TrimSpace(typed.String()), 10, 64)
	case int:
		if typed < 0 {
			return 0, fmt.Errorf("不是非负整数")
		}
		return uint64(typed), nil
	case int64:
		if typed < 0 {
			return 0, fmt.Errorf("不是非负整数")
		}
		return uint64(typed), nil
	case string:
		return strconv.ParseUint(strings.TrimSpace(typed), 10, 64)
	default:
		return 0, fmt.Errorf("不支持的类型 %T", value)
	}
}
