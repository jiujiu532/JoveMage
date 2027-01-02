package httpapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"

	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/ops"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/storage"
)

// IPPolicyAdminStore 是管理端读取与更新全局业务级 IP/CIDR 黑白名单和可信反向代理的持久化端口
// （由 *auth.SQLIPPolicyStore 实现）。
type IPPolicyAdminStore interface {
	GetGlobalPolicy(ctx context.Context) (auth.IPListRule, uint64, error)
	SaveGlobalPolicy(ctx context.Context, rule auth.IPListRule, expectedGen *uint64) (auth.IPListRule, uint64, error)
	GetTrustedProxies(ctx context.Context) ([]string, uint64, error)
	SaveTrustedProxies(ctx context.Context, proxies []string, expectedGen *uint64) ([]string, uint64, error)
	SavePolicies(ctx context.Context, req auth.PolicyBatchUpdate) (auth.PolicyBatchResult, error)
	Reload(ctx context.Context) error
}

func (s *Server) ipPolicyStore() IPPolicyAdminStore {
	if s == nil {
		return nil
	}
	s.runtimeMu.RLock()
	store := s.IPPolicyStore
	s.runtimeMu.RUnlock()
	return store
}

// handleAPISecurityIPPolicy 路由 GET|HEAD|POST /api/security/ip-policy（P1-Q4 持久化管理接口）。
func (s *Server) handleAPISecurityIPPolicy(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		s.handleAPISecurityIPPolicyGet(w, r)
	case http.MethodPost:
		s.handleAPISecurityIPPolicyPost(w, r)
	default:
		s.methodNotAllowed(w, r)
	}
}

func (s *Server) handleAPISecurityIPPolicyGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	store := s.ipPolicyStore()
	if store == nil {
		if s.domainNotReady(storage.DomainAuthKeys) {
			s.writeBusinessStorageNotReady(w, r, storage.DomainAuthKeys)
			return
		}
		s.writeIPPolicyError(w, r, http.StatusServiceUnavailable, "write_not_enabled", "IP 访问控制策略仓储未装配", "", nil)
		return
	}
	rule, globalGen, err := store.GetGlobalPolicy(r.Context())
	if err != nil {
		s.writeIPPolicyStoreError(w, r, err)
		return
	}
	proxies, proxyGen, err := store.GetTrustedProxies(r.Context())
	if err != nil {
		s.writeIPPolicyStoreError(w, r, err)
		return
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{
		"ip_access": map[string]any{
			"allow": nonNilStrings(rule.Allow),
			"deny":  nonNilStrings(rule.Deny),
		},
		"ip_allow":                   nonNilStrings(rule.Allow),
		"ip_deny":                    nonNilStrings(rule.Deny),
		"trusted_proxies":            nonNilStrings(proxies),
		"global_generation":          globalGen,
		"trusted_proxies_generation": proxyGen,
	})
}

type parsedIPPolicyUpdate struct {
	HasAllow          bool
	Allow             []string
	HasDeny           bool
	Deny              []string
	HasTrustedProxies bool
	TrustedProxies    []string
	ExpectedGlobalGen *uint64
	ExpectedProxyGen  *uint64
}

func (p parsedIPPolicyUpdate) hasAnyPolicyField() bool {
	return p.HasAllow || p.HasDeny || p.HasTrustedProxies
}

