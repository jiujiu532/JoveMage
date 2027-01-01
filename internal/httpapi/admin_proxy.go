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
	"net/url"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/proxy"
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
	identity, ok := s.requireAdmin(w, r)
	if !ok {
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

	cfg := s.config()
	if cfg == nil {
		s.writeProxyError(w, r, http.StatusServiceUnavailable, "write_not_enabled",
			"Proxy 写入未启用：配置存储未装配", nil)
		return
	}

	var (
		result    config.ProxyUpdateResult
		updateErr error
	)
	if kind == "profile" {
		result, updateErr = cfg.UpsertProxyProfile(r.Context(), profileInput, meta, actor)
	} else {
		result, updateErr = cfg.UpsertProxyGroup(r.Context(), groupInput, meta, actor)
	}
	if updateErr != nil {
		s.writeProxyUpdateError(w, r, updateErr)
		return
	}
	s.reloadProxyRegistry()
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, maskProxyUpdateResult(result))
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
	identity, ok := s.requireAdmin(w, r)
	if !ok {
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

	cfg := s.config()
	if cfg == nil {
		s.writeProxyError(w, r, http.StatusServiceUnavailable, "write_not_enabled",
			"Proxy 写入未启用：配置存储未装配", nil)
		return
	}

	accounts, loadErr := s.loadAccountsForAPI(r.Context())
	if loadErr != nil {
		s.writeProxyError(w, r, http.StatusServiceUnavailable, "accounts_read_failed", "账号引用检查失败，请检查数据库连接后重试", nil)
		return
	}
	var sqlGroups []map[string]any
	s.runtimeMu.RLock()
	grpRepo := s.AccountGroups
	accRepo := s.AccountsRepo
	s.runtimeMu.RUnlock()
	if reader, ok := grpRepo.(sqlAccountGroupsReader); ok && reader != nil {
		var grpErr error
		sqlGroups, grpErr = reader.LoadAccountGroups(r.Context())
		if grpErr != nil {
			s.writeProxyError(w, r, http.StatusServiceUnavailable, "account_groups_read_failed", "账号分组引用检查失败，请检查数据库连接后重试", nil)
			return
		}
	} else if reader, ok := accRepo.(sqlAccountGroupsReader); ok && reader != nil {
		var grpErr error
		sqlGroups, grpErr = reader.LoadAccountGroups(r.Context())
		if grpErr != nil {
			s.writeProxyError(w, r, http.StatusServiceUnavailable, "account_groups_read_failed", "账号分组引用检查失败，请检查数据库连接后重试", nil)
			return
		}
	}
	var (
		result    config.ProxyUpdateResult
		deleteErr error
	)
	if kind == "profile" {
		result, deleteErr = cfg.DeleteProxyProfileWithAccountGroups(r.Context(), id, accounts, sqlGroups, meta, actor)
	} else {
		result, deleteErr = cfg.DeleteProxyGroupWithAccountGroups(r.Context(), id, accounts, sqlGroups, meta, actor)
	}
	if deleteErr != nil {
		s.writeProxyUpdateError(w, r, deleteErr)
		return
	}
	s.reloadProxyRegistry()
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, maskProxyUpdateResult(result))
}

func maskProxyUpdateResult(res config.ProxyUpdateResult) config.ProxyUpdateResult {
	res.Profile = maskProxyProfileItem(res.Profile)
	res.Profiles = maskProxyProfileList(res.Profiles)
	res.Group = maskProxyGroupItem(res.Group)
	res.Groups = maskProxyGroupList(res.Groups)
	return res
}

