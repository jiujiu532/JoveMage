package accounts

// 本文件实现 Track A quota/freshness/probe 本地可验证切片的核心：ProbeRefresher。
//
// 闭环对齐 Python account_service.evaluate_account_pool(refresh_stale=True) +
// fetch_remote_info + apply_probe_outcome：
//  1. 从号池选出「过期未探」账号（status==正常、有 access_token、last_remote_checked_at
//     不在新鲜窗口、且没有 recent attempt）。
//  2. 按渠道解析 QuotaProbe（本 slice 用 fake transport 注入，不访问真实上游）。
//  3. 把四态结论回写：durable（JSON 后端）经 AccountsRepository.ApplyProbeResults 一次
//     提交并 reconcile 号池；无 durable（内存后端）直接对号池 ApplyProbeResult。
//  4. 返回 Python 兼容的 freshness/metrics 投影（current_quota / current_available /
//     estimated_quota / estimated_available / unconfirmed_available /
//     unknown_quota_count / pool_freshness_seconds / pool_last_checked_at）。
//
// 安全约束：
//   - 只写 credential-free 标量字段（status/quota/image_quota_unknown/restore_at 与
//     last_remote_check_* 痕迹），不写 access_token/cookie/proxy。
//   - error 消息经 observability.RedactAuth 脱敏（最多 300 字节）。
//   - owner gate 由 HTTP 层 control.Manager.WithWrite(DomainAccounts, ...) 统一施加，
//     本包不依赖 control。Go 默认 flag 关闭，切片不自动接线生产 probe。

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/observability"
)

const (
	// DefaultProbeBatchSize 对齐 Python _POOL_HEALTH_REFRESH_BATCH_SIZE。
	DefaultProbeBatchSize = 10
	// DefaultLimitedRecheckInterval 是限流/耗尽账号在未记录明确重置时间字段时的默认兜底复查间隔。
	DefaultLimitedRecheckInterval = 1 * time.Hour
	probeEvent                    = "probe"
)

// ProbeApply 是一次探活后对单个账号的应用载荷。Identity 是 opaque account identity
// （token:/cookie: SHA-256 前缀）；ExpectedCredDigest 记录探活开始前的凭据与更新时间戳指纹，
// 写回前在写锁内核对，防止陈旧探活覆盖新凭据状态；Transition 承载状态/配额/检查痕迹；
// RestoreAt 是 image_gen reset_after（同步落盘，供展示与重置到期复查）。
type ProbeApply struct {
	Identity           string
	ExpectedCredDigest string
	Transition
	RestoreAt string
}

// ProbeCounts 是单轮探活的四态结论计数。
type ProbeCounts struct {
	OK          int `json:"ok"`
	Exhausted   int `json:"exhausted"`
	Invalid     int `json:"invalid"`
	Unreachable int `json:"unreachable"`
}

// ProbeRefreshResult 是 POST /api/accounts/probe 的结果投影。
// 内嵌 Metrics 提供 Python 兼容的 freshness 投影；Probed 提供四态计数。
type ProbeRefreshResult struct {
	Metrics
	Probed             ProbeCounts
	Refreshed          int
	Errors             []string
	Generation         uint64
	CurrentGeneration  uint64
	PreviousGeneration uint64
	Degraded           bool
}

// ProbeOptions 是 ProbeRefresher.Refresh 的入参。
type ProbeOptions struct {
	// SourceType 限制只刷新该 source_type 的账号；空表示默认号池（不含旁路）。
	SourceType string
	// BatchSize 覆盖默认批量（10）；<=0 时用默认。
	BatchSize int
}

// ProbeRefresher 是 Track A quota/freshness/probe 的核心管理器。
//   - Pool 是运行期号池（必须非 nil）。
//   - Durable 是可选 accounts 域写端口；nil 时只更新内存号池（不持久化）。
//   - ProbeFor 把账号解析为渠道 QuotaProbe；nil/返回 false 记 unreachable attempt。
//   - Now/Freshness 控制新鲜度判断与时间戳；BatchSize 控制单轮批量。
type ProbeRefresher struct {
	Pool      *Pool
	Durable   AccountProbeRepository
	ProbeFor  func(AccountSnapshot) (channels.QuotaProbe, bool)
	Now       func() time.Time
	Freshness time.Duration
	BatchSize int
}