func (s *Server) handleAPISecurityIPPolicyPost(w http.ResponseWriter, r *http.Request) {
	identity, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	body, err := readIPPolicyJSONBody(r)
	if err != nil {
		s.recordRejectedSyncAudit(r, identity, "security", "ip_policy_update", "ip_policy", "global", "全站访问控制策略", "invalid_request", "更新 IP 访问控制策略请求格式错误")
		s.writeIPPolicyError(w, r, http.StatusBadRequest, "invalid_request", err.Error(), "", nil)
		return
	}
	parsed, isValidationErr, parseErr := parseIPPolicyUpdateMap(body, true)
	if parseErr != nil {
		code := "invalid_request"
		if isValidationErr {
			code = "validation_error"
		}
		s.recordRejectedSyncAudit(r, identity, "security", "ip_policy_update", "ip_policy", "global", "全站访问控制策略", code, "更新 IP 访问控制策略校验未通过")
		s.writeIPPolicyError(w, r, http.StatusBadRequest, code, parseErr.Error(), "", nil)
		return
	}
	if !parsed.hasAnyPolicyField() {
		s.recordRejectedSyncAudit(r, identity, "security", "ip_policy_update", "ip_policy", "global", "全站访问控制策略", "validation_error", "更新 IP 访问控制策略缺少有效字段")
		s.writeIPPolicyError(w, r, http.StatusBadRequest, "validation_error", "请至少提交 ip_access、ip_allow、ip_deny 或 trusted_proxies 之一", "", nil)
		return
	}
	store := s.ipPolicyStore()
	if store == nil {
		if s.domainNotReady(storage.DomainAuthKeys) {
			s.writeBusinessStorageNotReady(w, r, storage.DomainAuthKeys)
			return
		}
		s.writeIPPolicyError(w, r, http.StatusServiceUnavailable, "write_not_enabled", "IP 访问控制策略仓储未装配", "", nil)
		return
	}

	_, isSQL := store.(*auth.SQLIPPolicyStore)
	auditCtx, txAudit, auditOK := s.beginSQLTxAudit(w, r, identity, isSQL, ops.SyncOperationInput{
		Module:      "security",
		Action:      "ip_policy_update",
		TargetType:  "ip_policy",
		TargetID:    "global",
		TargetLabel: "全站访问控制策略",
		ScopeKind:   ops.ScopeKindGlobal,
		RequestFingerprint: computeAuditRequestFingerprint("security", "ip_policy_update", map[string]any{
			"has_allow":           parsed.HasAllow,
			"allow":               parsed.Allow,
			"has_deny":            parsed.HasDeny,
			"deny":                parsed.Deny,
			"has_trusted_proxies": parsed.HasTrustedProxies,
			"trusted_proxies":     parsed.TrustedProxies,
		}),
		Summary: "更新全站访问控制与可信代理策略",
	})
	if !auditOK {
		return
	}

	rule, globalGen, proxies, proxyGen, saveErr := s.applyParsedIPPolicyUpdate(auditCtx, store, parsed)
	if saveErr != nil {
		if errors.Is(saveErr, storage.ErrAuditIdempotencyConflict) {
			s.writeIPPolicyStoreError(w, r, saveErr)
			return
		}
		if errors.Is(saveErr, storage.ErrAuditUnavailable) {
			s.writeAuditUnavailable(w, r)
			return
		}
		st, code := classifyIPPolicyErr(saveErr)
		txAudit.RecordFailure(r, saveErr, st, code, "更新全站访问控制策略未完成")
		s.writeIPPolicyStoreError(w, r, saveErr)
		return
	}
	txAudit.FinalizeFallback(w, r, false, ops.FinalizeSyncInput{
		Status: ops.OpStatusSucceeded,
		Diff: map[string]any{
			"ip_allow":        nonNilStrings(rule.Allow),
			"ip_deny":         nonNilStrings(rule.Deny),
			"trusted_proxies": nonNilStrings(proxies),
		},
		Summary: "已更新全站访问控制与可信代理策略",
	})
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{
		"ok": true,
		"ip_access": map[string]any{
			"allow": nonNilStrings(rule.Allow),
			"deny":  nonNilStrings(rule.Deny),
		},
		"ip_allow":                   nonNilStrings(rule.Allow),
		"ip_deny":                    nonNilStrings(rule.Deny),
		"trusted_proxies":            nonNilStrings(proxies),
		"global_generation":          globalGen,
		"trusted_proxies_generation": proxyGen,
	})
}