// writeProxyUpdateError 把 config.Store proxy 写返回的错误映射为 HTTP 语义。
func (s *Server) writeProxyUpdateError(w http.ResponseWriter, r *http.Request, err error) {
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

const (
	defaultProxyTestTargetURL = "https://chatgpt.com"
	defaultProxyTestTimeoutMS = 8000
	minProxyTestTimeoutMS     = 1000
	maxProxyTestTimeoutMS     = 15000
)

type proxyTestResponse struct {
	Reachable   bool   `json:"reachable"`
	Status      int    `json:"status"`
	LatencyMS   int    `json:"latency_ms"`
	MaskedProxy string `json:"masked_proxy"`
	Reason      string `json:"reason"`
	CheckedAt   string `json:"checked_at"`
}

// handleAPIProxyTest 实现只读代理连通性探测接口（POST /api/proxy/test）：
//   - 仅限已登录管理员并经 SameOrigin/CSRF 校验，响应头强制 Cache-Control: no-store；
//   - 严格只读：不修改任何配置、内存注册表、节点健康状态或数据库；
//   - 支持 proxy_url / profile_id / group_id(+node_id) / egress:"default" 四选一互斥定位；
//   - 复用 proxy.NewProber 强制经代理探测（RequireProxy=true，绝不回退直连），并对响应做双层凭据脱敏。
func (s *Server) handleAPIProxyTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.methodNotAllowed(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}

	bodyBytes, err := io.ReadAll(io.LimitReader(r.Body, 256<<10))
	if err != nil {
		s.writeProxyError(w, r, http.StatusBadRequest, "invalid_request", "读取请求体失败", nil)
		return
	}
	if len(strings.TrimSpace(string(bodyBytes))) == 0 {
		s.writeProxyError(w, r, http.StatusBadRequest, "invalid_request", "请求体不能为空", nil)
		return
	}
	var raw map[string]any
	if err := jsonio.Unmarshal(bodyBytes, &raw); err != nil || raw == nil {
		s.writeProxyError(w, r, http.StatusBadRequest, "invalid_request", "请求体必须是合法 JSON 对象", nil)
		return
	}

	proxyURL, err := strictStringField(raw, "proxy_url")
	if err != nil {
		s.writeProxyError(w, r, http.StatusBadRequest, "invalid_request", err.Error(), nil)
		return
	}
	profileID, err := strictStringField(raw, "profile_id")
	if err != nil {
		s.writeProxyError(w, r, http.StatusBadRequest, "invalid_request", err.Error(), nil)
		return
	}
	groupID, err := strictStringField(raw, "group_id")
	if err != nil {
		s.writeProxyError(w, r, http.StatusBadRequest, "invalid_request", err.Error(), nil)
		return
	}
	nodeID, err := strictStringField(raw, "node_id")
	if err != nil {
		s.writeProxyError(w, r, http.StatusBadRequest, "invalid_request", err.Error(), nil)
		return
	}
	egress, err := strictStringField(raw, "egress")
	if err != nil {
		s.writeProxyError(w, r, http.StatusBadRequest, "invalid_request", err.Error(), nil)
		return
	}
	targetURL, err := strictStringField(raw, "target_url")
	if err != nil {
		s.writeProxyError(w, r, http.StatusBadRequest, "invalid_request", err.Error(), nil)
		return
	}

	proxyURL = strings.TrimSpace(proxyURL)
	profileID = strings.TrimSpace(profileID)
	groupID = strings.TrimSpace(groupID)
	nodeID = strings.TrimSpace(nodeID)
	egress = strings.TrimSpace(egress)
	targetURL = strings.TrimSpace(targetURL)

	timeoutMS := defaultProxyTestTimeoutMS
	if rawTimeout, hasTimeout := raw["timeout_ms"]; hasTimeout && rawTimeout != nil {
		parsedTimeout, tErr := strictIntField(raw, "timeout_ms")
		if tErr != nil {
			s.writeProxyError(w, r, http.StatusBadRequest, "invalid_request", tErr.Error(), nil)
			return
		}
		if parsedTimeout < minProxyTestTimeoutMS || parsedTimeout > maxProxyTestTimeoutMS {
			s.writeProxyError(w, r, http.StatusBadRequest, "invalid_request",
				fmt.Sprintf("timeout_ms 必须在 %d 到 %d 毫秒之间", minProxyTestTimeoutMS, maxProxyTestTimeoutMS), nil)
			return
		}
		timeoutMS = parsedTimeout
	}

	if targetURL == "" {
		targetURL = defaultProxyTestTargetURL
	}
	if err := validateProxyTestTargetURL(targetURL); err != nil {
		s.writeProxyError(w, r, http.StatusBadRequest, "invalid_request", err.Error(), nil)
		return
	}

	locatorCount := 0
	if proxyURL != "" {
		locatorCount++
	}
	if profileID != "" {
		locatorCount++
	}
	if groupID != "" {
		locatorCount++
	}
	if egress != "" {
		locatorCount++
	}
	if locatorCount == 0 {
		s.writeProxyError(w, r, http.StatusBadRequest, "invalid_request", "请指定 proxy_url、profile_id、group_id 或 egress 之一", nil)
		return
	}
	if locatorCount > 1 {
		s.writeProxyError(w, r, http.StatusBadRequest, "invalid_request", "proxy_url、profile_id、group_id 与 egress 只能指定其一", nil)
		return
	}
	if nodeID != "" && groupID == "" {
		s.writeProxyError(w, r, http.StatusBadRequest, "invalid_request", "指定 node_id 时必须同时提供 group_id", nil)
		return
	}

	rawCfg := map[string]any{}
	if cfg := s.config(); cfg != nil {
		if loaded := cfg.Raw(); loaded != nil {
			rawCfg = loaded
		}
	}

	var (
		resolvedProxy string
		directNotice  bool
		statusCode    int
		errCode       string
		errMsg        string
	)
	switch {
	case proxyURL != "":
		resolvedProxy, statusCode, errCode, errMsg = validateDirectTestProxyURL(proxyURL)
	case profileID != "":
		resolvedProxy, statusCode, errCode, errMsg = resolveProfileRawProxyForTest(rawCfg, profileID)
	case groupID != "":
		resolvedProxy, statusCode, errCode, errMsg = resolveGroupRawProxyForTest(rawCfg, groupID, nodeID)
	case egress != "":
		if !strings.EqualFold(egress, "default") {
			s.writeProxyError(w, r, http.StatusBadRequest, "invalid_request", "egress 仅支持 default", nil)
			return
		}
		resolvedProxy, directNotice, statusCode, errCode, errMsg = resolveDefaultEgressProxyForTest(rawCfg)
	}
	if statusCode != 0 {
		s.writeProxyError(w, r, statusCode, errCode, errMsg, nil)
		return
	}
	if directNotice {
		protocol.WriteJSONFor(w, r.Method, http.StatusOK, proxyTestResponse{
			Reachable:   false,
			Status:      0,
			LatencyMS:   0,
			MaskedProxy: proxy.SourceDirect,
			Reason:      "当前默认出口为直连模式，未配置代理地址",
			CheckedAt:   time.Now().UTC().Format(time.RFC3339),
		})
		return
	}

	prober := proxy.NewProber(nil, nil)
	probeRes := prober.Probe(r.Context(), proxy.ProbeRequest{
		ProxyURL:  resolvedProxy,
		TargetURL: targetURL,
		Timeout:   time.Duration(timeoutMS) * time.Millisecond,
	})

	maskedProxy := proxy.MaskProxyURL(resolvedProxy)
	if maskedProxy == "" {
		maskedProxy = proxy.MaskProxyURL(probeRes.MaskedProxy)
	}
	reason := ""
	if strings.TrimSpace(probeRes.Reason) != "" {
		reason = observability.RedactAuth(proxy.MaskProxyCredentials(probeRes.Reason), 300)
	}
	checkedAt := probeRes.CheckedAt.UTC()
	if checkedAt.IsZero() {
		checkedAt = time.Now().UTC()
	}

	protocol.WriteJSONFor(w, r.Method, http.StatusOK, proxyTestResponse{
		Reachable:   probeRes.Reachable,
		Status:      probeRes.Status,
		LatencyMS:   probeRes.LatencyMS,
		MaskedProxy: maskedProxy,
		Reason:      reason,
		CheckedAt:   checkedAt.Format(time.RFC3339),
	})
}

