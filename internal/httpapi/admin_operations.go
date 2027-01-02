package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/ops"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/storage"
)

const adminOperationsBodyLimit = 1 << 20 // 1 MiB

// AccountScopeResolverDeps 注入账号作业作用域解析所需的只读依赖，使预览、提交与 GET /api/accounts
// 共享完全一致的账号读取、运行态快照、有效四态分类及多维筛选逻辑，绝不发生口径分叉。
type AccountScopeResolverDeps struct {
	Registry     *channels.Registry
	Pool         *accounts.Pool
	LoadAccounts func(ctx context.Context) ([]map[string]any, uint64, error)
	ProbeFor     func(accounts.AccountSnapshot) (channels.QuotaProbe, bool)
	RefresherFor func(accounts.AccountSnapshot) (channels.CredentialRefresher, bool)
	Clock        func() time.Time
}

// ResolveAccountScope 按与 GET /api/accounts 完全一致的口径解析 filter / ids / single 三种账号作用域：
//   - single / ids 严格仅按去凭据稳定不透明 ID 精确匹配，绝不回落匹配明文 token/cookie；
//   - filter 复用 filterAccountsWithEffective（keyword / status / status_mode / group_id / source_type / channel），
//     并显式拒绝未知筛选键、非法类型、非法 status_mode、未知状态值及已删除历史渠道，防止伪造筛选放大范围。
func ResolveAccountScope(ctx context.Context, deps AccountScopeResolverDeps, scope ops.AccountScope) (ops.ResolvedScope, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return ops.ResolvedScope{}, err
	}
	if deps.LoadAccounts == nil {
		return ops.ResolvedScope{}, ops.ErrStoreUnavailable
	}

	reg := deps.Registry
	if reg == nil {
		reg = channels.Default()
	}
	clockFn := deps.Clock
	if clockFn == nil {
		clockFn = adminAccountsClock
	}
	asOf := clockFn().UTC()

	rawAccounts, generation, err := deps.LoadAccounts(ctx)
	if err != nil {
		return ops.ResolvedScope{}, err
	}

	var runtimeMap map[string]accounts.AccountSnapshot
	if deps.Pool != nil {
		runtimeMap = deps.Pool.RuntimeSnapshotMap()
	}

	switch strings.ToLower(strings.TrimSpace(scope.Kind)) {
	case ops.ScopeKindSingle:
		targetID := strings.TrimSpace(scope.AccountID)
		if targetID == "" {
			return ops.ResolvedScope{}, fmt.Errorf("%w: single scope requires account_id", ops.ErrInvalidInput)
		}
		var cands []ops.ScopedAccountCandidate
		for _, raw := range rawAccounts {
			if raw == nil {
				continue
			}
			rtSnap := accounts.LookupRuntimeSnapshot(raw, runtimeMap)
			if accounts.StableOpaqueAccountID(raw, rtSnap) != targetID {
				continue
			}
			cls := accounts.ClassifyEffectiveAccount(raw, rtSnap, reg, asOf)
			if cand, ok := buildScopedAccountCandidate(raw, cls, rtSnap, deps.ProbeFor, deps.RefresherFor); ok {
				cands = append(cands, cand)
			}
			break
		}
		return ops.ResolvedScope{
			AccountsGeneration: generation,
			Candidates:         cands,
			ScopeSummary:       "single:" + ops.SanitizeText(targetID, 128),
		}, nil

	case ops.ScopeKindIDs:
		if len(scope.IDs) == 0 {
			return ops.ResolvedScope{}, fmt.Errorf("%w: ids scope requires non-empty ids", ops.ErrInvalidInput)
		}
		byID := make(map[string]ops.ScopedAccountCandidate, len(rawAccounts))
		for _, raw := range rawAccounts {
			if raw == nil {
				continue
			}
			rtSnap := accounts.LookupRuntimeSnapshot(raw, runtimeMap)
			id := accounts.StableOpaqueAccountID(raw, rtSnap)
			if id == "" {
				continue
			}
			if _, dup := byID[id]; dup {
				continue
			}
			cls := accounts.ClassifyEffectiveAccount(raw, rtSnap, reg, asOf)
			if cand, ok := buildScopedAccountCandidate(raw, cls, rtSnap, deps.ProbeFor, deps.RefresherFor); ok {
				byID[id] = cand
			}
		}
		cands := make([]ops.ScopedAccountCandidate, 0, len(scope.IDs))
		seen := make(map[string]struct{}, len(scope.IDs))
		for _, rawID := range scope.IDs {
			id := strings.TrimSpace(rawID)
			if id == "" {
				return ops.ResolvedScope{}, fmt.Errorf("%w: ids scope contains empty account id", ops.ErrInvalidInput)
			}
			if _, dup := seen[id]; dup {
				continue
			}
			seen[id] = struct{}{}
			if cand, ok := byID[id]; ok {
				cands = append(cands, cand)
			}
		}
		return ops.ResolvedScope{
			AccountsGeneration: generation,
			Candidates:         cands,
			ScopeSummary:       fmt.Sprintf("ids:%d", len(cands)),
		}, nil

	case ops.ScopeKindFilter:
		parsedFilter, err := parseStrictAccountJobFilter(scope.Filter)
		if err != nil {
			return ops.ResolvedScope{}, err
		}
		matchedRows := filterAccountsWithEffective(reg, rawAccounts, runtimeMap, parsedFilter.query, parsedFilter.statusMode, asOf)
		cands := make([]ops.ScopedAccountCandidate, 0, len(matchedRows))
		for _, row := range matchedRows {
			rtSnap := accounts.LookupRuntimeSnapshot(row.raw, runtimeMap)
			if cand, ok := buildScopedAccountCandidate(row.raw, row.cls, rtSnap, deps.ProbeFor, deps.RefresherFor); ok {
				cands = append(cands, cand)
			}
		}
		return ops.ResolvedScope{
			AccountsGeneration:  generation,
			Candidates:          cands,
			IsUnfilteredAllPool: parsedFilter.isUnfilteredAllPool,
			IsChannelOnlyFilter: parsedFilter.isChannelOnlyFilter,
			ScopeSummary:        parsedFilter.summary(len(cands)),
			NormalizedScope:     parsedFilter.normalizedMap(),
		}, nil

	default:
		return ops.ResolvedScope{}, fmt.Errorf("%w: scope.kind must be filter, ids, or single", ops.ErrInvalidInput)
	}
}