func classifyIPPolicyErr(err error) (status, code string) {
	if errors.Is(err, storage.ErrAuditIdempotencyConflict) {
		return ops.OpStatusRejected, "idempotency_conflict"
	}
	var validation *auth.ValidationError
	if errors.As(err, &validation) {
		return ops.OpStatusRejected, "validation_error"
	}
	var generation *auth.GenerationConflictError
	if errors.As(err, &generation) {
		return ops.OpStatusRejected, "generation_conflict"
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return ops.OpStatusFailed, "cancelled"
	}
	return ops.OpStatusFailed, "access_policy_unavailable"
}

// applyParsedIPPolicyUpdate 在执行任何持久化写入前完成全部规则严格校验，保证非法输入绝不破坏原有策略，
// 并通过单事务 SavePolicies 原子提交全局 IP 名单与可信代理（避免两步写部分提交，且允许管理员全量覆盖修复损坏行）。
func (s *Server) applyParsedIPPolicyUpdate(
	ctx context.Context,
	store IPPolicyAdminStore,
	parsed parsedIPPolicyUpdate,
) (auth.IPListRule, uint64, []string, uint64, error) {
	// 1. 先完整校验入参中所有规则，任一非法条目直接返回校验错误且不修改旧策略。
	var nextRule auth.IPListRule
	var nextProxies []string
	if parsed.HasAllow {
		normAllow, err := auth.NormalizeIPListEntries(parsed.Allow)
		if err != nil {
			return auth.IPListRule{}, 0, nil, 0, err
		}
		nextRule.Allow = normAllow
	}
	if parsed.HasDeny {
		normDeny, err := auth.NormalizeIPListEntries(parsed.Deny)
		if err != nil {
			return auth.IPListRule{}, 0, nil, 0, err
		}
		nextRule.Deny = normDeny
	}
	if parsed.HasTrustedProxies {
		normProxies, err := auth.NormalizeIPListEntries(parsed.TrustedProxies)
		if err != nil {
			return auth.IPListRule{}, 0, nil, 0, err
		}
		if _, err := NewClientIPResolver(normProxies); err != nil {
			return auth.IPListRule{}, 0, nil, 0, &auth.KeyValidationError{Message: fmt.Sprintf("trusted_proxies 无效：%v", err)}
		}
		nextProxies = normProxies
	}

	// 2. 单事务原子保存全局黑白名单与可信代理：同时更新时任一 generation 冲突整体回滚，
	//    且全量提交（allow+deny 或 trusted_proxies）无需先解码旧 JSON，可直接修复损坏策略行。
	res, err := store.SavePolicies(ctx, auth.PolicyBatchUpdate{
		HasGlobalAllow:    parsed.HasAllow,
		GlobalAllow:       nextRule.Allow,
		HasGlobalDeny:     parsed.HasDeny,
		GlobalDeny:        nextRule.Deny,
		HasTrustedProxies: parsed.HasTrustedProxies,
		TrustedProxies:    nextProxies,
		ExpectedGlobalGen: parsed.ExpectedGlobalGen,
		ExpectedProxyGen:  parsed.ExpectedProxyGen,
	})
	if err != nil {
		return auth.IPListRule{}, 0, nil, 0, err
	}
	if parsed.HasTrustedProxies {
		_ = s.SetTrustedProxies(res.TrustedProxies)
	}
	return res.GlobalRule, res.GlobalGen, res.TrustedProxies, res.ProxyGen, nil
}

// enrichSettingsWithIPPolicy 在 GET/POST /api/settings 返回投影中附加持久化全局 IP 名单与可信代理（design.md 第 2 节）。
func (s *Server) enrichSettingsWithIPPolicy(ctx context.Context, cfgMap map[string]any) error {
	store := s.ipPolicyStore()
	if store == nil || cfgMap == nil {
		return nil
	}
	rule, _, err := store.GetGlobalPolicy(ctx)
	if err != nil {
		return err
	}
	proxies, _, err := store.GetTrustedProxies(ctx)
	if err != nil {
		return err
	}
	cfgMap["ip_access"] = map[string]any{
		"allow": nonNilStrings(rule.Allow),
		"deny":  nonNilStrings(rule.Deny),
	}
	cfgMap["trusted_proxies"] = nonNilStrings(proxies)
	return nil
}