func validateProxyTestTargetURL(target string) error {
	if strings.ContainsAny(target, "\r\n\x00 \t") {
		return errors.New("target_url 包含非法空白或控制字符")
	}
	parsed, err := url.Parse(target)
	if err != nil {
		return errors.New("target_url 格式无效，仅允许 http:// 或 https:// 地址")
	}
	scheme := strings.ToLower(strings.TrimSpace(parsed.Scheme))
	if (scheme != "http" && scheme != "https") || strings.TrimSpace(parsed.Host) == "" {
		return errors.New("target_url 仅允许有效的 http:// 或 https:// 地址")
	}
	return nil
}

func validateDirectTestProxyURL(raw string) (string, int, string, string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", http.StatusBadRequest, "invalid_request", "代理地址不能为空"
	}
	if strings.Contains(strings.ToLower(trimmed), "[redacted]") ||
		strings.Contains(trimmed, "***") ||
		strings.Contains(trimmed, "••••") {
		return "", http.StatusBadRequest, "invalid_request", "代理地址包含脱敏占位符，请输入完整的代理地址后再测试"
	}
	if strings.ContainsAny(trimmed, "\r\n\x00 \t") {
		return "", http.StatusBadRequest, "invalid_request", "代理地址包含非法空白或控制字符"
	}
	lower := strings.ToLower(trimmed)
	if lower == proxy.SourceDirect || lower == "global" ||
		strings.HasPrefix(lower, "profile:") || strings.HasPrefix(lower, "group:") {
		return "", http.StatusBadRequest, "invalid_request", "proxy_url 必须是具体的代理地址，不支持 direct/global/profile:/group: 引用"
	}
	normalized := proxy.NormalizeProxyURL(trimmed)
	parsed, err := url.Parse(normalized)
	if err != nil || strings.TrimSpace(parsed.Host) == "" {
		return "", http.StatusBadRequest, "invalid_request", "代理地址格式无效，仅支持 http://、https://、socks5://、socks5h:// 或 host:port"
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https", "socks5h":
		return normalized, 0, "", ""
	default:
		return "", http.StatusBadRequest, "invalid_request", "不支持的代理协议，仅支持 http、https、socks5 与 socks5h"
	}
}