type parsedAccountJobFilter struct {
	keyword             string
	status              string
	statusMode          string
	groupID             string
	sourceType          string
	channel             string
	query               url.Values
	isUnfilteredAllPool bool
	isChannelOnlyFilter bool
}

func (f parsedAccountJobFilter) normalizedMap() map[string]any {
	out := map[string]any{
		"status_mode": f.statusMode,
	}
	if f.keyword != "" {
		out["keyword"] = ops.SanitizeText(f.keyword, 128)
	}
	if f.status != "" && !strings.EqualFold(f.status, "all") {
		out["status"] = f.status
	}
	if f.groupID != "" && !strings.EqualFold(f.groupID, "all") {
		out["group_id"] = f.groupID
	}
	if f.sourceType != "" && !strings.EqualFold(f.sourceType, "all") {
		out["source_type"] = f.sourceType
	}
	if f.channel != "" && !strings.EqualFold(f.channel, "all") {
		out["channel"] = f.channel
	}
	return out
}

func (f parsedAccountJobFilter) summary(matched int) string {
	parts := make([]string, 0, 5)
	if f.channel != "" && !strings.EqualFold(f.channel, "all") {
		parts = append(parts, "channel="+f.channel)
	}
	if f.sourceType != "" && !strings.EqualFold(f.sourceType, "all") {
		parts = append(parts, "source_type="+f.sourceType)
	}
	if f.groupID != "" && !strings.EqualFold(f.groupID, "all") {
		parts = append(parts, "group_id="+f.groupID)
	}
	if f.status != "" && !strings.EqualFold(f.status, "all") {
		parts = append(parts, "status="+f.status)
	}
	if f.keyword != "" {
		parts = append(parts, "keyword="+ops.SanitizeText(f.keyword, 32))
	}
	if len(parts) == 0 {
		return fmt.Sprintf("all_pool (%d)", matched)
	}
	return fmt.Sprintf("filter[%s] (%d)", strings.Join(parts, ", "), matched)
}