func readIPPolicyJSONBody(r *http.Request) (map[string]any, error) {
	if r == nil || r.Body == nil {
		return nil, errors.New("请求体不能为空")
	}
	const maxBodyBytes = 1 << 20
	rawBytes, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes+1))
	if err != nil {
		return nil, fmt.Errorf("读取请求体失败：%v", err)
	}
	if len(rawBytes) > maxBodyBytes {
		return nil, errors.New("请求体超过大小限制")
	}
	if len(strings.TrimSpace(string(rawBytes))) == 0 {
		return nil, errors.New("请求体不能为空")
	}
	var raw map[string]any
	if err := jsonio.Unmarshal(rawBytes, &raw); err != nil || raw == nil {
		return nil, errors.New("请求体必须是合法 JSON 对象")
	}
	return raw, nil
}

// parseIPPolicyUpdateMap 解析 ip_access / ip_allow / ip_deny / trusted_proxies 字段，
// 并按 P1 校验器在写盘前完成严格语法检查（拒绝非字符串数组、带空白、%zone、未知字段或非法 CIDR）。
func parseIPPolicyUpdateMap(raw map[string]any, allowControlMeta bool) (parsedIPPolicyUpdate, bool, error) {
	var out parsedIPPolicyUpdate
	if len(raw) == 0 {
		return out, false, nil
	}

	if allowControlMeta {
		var unknownKeys []string
		for key := range raw {
			switch key {
			case "ip_access", "ip_allow", "ip_deny", "trusted_proxies",
				"expected_global_generation", "expected_trusted_proxies_generation":
			default:
				unknownKeys = append(unknownKeys, key)
			}
		}
		if len(unknownKeys) > 0 {
			sort.Strings(unknownKeys)
			return out, true, fmt.Errorf("包含不支持的字段 %q", unknownKeys[0])
		}
	}

	_, hasIPAccess := raw["ip_access"]
	_, hasIPAllow := raw["ip_allow"]
	_, hasIPDeny := raw["ip_deny"]
	if hasIPAccess && (hasIPAllow || hasIPDeny) {
		return out, true, errors.New("不可同时提交 ip_access 与 ip_allow/ip_deny，请二选一")
	}

	if ipAccessVal, okAccess := raw["ip_access"]; okAccess {
		if ipAccessVal == nil {
			out.HasAllow = true
			out.Allow = []string{}
			out.HasDeny = true
			out.Deny = []string{}
		} else {
			obj, ok := ipAccessVal.(map[string]any)
			if !ok || obj == nil {
				return out, true, errors.New("ip_access 必须是包含 allow/deny 的 JSON 对象或 null")
			}
			var badNested []string
			for key := range obj {
				if key != "allow" && key != "deny" {
					badNested = append(badNested, key)
				}
			}
			if len(badNested) > 0 {
				sort.Strings(badNested)
				return out, true, fmt.Errorf("ip_access 包含不支持的字段 %q", badNested[0])
			}
			if allowVal, hasAllow := obj["allow"]; hasAllow {
				list, err := parseStrictRawIPSlice("ip_access.allow", allowVal)
				if err != nil {
					return out, true, err
				}
				out.HasAllow = true
				out.Allow = list
			}
			if denyVal, hasDeny := obj["deny"]; hasDeny {
				list, err := parseStrictRawIPSlice("ip_access.deny", denyVal)
				if err != nil {
					return out, true, err
				}
				out.HasDeny = true
				out.Deny = list
			}
		}
	}

	if allowVal, hasAllow := raw["ip_allow"]; hasAllow {
		list, err := parseStrictRawIPSlice("ip_allow", allowVal)
		if err != nil {
			return out, true, err
		}
		out.HasAllow = true
		out.Allow = list
	}
	if denyVal, hasDeny := raw["ip_deny"]; hasDeny {
		list, err := parseStrictRawIPSlice("ip_deny", denyVal)
		if err != nil {
			return out, true, err
		}
		out.HasDeny = true
		out.Deny = list
	}
	if proxiesVal, hasProxies := raw["trusted_proxies"]; hasProxies {
		list, err := parseStrictRawIPSlice("trusted_proxies", proxiesVal)
		if err != nil {
			return out, true, err
		}
		out.HasTrustedProxies = true
		out.TrustedProxies = list
	}

	if allowControlMeta {
		if genVal, ok := raw["expected_global_generation"]; ok {
			gen, err := parseUint64(genVal)
			if err != nil {
				return out, false, fmt.Errorf("expected_global_generation 必须是非负整数：%v", err)
			}
			out.ExpectedGlobalGen = &gen
		}
		if genVal, ok := raw["expected_trusted_proxies_generation"]; ok {
			gen, err := parseUint64(genVal)
			if err != nil {
				return out, false, fmt.Errorf("expected_trusted_proxies_generation 必须是非负整数：%v", err)
			}
			out.ExpectedProxyGen = &gen
		}
	}

	// 前置运行与 P1 一致的 IP/CIDR 语法校验。
	if out.HasAllow {
		if err := auth.ValidateIPListEntries(out.Allow); err != nil {
			return out, true, err
		}
	}
	if out.HasDeny {
		if err := auth.ValidateIPListEntries(out.Deny); err != nil {
			return out, true, err
		}
	}
	if out.HasTrustedProxies {
		if err := auth.ValidateIPListEntries(out.TrustedProxies); err != nil {
			return out, true, err
		}
	}
	return out, false, nil
}

