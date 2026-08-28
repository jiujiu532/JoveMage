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
	"sort"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/observability"
)

const (
	// DefaultProbeBatchSize 对齐 Python _POOL_HEALTH_REFRESH_BATCH_SIZE。
	DefaultProbeBatchSize = 10
	probeEvent            = "probe"
)

// ProbeApply 是一次探活后对单个账号的应用载荷。Identity 是 opaque account identity
// （token:/cookie: SHA-256 前缀）；Transition 承载状态/配额/检查痕迹；
// RestoreAt 是 image_gen reset_after（仅 durable 落盘，供展示）。
type ProbeApply struct {
	Identity string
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
	Updates   []ProbeApply
	Counts    ProbeCounts
	Refreshed int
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

	snapshots := r.Pool.Snapshot(Filter{})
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

	plan := ProbePlan{Updates: make([]ProbeApply, 0, len(stale))}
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
	current := r.Pool.Snapshot(Filter{})
	currentByIdentity := make(map[string]AccountSnapshot, len(current))
	for _, account := range current {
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
		updates = append(updates, update)
	}
	result := ProbeRefreshResult{Probed: plan.Counts, Refreshed: plan.Refreshed}
	// 被并发更新的计划项不再实际提交，响应中的计数应反映本次提交结果。
	if len(updates) != len(plan.Updates) {
		result.Probed = ProbeCounts{}
		result.Refreshed = 0
		for _, update := range updates {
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
	}
	var commit ProbeCommitResult
	var err error
	if r.Durable != nil {
		commit, err = r.Durable.ApplyProbeResults(ctx, updates, WriteMeta{}, Actor{}, now)
		if err != nil {
			return zero, err
		}
		result.Generation = commit.Generation
		result.CurrentGeneration = commit.CurrentGeneration
		result.PreviousGeneration = commit.PreviousGeneration
		result.Degraded = commit.Degraded
		result.Errors = commit.Errors
	} else {
		for _, apply := range plan.Updates {
			_ = r.Pool.ApplyProbeResult(apply.Identity, apply.Transition)
		}
		result.Generation = r.Pool.AppliedGeneration()
		result.CurrentGeneration = result.Generation
		result.PreviousGeneration = result.Generation
	}
	result.Metrics = r.Pool.Metrics(Filter{})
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
	result, err := probe.Probe(ctx, account.ProbeView())
	if err != nil {
		if err := ctx.Err(); err != nil {
			return ProbeApply{}, false
		}
		return probeApplyFromResult(account, resultForError(err), now, redactProbeError(err)), true
	}
	return probeApplyFromResult(account, result, now, ""), true
}

// resultForError 把 probe 返回的错误映射为带 four-state 的 QuotaProbeResult（unreachable）。
func resultForError(err error) channels.QuotaProbeResult {
	return channels.QuotaProbeResult{Outcome: channels.ProbeUnreachable}
}

// attemptOnlyApply 构造只写 attempt 痕迹的 apply（不改状态/配额）。
func attemptOnlyApply(account AccountSnapshot, result, message string) ProbeApply {
	msg := message
	if strings.TrimSpace(msg) == "" {
		msg = result
	}
	errorValue := redactProbeError(errors.New(msg))
	return ProbeApply{
		Identity: account.Identity(),
		Transition: Transition{
			MarkAttempted: true,
			LastEvent:     probeEvent,
			LastResult:    result,
			LastError:     &errorValue,
		},
	}
}

// probeApplyFromResult 把 QuotaProbeResult 映射为 ProbeApply（含四态状态迁移）。
func probeApplyFromResult(account AccountSnapshot, result channels.QuotaProbeResult, now time.Time, message string) ProbeApply {
	transition := probeTransition(result, message)
	return ProbeApply{
		Identity:   account.Identity(),
		Transition: transition,
		RestoreAt:  result.RestoreAt,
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

// isStaleForProbe 对齐 Python _pool_health_stale_tokens：
// status==正常 && 有 access_token && 未新鲜确认 && 无 recent attempt。
func isStaleForProbe(account AccountSnapshot, now time.Time, freshness time.Duration) bool {
	if !IsNormalStatus(account.Status) || strings.TrimSpace(account.AccessToken) == "" {
		return false
	}
	if IsFresh(account.LastRemoteChecked, now, freshness) {
		return false
	}
	if remoteAttemptIsRecent(account, now, freshness) {
		return false
	}
	return true
}

// remoteAttemptIsRecent 对齐 Python _remote_check_attempt_is_recent。
func remoteAttemptIsRecent(account AccountSnapshot, now time.Time, freshness time.Duration) bool {
	if account.Fields == nil {
		return false
	}
	attemptedAt, ok := ParseTime(account.Fields["last_remote_check_attempt_at"])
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