func parseStrictAccountJobFilter(raw map[string]any) (parsedAccountJobFilter, error) {
	out := parsedAccountJobFilter{
		statusMode: "effective",
		query:      url.Values{},
	}

	var channelAlias string
	for rawKey, rawVal := range raw {
		key := strings.ToLower(strings.TrimSpace(rawKey))
		if key == "" {
			return out, fmt.Errorf("%w: empty filter key", ops.ErrInvalidInput)
		}
		var strVal string
		if rawVal != nil {
			s, ok := rawVal.(string)
			if !ok {
				return out, fmt.Errorf("%w: filter.%s must be a string", ops.ErrInvalidInput, key)
			}
			strVal = strings.TrimSpace(s)
		}

		switch key {
		case "keyword":
			out.keyword = strVal
		case "status":
			out.status = strVal
		case "status_mode":
			if strVal != "" {
				lowerMode := strings.ToLower(strVal)
				if lowerMode != "effective" && lowerMode != "stored" {
					return out, fmt.Errorf("%w: filter.status_mode must be effective or stored", ops.ErrInvalidInput)
				}
				out.statusMode = lowerMode
			}
		case "group_id":
			out.groupID = strVal
		case "source_type":
			out.sourceType = strVal
		case "channel":
			out.channel = strVal
		case "channel_id":
			channelAlias = strVal
		default:
			return out, fmt.Errorf("%w: unsupported filter key %q", ops.ErrInvalidInput, key)
		}
	}

	if channelAlias != "" {
		if out.channel != "" && !strings.EqualFold(out.channel, channelAlias) {
			return out, fmt.Errorf("%w: conflicting filter.channel and filter.channel_id", ops.ErrInvalidInput)
		}
		out.channel = channelAlias
	}

	if out.channel != "" && !strings.EqualFold(out.channel, "all") {
		lowerCh := strings.ToLower(out.channel)
		if !accounts.IsRetainedChannelID(lowerCh) {
			return out, fmt.Errorf("%w: unsupported filter.channel %q", ops.ErrInvalidInput, out.channel)
		}
		out.channel = lowerCh
	}
	if out.sourceType != "" && !strings.EqualFold(out.sourceType, "all") {
		lowerSrc := strings.ToLower(out.sourceType)
		if !accounts.IsValidAccountSourceType(lowerSrc) && !accounts.IsRetainedChannelID(lowerSrc) {
			return out, fmt.Errorf("%w: unsupported filter.source_type %q", ops.ErrInvalidInput, out.sourceType)
		}
		out.sourceType = lowerSrc
	}
	if out.groupID != "" && strings.EqualFold(out.groupID, "all") {
		out.groupID = ""
	}
	if out.status != "" && !strings.EqualFold(out.status, "all") {
		if !isValidAccountFilterStatus(out.status) {
			return out, fmt.Errorf("%w: unsupported filter.status %q", ops.ErrInvalidInput, out.status)
		}
	}

	if out.keyword != "" {
		out.query.Set("keyword", out.keyword)
	}
	if out.status != "" {
		out.query.Set("status", out.status)
	}
	if out.groupID != "" {
		out.query.Set("group_id", out.groupID)
	}
	if out.sourceType != "" {
		out.query.Set("source_type", out.sourceType)
	}
	if out.channel != "" {
		out.query.Set("channel", out.channel)
	}
	out.query.Set("status_mode", out.statusMode)

	hasKeyword := out.keyword != ""
	hasStatus := out.status != "" && !strings.EqualFold(out.status, "all")
	hasGroup := out.groupID != "" && !strings.EqualFold(out.groupID, "all")
	hasChannel := (out.channel != "" && !strings.EqualFold(out.channel, "all")) ||
		(out.sourceType != "" && !strings.EqualFold(out.sourceType, "all"))
	out.isUnfilteredAllPool = !hasKeyword && !hasStatus && !hasGroup && !hasChannel
	out.isChannelOnlyFilter = hasChannel && !hasKeyword && !hasStatus && !hasGroup

	return out, nil
}

func isValidAccountFilterStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "normal", "正常", "limited", "限流", "abnormal", "异常", "disabled", "禁用":
		return true
	default:
		return false
	}
}

func buildScopedAccountCandidate(
	raw map[string]any,
	cls accounts.EffectiveClassification,
	runtimeSnap *accounts.AccountSnapshot,
	probeFor func(accounts.AccountSnapshot) (channels.QuotaProbe, bool),
	refresherFor func(accounts.AccountSnapshot) (channels.CredentialRefresher, bool),
) (ops.ScopedAccountCandidate, bool) {
	if raw == nil {
		return ops.ScopedAccountCandidate{}, false
	}
	id := accounts.StableOpaqueAccountID(raw, runtimeSnap)
	if id == "" {
		return ops.ScopedAccountCandidate{}, false
	}

	var (
		snap    accounts.AccountSnapshot
		hasSnap bool
	)
	if runtimeSnap != nil {
		snap = *runtimeSnap
		hasSnap = true
	} else if parsed, ok := accounts.SnapshotFromRaw(raw); ok {
		snap = parsed
		hasSnap = true
	}

	channelID := cls.ChannelID
	if channelID == "" && hasSnap {
		channelID = accounts.ChannelIDOf(snap.SourceType, snap.ChannelID)
	}
	sourceType := cleanString(raw["source_type"])
	if sourceType == "" && hasSnap {
		sourceType = snap.SourceType
	}
	groupID := cleanString(raw["group_id"])

	label := cleanString(raw["email"])
	if label == "" {
		label = cleanString(raw["user_id"])
	}
	if label == "" {
		label = id
	}
	label = ops.SanitizeText(label, 255)
	if label == "" || label == "[REDACTED]" {
		label = id
	}

	disabled := cls.EffectiveStatus == accounts.EffectiveStatusDisabled
	if hasSnap && accounts.IsDisabledAccount(snap) {
		disabled = true
	}
	status := cls.EffectiveStatus
	if status == "" {
		status = cleanString(raw["status"])
	}

	canProbe := false
	canRefresh := false
	var skipReasons map[string]string
	if hasSnap {
		if probeFor != nil {
			if p, ok := probeFor(snap); ok && p != nil {
				canProbe = true
			}
		} else if accounts.IsRetainedChannelID(channelID) {
			canProbe = true
		}
		if refresherFor != nil {
			if r, ok := refresherFor(snap); ok && r != nil {
				canRefresh = true
			}
		} else if channelID == "chatgpt" || channelID == "vivify" {
			canRefresh = true
		}
		if canRefresh && !disabled && channelID == "chatgpt" {
			if cleanString(raw["refresh_token"]) == "" {
				skipReasons = map[string]string{
					ops.AccountActionRefresh: "missing_refresh_token",
				}
			}
		}
	}

	return ops.ScopedAccountCandidate{
		AccountID:   id,
		Label:       label,
		ChannelID:   channelID,
		SourceType:  sourceType,
		GroupID:     groupID,
		Enabled:     !disabled,
		Status:      status,
		CanProbe:    canProbe,
		CanRefresh:  canRefresh,
		SkipReasons: skipReasons,
	}, true
}