// AccountProbeRepository 是探活结果落盘的账号域写端口；*AccountsRepository 满足它。
type AccountProbeRepository interface {
	Generation() uint64
	ApplyProbeResults(ctx context.Context, updates []ProbeApply, meta WriteMeta, actor Actor, now time.Time) (ProbeCommitResult, error)
}

func (r *ProbeRefresher) now() time.Time {
	if r == nil || r.Now == nil {
		return time.Now().UTC()
	}
	return r.Now().UTC()
}

func (r *ProbeRefresher) freshness() time.Duration {
	if r == nil {
		return DefaultFreshness
	}
	return FreshnessWindow(r.Freshness)
}

func (r *ProbeRefresher) batchSize() int {
	if r == nil || r.BatchSize <= 0 {
		return DefaultProbeBatchSize
	}
	return r.BatchSize
}

// ProbePlan 是探活阶段产物：可提交的 updates 与计数。PlanProbe 只读号池并执行
// 网络探活，不写 pool/durable、不推进 generation、不获取 owner permit。
type ProbePlan struct {
	SourceType string
	Updates    []ProbeApply
	Counts     ProbeCounts
	Refreshed  int
}

// PlanProbe 在无写锁下选择过期账号并执行网络探活。调用方必须在后续 Commit
// 外层取得 accounts owner permit 后提交结果。
func (r *ProbeRefresher) PlanProbe(ctx context.Context, opts ProbeOptions) (ProbePlan, error) {
	var zero ProbePlan
	if r == nil || r.Pool == nil {
		return zero, errors.New("accounts: nil ProbeRefresher")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	now := r.now()
	freshness := r.freshness()
	sourceType := strings.ToLower(strings.TrimSpace(opts.SourceType))

	var snapshots []AccountSnapshot
	if sourceType == "" {
		// 全池巡检：扫描包括 chatgpt、vivify、igly 在内的所有保留渠道账号。
		snapshots = r.Pool.AllSnapshots()
	} else {
		snapshots = r.Pool.Snapshot(Filter{SourceType: sourceType})
	}
	stale := make([]AccountSnapshot, 0)
	for _, account := range snapshots {
		if sourceType != "" && strings.ToLower(account.SourceType) != sourceType {
			continue
		}
		if isStaleForProbe(account, now, freshness) {
			stale = append(stale, account)
		}
	}
	// 对齐 Python：最久未确认的账号优先。
	sort.SliceStable(stale, func(i, j int) bool {
		return stale[i].LastRemoteChecked.Before(stale[j].LastRemoteChecked)
	})
	batchSize := r.batchSize()
	if opts.BatchSize > 0 {
		batchSize = opts.BatchSize
	}
	if len(stale) > batchSize {
		stale = stale[:batchSize]
	}

	plan := ProbePlan{
		SourceType: sourceType,
		Updates:    make([]ProbeApply, 0, len(stale)),
	}
	for _, account := range stale {
		apply, ok := r.probeOne(ctx, account, now)
		if !ok {
			// ctx 取消：放弃本批，保留已探结果不落盘（幂等，下次重探）。
			return zero, ctx.Err()
		}
		plan.Updates = append(plan.Updates, apply)
		switch apply.LastResult {
		case "ok":
			plan.Counts.OK++
		case "exhausted":
			plan.Counts.Exhausted++
		case "invalid":
			plan.Counts.Invalid++
		default:
			plan.Counts.Unreachable++
		}
		if apply.LastResult != "unreachable" {
			plan.Refreshed++
		}
	}
	return plan, nil
}

// Commit 将已完成的探活计划应用到号池/持久化仓库。网络探活不得放进此方法；
// 调用方应在 control.Manager.WithWrite(DomainAccounts, ...) 闭包内调用。
func (r *ProbeRefresher) Commit(ctx context.Context, plan ProbePlan) (ProbeRefreshResult, error) {
	var zero ProbeRefreshResult
	if r == nil || r.Pool == nil {
		return zero, errors.New("accounts: nil ProbeRefresher")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	now := r.now()
	// Plan 与 Commit 之间可能有另一轮探活或管理端更新。只提交仍然处于
	// stale 状态的 identity，避免旧观察覆盖较新的状态/配额；该检查不替代
	// durable repository 的 reload/checksum/generation 保护。
	currentByIdentity := make(map[string]AccountSnapshot)
	for _, account := range r.Pool.AllSnapshots() {
		if identity := account.Identity(); identity != "" {
			currentByIdentity[identity] = account
		}
	}
	updates := make([]ProbeApply, 0, len(plan.Updates))
	for _, update := range plan.Updates {
		account, ok := currentByIdentity[update.Identity]
		if !ok || !isStaleForProbe(account, now, r.freshness()) {
			continue
		}
		if update.ExpectedCredDigest != "" && AccountProbeCredentialFingerprint(account) != update.ExpectedCredDigest {
			continue
		}
		updates = append(updates, update)
	}
	var (
		appliedUpdates []ProbeApply
		commit         ProbeCommitResult
		err            error
	)
	if r.Durable != nil {
		commit, err = r.Durable.ApplyProbeResults(ctx, updates, WriteMeta{}, Actor{}, now)
		if err != nil {
			return zero, err
		}
		appliedSet := make(map[string]bool, len(commit.AppliedIdentities))
		for _, id := range commit.AppliedIdentities {
			appliedSet[id] = true
		}
		if len(commit.AppliedIdentities) > 0 || len(commit.SkippedStale) > 0 || len(commit.NotFound) > 0 {
			for _, update := range updates {
				if appliedSet[update.Identity] {
					appliedUpdates = append(appliedUpdates, update)
				}
			}
		} else if commit.Updated == len(updates) {
			appliedUpdates = updates
		}
	} else {
		appliedUpdates = make([]ProbeApply, 0, len(updates))
		for _, apply := range updates {
			if r.Pool.ApplyProbeResultIfMatch(apply.Identity, apply.ExpectedCredDigest, apply.Transition) {
				appliedUpdates = append(appliedUpdates, apply)
			}
		}
	}
	result := ProbeRefreshResult{}
	for _, update := range appliedUpdates {
		switch update.LastResult {
		case "ok":
			result.Probed.OK++
		case "exhausted":
			result.Probed.Exhausted++
		case "invalid":
			result.Probed.Invalid++
		default:
			result.Probed.Unreachable++
		}
		if update.LastResult != "unreachable" {
			result.Refreshed++
		}
	}
	if r.Durable != nil {
		result.Generation = commit.Generation
		result.CurrentGeneration = commit.CurrentGeneration
		result.PreviousGeneration = commit.PreviousGeneration
		result.Degraded = commit.Degraded
		result.Errors = commit.Errors
	} else {
		result.Generation = r.Pool.AppliedGeneration()
		result.CurrentGeneration = result.Generation
		result.PreviousGeneration = result.Generation
	}
	if strings.TrimSpace(plan.SourceType) != "" {
		result.Metrics = r.Pool.Metrics(Filter{SourceType: plan.SourceType})
	} else {
		result.Metrics = Evaluate(r.Pool.AllSnapshots(), r.now(), r.freshness())
	}
	return result, nil
}

// Refresh 保留给包内调用方的兼容组合入口；HTTP 路径应拆成 PlanProbe 与 Commit，
// 避免网络探活持有 owner/跨进程写锁。
func (r *ProbeRefresher) Refresh(ctx context.Context, opts ProbeOptions) (ProbeRefreshResult, error) {
	plan, err := r.PlanProbe(ctx, opts)
	if err != nil {
		return ProbeRefreshResult{}, err
	}
	return r.Commit(ctx, plan)
}

// SingleProbeOutcome 描述单账号精确探活的逐项执行结果（不回退到全池或渠道抽样）。
type SingleProbeOutcome struct {
	Identity   string
	Status     string // "succeeded" | "skipped" | "failed"
	Result     string // "ok" | "exhausted" | "invalid" | "unreachable" | "skipped" | "not_found" | "conflict"
	ReasonCode string
	Message    string
	Quota      *int
	RestoreAt  string
}

// ProbeSingleByIdentity 仅对指定不透明 identity 的单个账号执行精确远端额度探活并落盘，
// 绝不回落到渠道抽样或全池巡检；显式单号探活绕过新鲜度窗口跳过，但严格保留禁用拦截、
// 强制代理（通过 ProbeFor 注入）与凭据指纹 CAS 防覆盖校验。
func (r *ProbeRefresher) ProbeSingleByIdentity(ctx context.Context, identity string) (SingleProbeOutcome, error) {
	var zero SingleProbeOutcome
	if r == nil || r.Pool == nil {
		return zero, errors.New("accounts: nil ProbeRefresher")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	targetID := strings.TrimSpace(identity)
	if targetID == "" {
		return SingleProbeOutcome{
			Identity:   "",
			Status:     "skipped",
			Result:     "not_found",
			ReasonCode: "account_not_found",
			Message:    "account identity is required",
		}, nil
	}

	account, found := r.Pool.GetAccountByStrictID(targetID)
	if !found {
		return SingleProbeOutcome{
			Identity:   targetID,
			Status:     "skipped",
			Result:     "not_found",
			ReasonCode: "account_not_found",
			Message:    "account not found",
		}, nil
	}
	if IsDisabledAccount(account) {
		return SingleProbeOutcome{
			Identity:   targetID,
			Status:     "skipped",
			Result:     "skipped",
			ReasonCode: "account_disabled",
			Message:    "account is disabled",
		}, nil
	}
	if r.ProbeFor == nil {
		return SingleProbeOutcome{
			Identity:   targetID,
			Status:     "skipped",
			Result:     "skipped",
			ReasonCode: "probe_unsupported",
			Message:    "probe is not supported for this account",
		}, nil
	}
	probe, ok := r.ProbeFor(account)
	if !ok || probe == nil {
		return SingleProbeOutcome{
			Identity:   targetID,
			Status:     "skipped",
			Result:     "skipped",
			ReasonCode: "probe_unsupported",
			Message:    "probe is not supported for this account",
		}, nil
	}

	// 网络探活在任何号池/数据库写锁之外执行。
	now := r.now()
	apply, completed := r.probeWith(ctx, account, probe, now)
	if !completed {
		return zero, ctx.Err()
	}
	if strings.TrimSpace(apply.Identity) == "" {
		apply.Identity = targetID
	}

	transition := apply.Transition
	if transition.RestoreAt == "" && strings.TrimSpace(apply.RestoreAt) != "" {
		transition.RestoreAt = strings.TrimSpace(apply.RestoreAt)
	}

	if r.Durable != nil {
		commit, err := r.Durable.ApplyProbeResults(ctx, []ProbeApply{apply}, WriteMeta{}, Actor{}, now)
		if err != nil {
			return zero, err
		}
		if containsIdentity(commit.SkippedStale, apply.Identity) || len(commit.SkippedStale) > 0 {
			return SingleProbeOutcome{
				Identity:   targetID,
				Status:     "failed",
				Result:     "conflict",
				ReasonCode: "stale_credential_conflict",
				Message:    "account credentials changed during probe",
			}, nil
		}
		if containsIdentity(commit.NotFound, apply.Identity) || len(commit.NotFound) > 0 {
			return SingleProbeOutcome{
				Identity:   targetID,
				Status:     "skipped",
				Result:     "not_found",
				ReasonCode: "account_deleted",
				Message:    "account deleted during probe",
			}, nil
		}
		if commit.Updated == 0 && !containsIdentity(commit.AppliedIdentities, apply.Identity) {
			return SingleProbeOutcome{
				Identity:   targetID,
				Status:     "failed",
				Result:     "conflict",
				ReasonCode: "stale_credential_conflict",
				Message:    "probe result was not applied",
			}, nil
		}
		// 持久仓库已成功应用后，按同指纹安全同步内存号池（兼容未自动 reconcile 的自定义仓库实现）。
		_ = r.Pool.ApplyProbeResultIfMatch(apply.Identity, apply.ExpectedCredDigest, transition)
	} else {
		if !r.Pool.ApplyProbeResultIfMatch(apply.Identity, apply.ExpectedCredDigest, transition) {
			_, stillExists := r.Pool.GetAccountByStrictID(apply.Identity)
			if !stillExists {
				return SingleProbeOutcome{
					Identity:   targetID,
					Status:     "skipped",
					Result:     "not_found",
					ReasonCode: "account_deleted",
					Message:    "account deleted during probe",
				}, nil
			}
			return SingleProbeOutcome{
				Identity:   targetID,
				Status:     "failed",
				Result:     "conflict",
				ReasonCode: "stale_credential_conflict",
				Message:    "account credentials changed during probe",
			}, nil
		}
	}

	return singleProbeOutcomeFromApply(targetID, apply), nil
}

func (r *ProbeRefresher) probeWith(ctx context.Context, account AccountSnapshot, probe channels.QuotaProbe, now time.Time) (ProbeApply, bool) {
	if err := ctx.Err(); err != nil {
		return ProbeApply{}, false
	}
	effectiveAccount := account
	var (
		result channels.QuotaProbeResult
		err    error
	)
	if rp, ok := probe.(RefreshedSnapshotProbe); ok {
		var latest *AccountSnapshot
		result, latest, err = rp.ProbeWithLatestSnapshot(ctx, account.ProbeView())
		if latest != nil && strings.TrimSpace(latest.Identity()) != "" {
			effectiveAccount = *latest
		}
	} else {
		result, err = probe.Probe(ctx, account.ProbeView())
	}
	if err != nil {
		if ctx.Err() != nil {
			return ProbeApply{}, false
		}
		effective := resolveProbeErrorResult(result, err)
		return probeApplyFromResult(effectiveAccount, effective, now, redactProbeError(err)), true
	}
	return probeApplyFromResult(effectiveAccount, result, now, ""), true
}

func singleProbeOutcomeFromApply(identity string, apply ProbeApply) SingleProbeOutcome {
	var msg string
	if apply.LastError != nil && strings.TrimSpace(*apply.LastError) != "" {
		msg = observability.RedactAuth(*apply.LastError, 300)
	}
	restoreAt := firstNonEmptyTrim(apply.Transition.RestoreAt, apply.RestoreAt)
	var quotaCopy *int
	if apply.Quota != nil {
		v := *apply.Quota
		quotaCopy = &v
	}

	switch apply.LastResult {
	case "ok":
		return SingleProbeOutcome{
			Identity:  identity,
			Status:    "succeeded",
			Result:    "ok",
			Message:   msg,
			Quota:     quotaCopy,
			RestoreAt: restoreAt,
		}
	case "exhausted":
		return SingleProbeOutcome{
			Identity:   identity,
			Status:     "succeeded",
			Result:     "exhausted",
			ReasonCode: "quota_exhausted",
			Message:    msg,
			Quota:      quotaCopy,
			RestoreAt:  restoreAt,
		}
	case "invalid":
		return SingleProbeOutcome{
			Identity:   identity,
			Status:     "succeeded",
			Result:     "invalid",
			ReasonCode: "credential_invalid",
			Message:    msg,
			Quota:      quotaCopy,
		}
	default:
		return SingleProbeOutcome{
			Identity:   identity,
			Status:     "failed",
			Result:     "unreachable",
			ReasonCode: "upstream_unreachable",
			Message:    msg,
		}
	}
}

func containsIdentity(list []string, target string) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}

// RefreshedSnapshotProbe 可选接口：当探活实现（如 ChatGPT 自动 OAuth 续期探活）在本次探活期间
// 自行完成了合法续期并使用新凭据完成最终探测时，返回本次探测实际使用的最新账号快照，
// 使 Commit 阶段按该最新快照的凭据指纹做乐观并发校验——既允许本轮自动续期结果正常落盘，
// 又能在探活期间发生外部人工改凭据时依然拒绝陈旧覆盖。
type RefreshedSnapshotProbe interface {
	ProbeWithLatestSnapshot(ctx context.Context, account map[string]any) (channels.QuotaProbeResult, *AccountSnapshot, error)
}

// probeOne 对单个账号执行探活并构造 ProbeApply。返回 false 表示应中止（ctx 取消）。
// unreachable 仍返回 attempt-only apply（写 last_remote_check_attempt_at），避免
// 同一过期账号每轮都被重探（对齐 Python UNREACHABLE 只记失败痕迹、不改状态）。
func (r *ProbeRefresher) probeOne(ctx context.Context, account AccountSnapshot, now time.Time) (ProbeApply, bool) {
	if err := ctx.Err(); err != nil {
		return ProbeApply{}, false
	}
	resolver := r.ProbeFor
	if resolver == nil {
		return attemptOnlyApply(account, "unreachable", "no probe configured"), true
	}
	probe, ok := resolver(account)
	if !ok || probe == nil {
		return attemptOnlyApply(account, "unreachable", "no probe for channel"), true
	}
	effectiveAccount := account
	var (
		result channels.QuotaProbeResult
		err    error
	)
	if rp, ok := probe.(RefreshedSnapshotProbe); ok {
		var latest *AccountSnapshot
		result, latest, err = rp.ProbeWithLatestSnapshot(ctx, account.ProbeView())
		if latest != nil && strings.TrimSpace(latest.Identity()) != "" {
			effectiveAccount = *latest
		}
	} else {
		result, err = probe.Probe(ctx, account.ProbeView())
	}
	if err != nil {
		if err := ctx.Err(); err != nil {
			return ProbeApply{}, false
		}
		effective := resolveProbeErrorResult(result, err)
		return probeApplyFromResult(effectiveAccount, effective, now, redactProbeError(err)), true
	}
	return probeApplyFromResult(effectiveAccount, result, now, ""), true
}

// resolveProbeErrorResult 在 probe 返回非 nil error 时保留已有明确分类（如 ProbeInvalid / ProbeExhausted），
// 并在未提供有效分类时结合 errors.As 提取的 HTTP 状态码把 401/403 鉴权失效准确归类为 ProbeInvalid。
func resolveProbeErrorResult(result channels.QuotaProbeResult, err error) channels.QuotaProbeResult {
	switch result.Outcome {
	case channels.ProbeInvalid, channels.ProbeExhausted:
		return result
	case channels.ProbeUnreachable:
		// 上游返回明确 401 时必须归类为鉴权失效，避免误报 unreachable；
		// 403 验证挑战已由渠道 probe 显式归类为 ProbeUnreachable，保持不覆写。
		if probeErrorStatusCode(err) == http.StatusUnauthorized {
			return channels.QuotaProbeResult{Outcome: channels.ProbeInvalid}
		}
		return result
	default:
		return resultForError(err)
	}
}

// resultForError 把 probe 返回的错误映射为四态 QuotaProbeResult：
// 401 以及非验证挑战类 403 准确归类为 ProbeInvalid，其余归类为 ProbeUnreachable。
func resultForError(err error) channels.QuotaProbeResult {
	if err == nil {
		return channels.QuotaProbeResult{Outcome: channels.ProbeUnreachable}
	}
	status := probeErrorStatusCode(err)
	switch status {
	case http.StatusUnauthorized:
		return channels.QuotaProbeResult{Outcome: channels.ProbeInvalid}
	case http.StatusForbidden:
		lower := strings.ToLower(err.Error())
		if !strings.Contains(lower, "challenge") &&
			!strings.Contains(lower, "cloudflare") &&
			!strings.Contains(lower, "turnstile") &&
			!strings.Contains(lower, "arkose") &&
			!strings.Contains(lower, "verification") {
			return channels.QuotaProbeResult{Outcome: channels.ProbeInvalid}
		}
	}
	return channels.QuotaProbeResult{Outcome: channels.ProbeUnreachable}
}

type probeStatusCoder interface {
	StatusCode() int
}

func probeErrorStatusCode(err error) int {
	var sc probeStatusCoder
	if errors.As(err, &sc) && sc != nil {
		return sc.StatusCode()
	}
	return 0
}

// attemptOnlyApply 构造只写 attempt 痕迹的 apply（不改状态/配额）。
func attemptOnlyApply(account AccountSnapshot, result, message string) ProbeApply {
	msg := message
	if strings.TrimSpace(msg) == "" {
		msg = result
	}
	errorValue := redactProbeError(errors.New(msg))
	return ProbeApply{
		Identity:           account.Identity(),
		ExpectedCredDigest: AccountProbeCredentialFingerprint(account),
		Transition: Transition{
			MarkAttempted: true,
			LastEvent:     probeEvent,
			LastResult:    result,
			LastError:     &errorValue,
		},
	}
}

// probeApplyFromResult 把 QuotaProbeResult 映射为 ProbeApply（含四态状态迁移与凭据指纹快照）。
func probeApplyFromResult(account AccountSnapshot, result channels.QuotaProbeResult, now time.Time, message string) ProbeApply {
	transition := probeTransition(result, message)
	return ProbeApply{
		Identity:           account.Identity(),
		ExpectedCredDigest: AccountProbeCredentialFingerprint(account),
		Transition:         transition,
		RestoreAt:          result.RestoreAt,
	}
}

// probeTransition 对齐 Python get_user_info / apply_probe_outcome 的状态语义：
//   - ok：status=正常 + 写余额/未知标记 + checked/attempted + result=ok + 清除 error。
//   - exhausted：status=限流 + quota=0 + unknown=false + checked/attempted + result=exhausted。
//   - invalid：status=异常 + quota=0 + checked/attempted + result=invalid + error。
//   - unreachable：只写 attempt + result=unreachable + error（不动 status/quota）。
func probeTransition(result channels.QuotaProbeResult, message string) Transition {
	switch result.Outcome {
	case channels.ProbeOK:
		// 若远端明确确认已知零额度（Quota == 0 && ImageQuotaUnknown == false），按耗尽处理，绝不当成正余额放行。
		if result.Quota != nil && *result.Quota <= 0 && result.ImageQuotaUnknown != nil && !*result.ImageQuotaUnknown {
			zero := 0
			unknown := false
			return Transition{
				Status:            StatusLimited,
				Quota:             &zero,
				ImageQuotaUnknown: &unknown,
				MarkChecked:       true,
				MarkAttempted:     true,
				LastEvent:         probeEvent,
				LastResult:        "exhausted",
				RestoreAt:         strings.TrimSpace(result.RestoreAt),
			}
		}
		clear := ""
		transition := Transition{
			Status:        StatusNormal,
			MarkChecked:   true,
			MarkAttempted: true,
			LastEvent:     probeEvent,
			LastResult:    "ok",
			LastError:     &clear,
		}
		if result.Quota != nil {
			transition.Quota = result.Quota
		}
		if result.ImageQuotaUnknown != nil {
			transition.ImageQuotaUnknown = result.ImageQuotaUnknown
		}
		return transition
	case channels.ProbeExhausted:
		zero := 0
		unknown := false
		quota := result.Quota
		if quota == nil {
			quota = &zero
		}
		imageUnknown := result.ImageQuotaUnknown
		if imageUnknown == nil {
			imageUnknown = &unknown
		}
		return Transition{
			Status:            StatusLimited,
			Quota:             quota,
			ImageQuotaUnknown: imageUnknown,
			MarkChecked:       true,
			MarkAttempted:     true,
			LastEvent:         probeEvent,
			LastResult:        "exhausted",
			RestoreAt:         strings.TrimSpace(result.RestoreAt),
		}
	case channels.ProbeInvalid:
		zero := 0
		errorValue := firstNonEmptyTrim(message, "invalid access token")
		return Transition{
			Status:        StatusAbnormal,
			Quota:         &zero,
			MarkChecked:   true,
			MarkAttempted: true,
			LastEvent:     probeEvent,
			LastResult:    "invalid",
			LastError:     &errorValue,
		}
	default:
		errorValue := firstNonEmptyTrim(message, "unreachable")
		return Transition{
			MarkAttempted: true,
			LastEvent:     probeEvent,
			LastResult:    "unreachable",
			LastError:     &errorValue,
		}
	}
}

// isStaleForProbe 选出可探活的过期账号：
//   - 排除禁用、待人工验证暂停或缺失凭据的账号；
//   - status==正常：未在新鲜窗口内确认且没有 recent attempt；
//   - status==限流（额度耗尽/限流）：重置时间（restore_at / quota_reset_at / rate_limited_until /
//     cooldown_until / reset_at / reset_after / ImageCooldownUntil）已到或已过时放行本轮到期复查
//     （即使上次探活距今短于新鲜窗口，只要上次尝试早于 resetAt 即放行；仅在 resetAt 之后已尝试过且仍在新鲜窗口内时拦截）；
//     若未记录重置时间，则避开 recent attempt 且超过 DefaultLimitedRecheckInterval 兜底复查。
func isStaleForProbe(account AccountSnapshot, now time.Time, freshness time.Duration) bool {
	if IsDisabledAccount(account) || account.VerificationRequired || !accountHasCredential(account) {
		return false
	}
	if IsNormalStatus(account.Status) {
		if remoteAttemptIsRecent(account, now, freshness) {
			return false
		}
		return !IsFresh(account.LastRemoteChecked, now, freshness)
	}
	if IsLimitedStatus(account.Status) {
		return isLimitedReadyForRecheck(account, now, freshness)
	}
	return false
}

// isLimitedReadyForRecheck 判断限流/耗尽账号是否已过重置时间可以纳入复查探活。
func isLimitedReadyForRecheck(account AccountSnapshot, now time.Time, freshness time.Duration) bool {
	if resetAt, ok := limitedAccountResetAt(account); ok {
		if now.Before(resetAt) {
			return false
		}
		// 若上次尝试发生在 resetAt 之前，本轮为到期后的首次复查，不得被旧窗口的 recent attempt 提前短路；
		// 仅当 resetAt 之后已经尝试或确认过且仍在新鲜窗口内时才拦截。
		if attemptedAt, hasAttempt := remoteAttemptAt(account); hasAttempt {
			if !attemptedAt.Before(resetAt) && IsFresh(attemptedAt, now, freshness) {
				return false
			}
		}
		if !account.LastRemoteChecked.IsZero() && !account.LastRemoteChecked.Before(resetAt) && IsFresh(account.LastRemoteChecked, now, freshness) {
			return false
		}
		return true
	}
	// 无明确重置时间字段时，需避开 recent attempt 且按兜底间隔避免刚限流就热重探，同时保证过期后可自动恢复。
	if remoteAttemptIsRecent(account, now, freshness) {
		return false
	}
	if account.LastRemoteChecked.IsZero() {
		return true
	}
	return now.Sub(account.LastRemoteChecked) >= DefaultLimitedRecheckInterval
}

// limitedAccountResetAt 从账号字段或运行时冷却时间中提取限流/额度重置时间。
func limitedAccountResetAt(account AccountSnapshot) (time.Time, bool) {
	if account.Fields != nil {
		for _, key := range []string{
			"restore_at",
			"quota_reset_at",
			"rate_limited_until",
			"cooldown_until",
			"reset_at",
			"reset_after",
		} {
			if ts, ok := ParseTime(account.Fields[key]); ok {
				return ts, true
			}
		}
	}
	if !account.ImageCooldownUntil.IsZero() {
		return account.ImageCooldownUntil.UTC(), true
	}
	return time.Time{}, false
}

// remoteAttemptAt 提取账号最近一次远端探活尝试时间戳。
func remoteAttemptAt(account AccountSnapshot) (time.Time, bool) {
	if account.Fields == nil {
		return time.Time{}, false
	}
	return ParseTime(account.Fields["last_remote_check_attempt_at"])
}

// remoteAttemptIsRecent 对齐 Python _remote_check_attempt_is_recent。
func remoteAttemptIsRecent(account AccountSnapshot, now time.Time, freshness time.Duration) bool {
	attemptedAt, ok := remoteAttemptAt(account)
	if !ok {
		return false
	}
	return IsFresh(attemptedAt, now, freshness)
}

// redactProbeError 对探活错误消息脱敏并截断（最多 300 字节）。
func redactProbeError(err error) string {
	if err == nil {
		return ""
	}
	return observability.RedactAuth(err.Error(), 300)
}

func firstNonEmptyTrim(values ...string) string {
	for _, value := range values {
		if text := strings.TrimSpace(value); text != "" {
			return text
		}
	}
	return ""
}