func resolveProfileRawProxyForTest(rawCfg map[string]any, profileID string) (string, int, string, string) {
	want := proxy.SlugID(proxy.StripPrefix(profileID, "profile:"))
	if want == "" {
		return "", http.StatusBadRequest, "invalid_request", "profile_id 无效"
	}
	for _, item := range proxy.ConfigList(rawCfg["proxy_profiles"]) {
		if proxy.SlugID(cleanString(item["id"])) != want {
			continue
		}
		rawURL := strings.TrimSpace(cleanString(item["proxy"]))
		if rawURL == "" {
			return "", http.StatusBadRequest, "invalid_request", "该命名代理配置未设置代理地址"
		}
		return validateDirectTestProxyURL(rawURL)
	}
	return "", http.StatusNotFound, "not_found", "未找到指定的命名代理配置"
}

func resolveGroupRawProxyForTest(rawCfg map[string]any, groupID, nodeID string) (string, int, string, string) {
	wantGroup := proxy.SlugID(proxy.StripPrefix(groupID, "group:"))
	if wantGroup == "" {
		return "", http.StatusBadRequest, "invalid_request", "group_id 无效"
	}
	for _, groupItem := range proxy.ConfigList(rawCfg["proxy_groups"]) {
		if proxy.SlugID(cleanString(groupItem["id"])) != wantGroup {
			continue
		}
		rawNodes := proxy.ConfigList(groupItem["nodes"])
		if nodeID != "" {
			wantNodeSlug := proxy.SlugID(nodeID)
			for idx, node := range rawNodes {
				rawNodeID := cleanString(node["id"])
				effectiveID := rawNodeID
				if effectiveID == "" {
					effectiveID = fmt.Sprintf("node-%d", idx+1)
				}
				if rawNodeID == nodeID || effectiveID == nodeID ||
					(wantNodeSlug != "" && proxy.SlugID(effectiveID) == wantNodeSlug) {
					rawURL := strings.TrimSpace(cleanString(node["url"]))
					if rawURL == "" {
						return "", http.StatusBadRequest, "invalid_request", "该代理节点未设置代理地址"
					}
					return validateDirectTestProxyURL(rawURL)
				}
			}
			return "", http.StatusNotFound, "not_found", "未在代理组中找到指定节点"
		}
		for _, node := range rawNodes {
			if !bodyBool(node["enabled"], true) {
				continue
			}
			if rawURL := strings.TrimSpace(cleanString(node["url"])); rawURL != "" {
				return validateDirectTestProxyURL(rawURL)
			}
		}
		return "", http.StatusBadRequest, "invalid_request", "该代理组暂无已启用的可用代理节点"
	}
	return "", http.StatusNotFound, "not_found", "未找到指定的代理组"
}

func resolveDefaultEgressProxyForTest(rawCfg map[string]any) (string, bool, int, string, string) {
	defaultRef := strings.TrimSpace(cleanString(rawCfg["proxy"]))
	if defaultRef == "" {
		if basic, ok := rawCfg["basic"].(map[string]any); ok {
			defaultRef = strings.TrimSpace(cleanString(basic["proxy"]))
		}
	}
	if defaultRef == "" {
		if rt, ok := rawCfg["proxy_runtime"].(map[string]any); ok {
			defaultRef = strings.TrimSpace(cleanString(rt["single_proxy"]))
		}
	}
	lower := strings.ToLower(defaultRef)
	if defaultRef == "" || lower == proxy.SourceDirect || lower == "global" {
		return "", true, 0, "", ""
	}
	if strings.HasPrefix(lower, "profile:") {
		u, status, code, msg := resolveProfileRawProxyForTest(rawCfg, defaultRef)
		return u, false, status, code, msg
	}
	if strings.HasPrefix(lower, "group:") {
		u, status, code, msg := resolveGroupRawProxyForTest(rawCfg, defaultRef, "")
		return u, false, status, code, msg
	}
	u, status, code, msg := validateDirectTestProxyURL(defaultRef)
	return u, false, status, code, msg
}