// ResolveAccountScope 在 Server 上复用同一套账号读取、运行态快照与探活/续期解析能力，供内嵌/测试场景复用。
func (s *Server) ResolveAccountScope(ctx context.Context, scope ops.AccountScope) (ops.ResolvedScope, error) {
	if s == nil {
		return ops.ResolvedScope{}, ops.ErrStoreUnavailable
	}
	s.runtimeMu.RLock()
	pool := s.Accounts
	probeRef := s.ProbeRefresher
	tokRef := s.TokenRefresher
	s.runtimeMu.RUnlock()

	var probeFor func(accounts.AccountSnapshot) (channels.QuotaProbe, bool)
	if probeRef != nil {
		probeFor = probeRef.ProbeFor
	}
	var refresherFor func(accounts.AccountSnapshot) (channels.CredentialRefresher, bool)
	if tokRef != nil {
		refresherFor = tokRef.RefresherFor
	}

	return ResolveAccountScope(ctx, AccountScopeResolverDeps{
		Registry: s.registry(),
		Pool:     pool,
		LoadAccounts: func(c context.Context) ([]map[string]any, uint64, error) {
			items, genPtr, err := s.loadAccountsWithGenerationForAPI(c)
			if err != nil {
				return nil, 0, err
			}
			var gen uint64
			if genPtr != nil {
				gen = *genPtr
			}
			return items, gen, nil
		},
		ProbeFor:     probeFor,
		RefresherFor: refresherFor,
	}, scope)
}

func (s *Server) opsStore() *ops.Store {
	if s == nil {
		return nil
	}
	s.runtimeMu.RLock()
	store := s.OpsStore
	engine := s.AccountJobs
	s.runtimeMu.RUnlock()
	if store != nil {
		return store
	}
	if engine != nil {
		return engine.Store()
	}
	return nil
}

func (s *Server) accountJobs() *ops.AccountJobEngine {
	if s == nil {
		return nil
	}
	s.runtimeMu.RLock()
	engine := s.AccountJobs
	s.runtimeMu.RUnlock()
	return engine
}

// resolveClientIP 通过 Server 统一的可信反代解析器获取客户端真实 IP；
// 未配置可信代理或对端不在可信代理列表内时绝不采信 X-Forwarded-For / X-Real-IP。
func (s *Server) resolveClientIP(r *http.Request) string {
	if r == nil {
		return ""
	}
	if s != nil {
		resolver, proxyErr := s.currentTrustedProxyState()
		if proxyErr == nil {
			if addr, ok := resolver.Resolve(r); ok && addr.IsValid() {
				return addr.String()
			}
		}
	}
	if peer, ok := parseRemoteAddrIP(r.RemoteAddr); ok && peer.IsValid() {
		return peer.String()
	}
	return ""
}