// parseStrictRawIPSlice 严格解析 IP/CIDR 字符串数组：允许 null 或 [] 清空名单；
// 严禁对单条目静默 TrimSpace，保留原字符串交由 P1/auth 校验器拒绝含前后空白的非法条目。
func parseStrictRawIPSlice(field string, value any) ([]string, error) {
	if value == nil {
		return []string{}, nil
	}
	switch typed := value.(type) {
	case []string:
		out := make([]string, len(typed))
		copy(out, typed)
		return out, nil
	case []any:
		out := make([]string, 0, len(typed))
		for idx, item := range typed {
			text, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("%s[%d] 必须是字符串", field, idx)
			}
			out = append(out, text)
		}
		return out, nil
	default:
		return nil, fmt.Errorf("%s 必须是字符串数组或 null", field)
	}
}

func (s *Server) writeIPPolicyStoreError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, storage.ErrAuditIdempotencyConflict) {
		s.writeIPPolicyError(w, r, http.StatusConflict, "idempotency_conflict", "相同的幂等键已用于不同参数的请求", "", nil)
		return
	}
	if errors.Is(err, storage.ErrAuditUnavailable) {
		s.writeAuditUnavailable(w, r)
		return
	}
	var validation *auth.ValidationError
	if errors.As(err, &validation) {
		s.writeIPPolicyError(w, r, http.StatusBadRequest, "validation_error", validation.Message, "", nil)
		return
	}
	var generation *auth.GenerationConflictError
	if errors.As(err, &generation) {
		s.writeIPPolicyError(w, r, http.StatusConflict, "generation_conflict", generation.Error(), generation.Domain, &generation.Current)
		return
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		s.writeIPPolicyError(w, r, http.StatusServiceUnavailable, "cancelled", "IP 访问控制策略操作已取消", "", nil)
		return
	}
	if s.Logger != nil {
		s.Logger.Error(map[string]any{"event": "ip_access_policy_store_failed"})
	}
	s.writeIPPolicyError(w, r, http.StatusServiceUnavailable, "access_policy_unavailable", "访问控制策略存储暂不可用或数据损坏", "", nil)
}

func (s *Server) writeIPPolicyError(w http.ResponseWriter, r *http.Request, status int, code, message, domain string, generation *uint64) {
	detail := map[string]any{
		"error": message,
		"code":  code,
	}
	if trimmedDomain := strings.TrimSpace(domain); trimmedDomain != "" {
		detail["domain"] = trimmedDomain
	}
	if generation != nil {
		detail["generation"] = *generation
		detail["current_generation"] = *generation
	}
	protocol.WriteJSONFor(w, r.Method, status, map[string]any{"detail": detail})
}

func nonNilStrings(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}