// handleAPIAccountJobsPreview 处理 POST /api/account-jobs/preview：
// 只读预览目标数量、资格分布、generation 与确定性 preview_digest，绝不写入数据库或触发账号副作用。
func (s *Server) handleAPIAccountJobsPreview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		s.methodNotAllowed(w, r)
		return
	}
	identity, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	if inMaint, reason := s.isMaintenanceMode(); inMaint {
		s.writeMaintenanceMode(w, r, reason)
		return
	}

	var req ops.AccountJobPreviewRequest
	if err := decodeStrictAdminJSON(r, adminOperationsBodyLimit, &req); err != nil {
		s.writeAdminOperationError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	normParams, normErr := normalizeAccountJobParamsForHTTP(req.Action, req.Params)
	if normErr != nil {
		s.writeOpsError(w, r, normErr, "account_jobs_unavailable")
		return
	}
	req.Params = normParams

	engine := s.accountJobs()
	if engine == nil {
		if s.domainNotReady(storage.DomainAccounts) {
			s.writeBusinessStorageNotReady(w, r, storage.DomainAccounts)
			return
		}
		s.writeAdminOperationError(w, r, http.StatusServiceUnavailable, "account_jobs_unavailable", "账号并行作业引擎尚未启用")
		return
	}

	actorID := adminActorID(identity)
	result, err := engine.Preview(r.Context(), actorID, req)
	if err != nil {
		s.writeOpsError(w, r, err, "account_jobs_unavailable")
		return
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, result)
}

// handleAPIAccountJobsSubmit 处理 POST /api/account-jobs：
// 核验幂等键、generation、preview_digest 与删除确认后原子冻结目标并入队；
// 新建作业返回 202 Accepted，幂等重放返回 200 OK（均携带 idempotent_replay 标识）。
func (s *Server) handleAPIAccountJobsSubmit(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		s.methodNotAllowed(w, r)
		return
	}
	identity, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	if inMaint, reason := s.isMaintenanceMode(); inMaint {
		s.writeMaintenanceMode(w, r, reason)
		return
	}

	var req ops.AccountJobSubmitRequest
	if err := decodeStrictAdminJSON(r, adminOperationsBodyLimit, &req); err != nil {
		s.writeAdminOperationError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	normParams, normErr := normalizeAccountJobParamsForHTTP(req.Action, req.Params)
	if normErr != nil {
		s.writeOpsError(w, r, normErr, "account_jobs_unavailable")
		return
	}
	req.Params = normParams

	engine := s.accountJobs()
	if engine == nil {
		if s.domainNotReady(storage.DomainAccounts) {
			s.writeBusinessStorageNotReady(w, r, storage.DomainAccounts)
			return
		}
		s.writeAdminOperationError(w, r, http.StatusServiceUnavailable, "account_jobs_unavailable", "账号并行作业引擎尚未启用")
		return
	}

	actorID := adminActorID(identity)
	sourceIP := s.resolveClientIP(r)
	header, replayed, err := engine.Submit(r.Context(), actorID, sourceIP, req)
	if err != nil {
		s.writeOpsError(w, r, err, "account_jobs_unavailable")
		return
	}
	status := http.StatusAccepted
	if replayed {
		status = http.StatusOK
	}
	protocol.WriteJSONFor(w, r.Method, status, map[string]any{
		"operation":         header,
		"idempotent_replay": replayed,
	})
}

// handleAPIAdminOperationsList 处理 GET|HEAD /api/admin-operations：
// 分页查询当前实例代次（或显式跨代）的管理操作头与同条件聚合汇总，同时返回不受筛选限制的 global_active。
func (s *Server) handleAPIAdminOperationsList(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		s.methodNotAllowed(w, r)
		return
	}
	identity, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}

	filter, err := parseListOperationsQuery(r.URL.Query())
	if err != nil {
		s.writeAdminOperationError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	filter.ActorID = adminActorID(identity)
	store := s.opsStore()
	if store == nil {
		s.writeAdminOperationError(w, r, http.StatusServiceUnavailable, "admin_operations_unavailable", "管理操作仓库尚未启用")
		return
	}
	res, err := store.ListOperations(r.Context(), filter)
	if err != nil {
		s.writeOpsError(w, r, err, "admin_operations_unavailable")
		return
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, res)
}

// handleAPIAdminOperationDetail 处理 GET|HEAD /api/admin-operations/:id：
// 返回单个管理操作头与最多 MaxEventsPerOperation 条有界阶段事件。
func (s *Server) handleAPIAdminOperationDetail(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		s.methodNotAllowed(w, r)
		return
	}
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	opID := strings.TrimSpace(r.PathValue("id"))
	if opID == "" {
		s.writeAdminOperationError(w, r, http.StatusBadRequest, "invalid_request", "operation id is required")
		return
	}
	store := s.opsStore()
	if store == nil {
		s.writeAdminOperationError(w, r, http.StatusServiceUnavailable, "admin_operations_unavailable", "管理操作仓库尚未启用")
		return
	}
	header, events, err := store.GetOperation(r.Context(), opID)
	if err != nil {
		s.writeOpsError(w, r, err, "admin_operations_unavailable")
		return
	}
	if events == nil {
		events = []ops.OperationEvent{}
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{
		"operation": header,
		"events":    events,
	})
}

// handleAPIAdminOperationItems 处理 GET|HEAD /api/admin-operations/:id/items：
// 按冻结顺序分页读取批次逐项结果槽，支持 status 与 only_abnormal 筛选。
func (s *Server) handleAPIAdminOperationItems(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		s.methodNotAllowed(w, r)
		return
	}
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	opID := strings.TrimSpace(r.PathValue("id"))
	if opID == "" {
		s.writeAdminOperationError(w, r, http.StatusBadRequest, "invalid_request", "operation id is required")
		return
	}
	filter, err := parseListOperationItemsQuery(r.URL.Query())
	if err != nil {
		s.writeAdminOperationError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	store := s.opsStore()
	if store == nil {
		s.writeAdminOperationError(w, r, http.StatusServiceUnavailable, "admin_operations_unavailable", "管理操作仓库尚未启用")
		return
	}
	res, err := store.ListOperationItems(r.Context(), opID, filter)
	if err != nil {
		s.writeOpsError(w, r, err, "admin_operations_unavailable")
		return
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, res)
}

// handleAPIAdminOperationCancel 处理 POST /api/admin-operations/:id/cancel：
// 幂等请求取消单个可取消批作业并中止其独立执行上下文，绝不影响其他并发批次。
func (s *Server) handleAPIAdminOperationCancel(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		s.methodNotAllowed(w, r)
		return
	}
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	if inMaint, reason := s.isMaintenanceMode(); inMaint {
		s.writeMaintenanceMode(w, r, reason)
		return
	}
	opID := strings.TrimSpace(r.PathValue("id"))
	if opID == "" {
		s.writeAdminOperationError(w, r, http.StatusBadRequest, "invalid_request", "operation id is required")
		return
	}

	var (
		header ops.OperationHeader
		err    error
	)
	if engine := s.accountJobs(); engine != nil {
		header, err = engine.Cancel(r.Context(), opID)
	} else if store := s.opsStore(); store != nil {
		header, err = store.RequestCancel(r.Context(), opID)
	} else {
		s.writeAdminOperationError(w, r, http.StatusServiceUnavailable, "account_jobs_unavailable", "账号并行作业引擎尚未启用")
		return
	}
	if err != nil {
		s.writeOpsError(w, r, err, "account_jobs_unavailable")
		return
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{
		"operation": header,
	})
}

func normalizeAccountJobParamsForHTTP(rawAction string, params ops.AccountJobParams) (ops.AccountJobParams, error) {
	action := strings.ToLower(strings.TrimSpace(rawAction))
	params.GroupID = strings.TrimSpace(params.GroupID)
	params.ConfirmPhrase = strings.TrimSpace(params.ConfirmPhrase)

	if action == ops.AccountActionGroup {
		if params.GroupID == "__ungrouped__" {
			params.GroupID = ""
			params.ClearGroup = true
		} else if params.GroupID != "" && params.ClearGroup {
			return params, fmt.Errorf("%w: group_id and clear_group cannot both be set", ops.ErrInvalidInput)
		} else if params.GroupID == "" && !params.ClearGroup {
			return params, fmt.Errorf("%w: group action requires group_id or clear_group=true", ops.ErrInvalidInput)
		} else if params.GroupID != "" {
			params.GroupID = proxy.SlugID(proxy.StripPrefix(params.GroupID, "group:"))
			if params.GroupID == "" {
				return params, fmt.Errorf("%w: invalid group_id", ops.ErrInvalidInput)
			}
		}
	}
	return params, nil
}

func decodeStrictAdminJSON(r *http.Request, limit int64, dst any) error {
	if r == nil || r.Body == nil {
		return errors.New("请求体不能为空")
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return errors.New("读取请求体失败")
	}
	if int64(len(raw)) > limit {
		return errors.New("请求体超过大小限制")
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return errors.New("请求体不能为空")
	}
	if trimmed[0] != '{' {
		return errors.New("请求体必须是 JSON 对象")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("请求体格式错误：%s", ops.SanitizeText(err.Error(), 200))
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("请求体只能包含单个 JSON 对象")
	}
	return nil
}

var allowedListOperationsQueryParams = map[string]bool{
	"module":                       true,
	"action":                       true,
	"status":                       true,
	"kind":                         true,
	"actor_type":                   true,
	"operation_id":                 true,
	"idempotency_key":              true,
	"target_type":                  true,
	"target_id":                    true,
	"q":                            true,
	"start_ms":                     true,
	"end_ms":                       true,
	"include_previous_generations": true,
	"page":                         true,
	"page_size":                    true,
}

func parseListOperationsQuery(query url.Values) (ops.ListOperationsFilter, error) {
	for k, vals := range query {
		if !allowedListOperationsQueryParams[k] {
			return ops.ListOperationsFilter{}, fmt.Errorf("unsupported query parameter %q", k)
		}
		if len(vals) > 1 {
			return ops.ListOperationsFilter{}, fmt.Errorf("duplicate query parameter %q", k)
		}
	}

	filter := ops.ListOperationsFilter{
		Module:         strings.TrimSpace(query.Get("module")),
		Action:         strings.TrimSpace(query.Get("action")),
		Status:         strings.ToLower(strings.TrimSpace(query.Get("status"))),
		Kind:           strings.ToLower(strings.TrimSpace(query.Get("kind"))),
		ActorType:      strings.ToLower(strings.TrimSpace(query.Get("actor_type"))),
		OperationID:    strings.TrimSpace(query.Get("operation_id")),
		IdempotencyKey: strings.TrimSpace(query.Get("idempotency_key")),
		TargetType:     strings.TrimSpace(query.Get("target_type")),
		TargetID:       strings.TrimSpace(query.Get("target_id")),
		Query:          strings.TrimSpace(query.Get("q")),
		Page:           1,
		PageSize:       ops.DefaultPageSize,
	}
	if filter.ActorType != "" {
		switch filter.ActorType {
		case "admin", "unauthenticated_security":
		default:
			return filter, fmt.Errorf("invalid actor_type %q", filter.ActorType)
		}
	}
	if utf8.RuneCountInString(filter.OperationID) > 64 {
		return filter, errors.New("operation_id exceeds max length 64")
	}
	if utf8.RuneCountInString(filter.IdempotencyKey) > 128 {
		return filter, errors.New("idempotency_key exceeds max length 128")
	}
	if filter.IdempotencyKey != "" && filter.Module == "" {
		return filter, errors.New("idempotency_key requires module")
	}
	if filter.Kind != "" {
		switch filter.Kind {
		case ops.OpKindSync, ops.OpKindBatchJob, ops.OpKindSecurityEvent:
		default:
			return filter, fmt.Errorf("invalid kind %q", filter.Kind)
		}
	}
	if filter.Status != "" && filter.Status != "active" {
		switch filter.Status {
		case ops.OpStatusQueued, ops.OpStatusRunning, ops.OpStatusCancelRequested,
			ops.OpStatusSucceeded, ops.OpStatusPartial, ops.OpStatusFailed,
			ops.OpStatusCancelled, ops.OpStatusInterrupted, ops.OpStatusRejected, ops.OpStatusUncertain:
		default:
			return filter, fmt.Errorf("invalid status %q", filter.Status)
		}
	}
	if rawStart := strings.TrimSpace(query.Get("start_ms")); rawStart != "" {
		v, err := strconv.ParseInt(rawStart, 10, 64)
		if err != nil || v < 0 {
			return filter, errors.New("start_ms must be a non-negative integer")
		}
		filter.StartMs = &v
	}
	if rawEnd := strings.TrimSpace(query.Get("end_ms")); rawEnd != "" {
		v, err := strconv.ParseInt(rawEnd, 10, 64)
		if err != nil || v < 0 {
			return filter, errors.New("end_ms must be a non-negative integer")
		}
		filter.EndMs = &v
	}
	if filter.StartMs != nil && filter.EndMs != nil && *filter.StartMs > *filter.EndMs {
		return filter, errors.New("start_ms must not exceed end_ms")
	}
	if rawInc := strings.TrimSpace(query.Get("include_previous_generations")); rawInc != "" {
		b, err := parseStrictQueryBool(rawInc)
		if err != nil {
			return filter, errors.New("include_previous_generations must be a boolean")
		}
		filter.IncludePreviousGenerations = b
	}
	page, pageSize, err := parseOpsPageParams(query)
	if err != nil {
		return filter, err
	}
	filter.Page = page
	filter.PageSize = pageSize
	return filter, nil
}

var allowedListOperationItemsQueryParams = map[string]bool{
	"status":        true,
	"only_abnormal": true,
	"page":          true,
	"page_size":     true,
}

func parseListOperationItemsQuery(query url.Values) (ops.ListItemsFilter, error) {
	for k, vals := range query {
		if !allowedListOperationItemsQueryParams[k] {
			return ops.ListItemsFilter{}, fmt.Errorf("unsupported query parameter %q", k)
		}
		if len(vals) > 1 {
			return ops.ListItemsFilter{}, fmt.Errorf("duplicate query parameter %q", k)
		}
	}
	filter := ops.ListItemsFilter{
		Status:   strings.ToLower(strings.TrimSpace(query.Get("status"))),
		Page:     1,
		PageSize: ops.DefaultPageSize,
	}
	if filter.Status != "" {
		switch filter.Status {
		case ops.ItemStatusQueued, ops.ItemStatusRunning, ops.ItemStatusSucceeded,
			ops.ItemStatusSkipped, ops.ItemStatusFailed, ops.ItemStatusCancelled, ops.ItemStatusUnknown:
		default:
			return filter, fmt.Errorf("invalid item status %q", filter.Status)
		}
	}
	if rawAbn := strings.TrimSpace(query.Get("only_abnormal")); rawAbn != "" {
		b, err := parseStrictQueryBool(rawAbn)
		if err != nil {
			return filter, errors.New("only_abnormal must be a boolean")
		}
		filter.OnlyAbnormal = b
	}
	page, pageSize, err := parseOpsPageParams(query)
	if err != nil {
		return filter, err
	}
	filter.Page = page
	filter.PageSize = pageSize
	return filter, nil
}

func parseOpsPageParams(query url.Values) (page, pageSize int, err error) {
	page = 1
	pageSize = ops.DefaultPageSize
	if rawPage := strings.TrimSpace(query.Get("page")); rawPage != "" {
		n, convErr := strconv.Atoi(rawPage)
		if convErr != nil || n < 1 {
			return 0, 0, errors.New("page must be an integer >= 1")
		}
		page = n
	}
	if rawSize := strings.TrimSpace(query.Get("page_size")); rawSize != "" {
		n, convErr := strconv.Atoi(rawSize)
		if convErr != nil || n < 1 {
			return 0, 0, errors.New("page_size must be an integer >= 1")
		}
		if n > ops.MaxPageSize {
			n = ops.MaxPageSize
		}
		pageSize = n
	}
	return page, pageSize, nil
}

func parseStrictQueryBool(raw string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "true", "1":
		return true, nil
	case "false", "0":
		return false, nil
	default:
		return false, errors.New("invalid boolean")
	}
}

func adminActorID(identity *auth.Identity) string {
	if identity != nil {
		if id := strings.TrimSpace(identity.ID); id != "" {
			return id
		}
	}
	return "admin"
}

func (s *Server) writeOpsError(w http.ResponseWriter, r *http.Request, err error, unavailableCode string) {
	if unavailableCode == "" {
		unavailableCode = "account_jobs_unavailable"
	}
	switch {
	case errors.Is(err, ops.ErrInvalidInput), errors.Is(err, ops.ErrInvalidGroup):
		s.writeAdminOperationError(w, r, http.StatusBadRequest, "invalid_request", ops.SanitizeText(err.Error(), 300))
	case errors.Is(err, ops.ErrConfirmationRequired):
		s.writeAdminOperationError(w, r, http.StatusBadRequest, "confirmation_required", ops.SanitizeText(err.Error(), 300))
	case errors.Is(err, ops.ErrEmptyScope):
		s.writeAdminOperationError(w, r, http.StatusBadRequest, "empty_target", "当前范围未匹配任何目标账号")
	case errors.Is(err, ops.ErrScopeChanged):
		s.writeAdminOperationError(w, r, http.StatusConflict, "scope_changed", "目标范围自预览后已发生变化，请重新预览确认")
	case errors.Is(err, ops.ErrIdempotencyConflict):
		s.writeAdminOperationError(w, r, http.StatusConflict, "idempotency_conflict", "相同的幂等键已用于不同参数的请求")
	case errors.Is(err, ops.ErrNotCancellable):
		s.writeAdminOperationError(w, r, http.StatusConflict, "not_cancellable", "该管理操作当前不可取消")
	case errors.Is(err, ops.ErrOperationNotFound):
		s.writeAdminOperationError(w, r, http.StatusNotFound, "operation_not_found", "未找到指定的管理操作")
	case errors.Is(err, ops.ErrQueueSaturated):
		s.writeAdminOperationError(w, r, http.StatusTooManyRequests, "queue_saturated", "并发管理作业队列已满，请稍后重试")
	case errors.Is(err, ops.ErrEnginePaused):
		s.writeAdminOperationError(w, r, http.StatusServiceUnavailable, "maintenance_mode", "作业引擎当前因维护模式已暂停受理")
	case errors.Is(err, ops.ErrStoreUnavailable):
		s.writeAdminOperationError(w, r, http.StatusServiceUnavailable, unavailableCode, "管理操作服务暂不可用")
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		s.writeAdminOperationError(w, r, http.StatusServiceUnavailable, "cancelled", "管理操作请求已取消或超时")
	default:
		if s != nil && s.Logger != nil {
			s.Logger.Error(map[string]any{
				"event": "admin_operation_error",
				"error": ops.SanitizeText(err.Error(), 300),
			})
		}
		s.writeAdminOperationError(w, r, http.StatusInternalServerError, "admin_operation_failed", "管理操作处理失败，请稍后重试")
	}
}

func (s *Server) writeAdminOperationError(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	protocol.WriteJSONFor(w, r.Method, status, map[string]any{
		"detail": map[string]any{
			"error": message,
			"code":  code,
		},
	})
}
