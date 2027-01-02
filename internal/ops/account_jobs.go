package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/storage"
)

// AccountScope 描述账号工作台的三种严格互斥目标范围：filter / ids / single。
type AccountScope struct {
	Kind      string         `json:"kind"`
	AccountID string         `json:"account_id,omitempty"`
	IDs       []string       `json:"ids,omitempty"`
	Filter    map[string]any `json:"filter,omitempty"`
}

// AccountJobParams 描述账号批次动作的可选参数与删除确认字段。
type AccountJobParams struct {
	GroupID       string `json:"group_id,omitempty"`
	ClearGroup    bool   `json:"clear_group,omitempty"`
	ConfirmDelete bool   `json:"confirm_delete,omitempty"`
	ConfirmPhrase string `json:"confirm_phrase,omitempty"`
}

// ScopedAccountCandidate 是范围解析器返回的单个脱敏账号候选快照（不含任何明文凭据）。
type ScopedAccountCandidate struct {
	AccountID   string
	Label       string
	ChannelID   string
	SourceType  string
	GroupID     string
	Enabled     bool
	Status      string
	CanProbe    bool
	CanRefresh  bool
	SkipReasons map[string]string
}

// ResolvedScope 是作用域解析结果，绑定账号域当前代次与严格去重后的候选集合。
type ResolvedScope struct {
	AccountsGeneration  uint64
	Candidates          []ScopedAccountCandidate
	IsUnfilteredAllPool bool
	IsChannelOnlyFilter bool
	ScopeSummary        string
	NormalizedScope     map[string]any
}

// AccountActionOutcome 描述单账号执行回调的结构化结果。
type AccountActionOutcome struct {
	Status     string         // ItemStatusSucceeded | ItemStatusSkipped | ItemStatusFailed | ItemStatusUnknown
	ReasonCode string
	Message    string
	Result     map[string]any
}

// AccountJobSampleTarget 是预览响应中的前 20 条脱敏目标样本。
type AccountJobSampleTarget struct {
	AccountID  string `json:"account_id"`
	Label      string `json:"label"`
	ChannelID  string `json:"channel_id,omitempty"`
	GroupID    string `json:"group_id,omitempty"`
	Eligible   bool   `json:"eligible"`
	SkipReason string `json:"skip_reason,omitempty"`
}

// AccountJobPreviewRequest 是预览账号批次的入参。
type AccountJobPreviewRequest struct {
	Action string           `json:"action"`
	Scope  AccountScope     `json:"scope"`
	Params AccountJobParams `json:"params,omitempty"`
}

// AccountJobPreviewResult 是只读预览返回结果（绑定 generation 与确定性 preview_digest）。
type AccountJobPreviewResult struct {
	Action                string                   `json:"action"`
	ScopeKind             string                   `json:"scope_kind"`
	ScopeSummary          string                   `json:"scope_summary"`
	IsUnfilteredAllPool   bool                     `json:"is_unfiltered_all_pool"`
	MatchedCount          int                      `json:"matched_count"`
	EligibleCount         int                      `json:"eligible_count"`
	SkippedCount          int                      `json:"skipped_count"`
	SkipReasons           map[string]int           `json:"skip_reasons"`
	AccountsGeneration    uint64                   `json:"accounts_generation"`
	PreviewDigest         string                   `json:"preview_digest"`
	RequiresConfirmDelete bool                     `json:"requires_confirm_delete"`
	RequiresConfirmPhrase bool                     `json:"requires_confirm_phrase"`
	SampleTargets         []AccountJobSampleTarget `json:"sample_targets"`
}

// AccountJobSubmitRequest 是提交账号异步批次的入参。
type AccountJobSubmitRequest struct {
	Action             string           `json:"action"`
	Scope              AccountScope     `json:"scope"`
	Params             AccountJobParams `json:"params,omitempty"`
	ExpectedGeneration *uint64          `json:"expected_generation,omitempty"`
	PreviewDigest      string           `json:"preview_digest"`
	IdempotencyKey     string           `json:"idempotency_key,omitempty"`
}

// AccountJobEngineConfig 通过窄回调注入依赖，避免与 httpapi/app 形成循环依赖。
type AccountJobEngineConfig struct {
	Store             *Store
	ResolveScope      func(ctx context.Context, scope AccountScope) (ResolvedScope, error)
	ValidateGroup     func(ctx context.Context, groupID string) error
	ProbeAccount      func(ctx context.Context, accountID string) (accounts.SingleProbeOutcome, error)
	RefreshAccount    func(ctx context.Context, accountID string) (AccountActionOutcome, error)
	SetAccountEnabled func(ctx context.Context, accountID string, enabled bool) (AccountActionOutcome, error)
	BindAccountGroup  func(ctx context.Context, accountID string, groupID string) (AccountActionOutcome, error)
	DeleteAccount     func(ctx context.Context, accountID string) (AccountActionOutcome, error)
	MaxWorkers        int
	MaxQueueOps       int
}

type activeJob struct {
	opID     string
	action   string
	params   AccountJobParams
	ctx      context.Context
	cancel   context.CancelFunc
	inFlight int
	inQueue  bool
}

type accountLockEntry struct {
	mu   sync.Mutex
	refs int
}

// AccountJobEngine 是 C02 账号工作台并行作业引擎：
//   - 严格互斥 scope 校验 + 预览摘要/代次核验 + 原子冻结目标；
//   - 有界 worker 池 + 公平轮询多批次调度器（小批 P 绝不被 10k 大批 A 饿死）；
//   - 账号级引用计数互斥锁（同 accountID 跨批次串行、不同 accountID 完全并行、网络 I/O 零全局锁）；
//   - 启动自动标记未终态为 interrupted/unknown，支持维护态排空与恢复。
type AccountJobEngine struct {
	store             *Store
	resolveScope      func(ctx context.Context, scope AccountScope) (ResolvedScope, error)
	validateGroup     func(ctx context.Context, groupID string) error
	probeAccount      func(ctx context.Context, accountID string) (accounts.SingleProbeOutcome, error)
	refreshAccount    func(ctx context.Context, accountID string) (AccountActionOutcome, error)
	setAccountEnabled func(ctx context.Context, accountID string, enabled bool) (AccountActionOutcome, error)
	bindAccountGroup  func(ctx context.Context, accountID string, groupID string) (AccountActionOutcome, error)
	deleteAccount     func(ctx context.Context, accountID string) (AccountActionOutcome, error)
	maxWorkers        int
	maxQueueOps       int

	schedMu         sync.Mutex
	activeQueue     []string
	activeMeta      map[string]*activeJob
	reservedSlots   int
	totalInFlight   int
	inFlightSubmits int
	started         bool
	paused          atomic.Bool
	closing         atomic.Bool
	closed          bool
	notifyCh      chan struct{}
	drainNotifyCh chan struct{}
	stopCh        chan struct{}
	runCtx        context.Context
	runCancel     context.CancelFunc
	wg            sync.WaitGroup
	closeOnce     sync.Once

	acctLockMu sync.Mutex
	acctLocks  map[string]*accountLockEntry
}

// NewAccountJobEngine 构造有界公平并行账号作业引擎。
func NewAccountJobEngine(cfg AccountJobEngineConfig) *AccountJobEngine {
	maxWorkers := cfg.MaxWorkers
	if maxWorkers <= 0 {
		maxWorkers = DefaultMaxWorkers
	}
	maxQueueOps := cfg.MaxQueueOps
	if maxQueueOps <= 0 {
		maxQueueOps = DefaultMaxQueueOps
	}
	runCtx, runCancel := context.WithCancel(context.Background())
	return &AccountJobEngine{
		store:             cfg.Store,
		resolveScope:      cfg.ResolveScope,
		validateGroup:     cfg.ValidateGroup,
		probeAccount:      cfg.ProbeAccount,
		refreshAccount:    cfg.RefreshAccount,
		setAccountEnabled: cfg.SetAccountEnabled,
		bindAccountGroup:  cfg.BindAccountGroup,
		deleteAccount:     cfg.DeleteAccount,
		maxWorkers:        maxWorkers,
		maxQueueOps:       maxQueueOps,
		activeMeta:        make(map[string]*activeJob),
		notifyCh:          make(chan struct{}, maxWorkers),
		drainNotifyCh:     make(chan struct{}, 1),
		stopCh:            make(chan struct{}),
		runCtx:            runCtx,
		runCancel:         runCancel,
		acctLocks:         make(map[string]*accountLockEntry),
	}
}

// Store 返回底层统一管理操作仓库。
func (e *AccountJobEngine) Store() *Store {
	if e == nil {
		return nil
	}
	return e.store
}

// ActiveCount 返回当前调度器内活跃批次数量。
func (e *AccountJobEngine) ActiveCount() int {
	if e == nil {
		return 0
	}
	e.schedMu.Lock()
	defer e.schedMu.Unlock()
	return len(e.activeMeta)
}

// Start 在启动时先将历史进程遗留的未终态批次标记为 interrupted/unknown（绝不自动重放），
// 再启动固定数量的有界 worker 池。幂等安全。
func (e *AccountJobEngine) Start(ctx context.Context) error {
	if e == nil || e.store == nil {
		return ErrStoreUnavailable
	}
	if ctx == nil {
		ctx = context.Background()
	}

	e.schedMu.Lock()
	if e.closed {
		e.schedMu.Unlock()
		return ErrEnginePaused
	}
	if e.started {
		e.schedMu.Unlock()
		return nil
	}
	e.schedMu.Unlock()

	if _, err := e.store.MarkInterruptedOperations(ctx, "process_interrupted"); err != nil {
		return err
	}

	e.schedMu.Lock()
	if e.closed || e.started {
		e.schedMu.Unlock()
		return nil
	}
	e.started = true
	for i := 0; i < e.maxWorkers; i++ {
		e.wg.Add(1)
		go e.workerLoop()
	}
	hasWork := len(e.activeQueue) > 0
	e.schedMu.Unlock()

	if hasWork {
		e.wakeAllWorkers()
	}
	return nil
}

// PauseAndDrain 暂停受理新提交，停止认领新目标，等待所有在途提交与在途单项落定后将剩余活跃批次标为 interrupted。
func (e *AccountJobEngine) PauseAndDrain(ctx context.Context) error {
	if e == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	e.schedMu.Lock()
	e.paused.Store(true)
	pending := e.totalInFlight + e.inFlightSubmits
	e.schedMu.Unlock()

	for pending > 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-e.drainNotifyCh:
			e.schedMu.Lock()
			pending = e.totalInFlight + e.inFlightSubmits
			e.schedMu.Unlock()
		case <-e.stopCh:
			return ErrEnginePaused
		}
	}

	e.schedMu.Lock()
	shouldMark := e.paused.Load() && e.totalInFlight == 0 && e.inFlightSubmits == 0
	if shouldMark {
		for id, job := range e.activeMeta {
			if job != nil && job.cancel != nil {
				job.cancel()
			}
			delete(e.activeMeta, id)
		}
		e.activeQueue = nil
	}
	e.schedMu.Unlock()

	if shouldMark && e.store != nil {
		if _, err := e.store.MarkInterruptedOperations(ctx, "paused_for_maintenance"); err != nil {
			return err
		}
	}
	return nil
}

// Resume 在维护或恢复结束后重新开放作业受理与调度。
func (e *AccountJobEngine) Resume() {
	if e == nil {
		return
	}
	e.schedMu.Lock()
	e.paused.Store(false)
	hasWork := len(e.activeQueue) > 0
	e.schedMu.Unlock()
	if hasWork {
		e.wakeAllWorkers()
	}
}

// Close 优雅停止 worker 池并回收所有运行期协程。幂等安全。
func (e *AccountJobEngine) Close() error {
	if e == nil {
		return nil
	}
	e.closeOnce.Do(func() {
		e.closing.Store(true)
		e.schedMu.Lock()
		e.closed = true
		e.paused.Store(true)
		for _, job := range e.activeMeta {
			if job != nil && job.cancel != nil {
				job.cancel()
			}
		}
		e.activeQueue = nil
		e.schedMu.Unlock()

		e.runCancel()
		close(e.stopCh)
		e.wg.Wait()
	})
	return nil
}

// Preview 只读解析范围、评估每个账号的动作资格，返回精确计数、generation 与确定性 preview_digest。
// 绝不写入数据库或触发任何账号副作用。
func (e *AccountJobEngine) Preview(ctx context.Context, actor string, req AccountJobPreviewRequest) (AccountJobPreviewResult, error) {
	if e == nil || e.resolveScope == nil {
		return AccountJobPreviewResult{}, ErrStoreUnavailable
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return AccountJobPreviewResult{}, err
	}

	actorID := normalizeActorID(actor)
	action, normScope, normParams, err := e.validateActionScopeParams(ctx, req.Action, req.Scope, req.Params)
	if err != nil {
		return AccountJobPreviewResult{}, err
	}

	resolved, err := e.resolveScope(ctx, normScope)
	if err != nil {
		return AccountJobPreviewResult{}, err
	}

	eval, err := evaluateResolvedScope(actorID, action, normScope, normParams, resolved)
	if err != nil {
		return AccountJobPreviewResult{}, err
	}

	samples := make([]AccountJobSampleTarget, 0, min(len(eval.candidates), MaxPreviewSampleTargets))
	for i := 0; i < len(eval.candidates) && i < MaxPreviewSampleTargets; i++ {
		c := eval.candidates[i]
		samples = append(samples, AccountJobSampleTarget{
			AccountID:  c.candidate.AccountID,
			Label:      SanitizeText(c.candidate.Label, 255),
			ChannelID:  c.candidate.ChannelID,
			GroupID:    c.candidate.GroupID,
			Eligible:   c.eligible,
			SkipReason: c.skipReason,
		})
	}

	requiresConfirmDelete := action == AccountActionDelete
	requiresConfirmPhrase := requiresDeletePhraseConfirmation(action, normScope, resolved)

	return AccountJobPreviewResult{
		Action:                action,
		ScopeKind:             normScope.Kind,
		ScopeSummary:          SanitizeText(resolved.ScopeSummary, 255),
		IsUnfilteredAllPool:   resolved.IsUnfilteredAllPool,
		MatchedCount:          len(eval.candidates),
		EligibleCount:         eval.eligibleCount,
		SkippedCount:          eval.skippedCount,
		SkipReasons:           eval.skipReasons,
		AccountsGeneration:    resolved.AccountsGeneration,
		PreviewDigest:         eval.previewDigest,
		RequiresConfirmDelete: requiresConfirmDelete,
		RequiresConfirmPhrase: requiresConfirmPhrase,
		SampleTargets:         samples,
	}, nil
}

// Submit 按 D2 协议提交账号异步批次：
//  1. 优先核对幂等键（已完成后重放仍返回原作业，绝不误报 scope_changed；异载荷复用同键返回 409 冲突）；
//  2. 重新解析作用域并核验 expected_generation 与 preview_digest；
//  3. 删除动作强制校验 confirm_delete 及全池/单渠道筛选下的 confirm_phrase=="DELETE"；
//  4. 原子冻结去重目标写入数据库后，方派发进入有界公平轮询调度器。
func (e *AccountJobEngine) Submit(ctx context.Context, actor, sourceIP string, req AccountJobSubmitRequest) (OperationHeader, bool, error) {
	if e == nil || e.store == nil || e.resolveScope == nil {
		return OperationHeader{}, false, ErrStoreUnavailable
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return OperationHeader{}, false, err
	}

	actorID := normalizeActorID(actor)
	action, normScope, normParams, err := normalizeAndValidateShape(req.Action, req.Scope, req.Params)
	if err != nil {
		return OperationHeader{}, false, err
	}

	reqFP := computeSubmitFingerprint(actorID, action, normScope, normParams, req.ExpectedGeneration, req.PreviewDigest)

	// 1. 优先检查幂等重放/冲突：即便批次已完成且账号 generation 已递增，重放同一意图仍返回原作业。
	if strings.TrimSpace(req.IdempotencyKey) != "" {
		existing, found, lookupErr := e.store.LookupIdempotency(ctx, actorID, "accounts", action, req.IdempotencyKey, reqFP)
		if lookupErr != nil {
			return OperationHeader{}, false, lookupErr
		}
		if found {
			return existing, true, nil
		}
	}

	// 2. 登记在途提交并原子检查引擎暂停/关闭状态，确保 PauseAndDrain 绝不会与并发 Submit 产生竞态漏网。
	e.schedMu.Lock()
	if e.closed || e.paused.Load() {
		e.schedMu.Unlock()
		return OperationHeader{}, false, ErrEnginePaused
	}
	e.inFlightSubmits++
	e.schedMu.Unlock()
	defer func() {
		e.schedMu.Lock()
		if e.inFlightSubmits > 0 {
			e.inFlightSubmits--
		}
		drained := e.totalInFlight == 0 && e.inFlightSubmits == 0
		e.schedMu.Unlock()
		if drained {
			e.notifyDrain()
		}
	}()

	if action == AccountActionGroup {
		if err := e.validateTargetGroup(ctx, normParams); err != nil {
			return OperationHeader{}, false, err
		}
	}

	// 3. 重新解析范围并严格校验 generation + preview_digest。
	resolved, err := e.resolveScope(ctx, normScope)
	if err != nil {
		return OperationHeader{}, false, err
	}
	eval, err := evaluateResolvedScope(actorID, action, normScope, normParams, resolved)
	if err != nil {
		return OperationHeader{}, false, err
	}
	if len(eval.candidates) == 0 {
		return OperationHeader{}, false, ErrEmptyScope
	}
	if req.ExpectedGeneration != nil && *req.ExpectedGeneration != resolved.AccountsGeneration {
		return OperationHeader{}, false, ErrScopeChanged
	}
	if strings.TrimSpace(req.PreviewDigest) == "" || strings.TrimSpace(req.PreviewDigest) != eval.previewDigest {
		return OperationHeader{}, false, ErrScopeChanged
	}

	// 4. 删除确认门禁（零写入早拒）。
	if action == AccountActionDelete {
		if !normParams.ConfirmDelete {
			return OperationHeader{}, false, fmt.Errorf("%w: delete requires confirm_delete=true", ErrConfirmationRequired)
		}
		if requiresDeletePhraseConfirmation(action, normScope, resolved) && strings.TrimSpace(normParams.ConfirmPhrase) != "DELETE" {
			return OperationHeader{}, false, fmt.Errorf("%w: delete scope requires confirm_phrase=\"DELETE\"", ErrConfirmationRequired)
		}
	}

	// 5. 若存在待执行目标，提前预留有界队列槽位，防止并发突发突破 MaxQueueOps。
	needQueueSlot := eval.eligibleCount > 0
	if needQueueSlot {
		if err := e.reserveQueueSlot(); err != nil {
			return OperationHeader{}, false, err
		}
	}
	slotConsumed := false
	defer func() {
		if needQueueSlot && !slotConsumed {
			e.releaseQueueSlot()
		}
	}()

	// 6. 构造冻结明细并原子写入数据库（先冻结持久化，后派发调度）。
	batchItems := make([]BatchItemInput, 0, len(eval.candidates))
	for _, c := range eval.candidates {
		if c.eligible {
			batchItems = append(batchItems, BatchItemInput{
				TargetType:    "account",
				TargetID:      c.candidate.AccountID,
				TargetLabel:   c.candidate.Label,
				InitialStatus: ItemStatusQueued,
			})
		} else {
			batchItems = append(batchItems, BatchItemInput{
				TargetType:    "account",
				TargetID:      c.candidate.AccountID,
				TargetLabel:   c.candidate.Label,
				InitialStatus: ItemStatusSkipped,
				ReasonCode:    c.skipReason,
			})
		}
	}

	var targetID, targetLabel string
	if normScope.Kind == ScopeKindSingle && len(eval.candidates) == 1 {
		targetID = eval.candidates[0].candidate.AccountID
		targetLabel = eval.candidates[0].candidate.Label
	} else {
		targetLabel = resolved.ScopeSummary
	}

	scopePayload := map[string]any{
		"kind":                normScope.Kind,
		"summary":             SanitizeText(resolved.ScopeSummary, 255),
		"accounts_generation": resolved.AccountsGeneration,
		"matched_count":       len(eval.candidates),
		"eligible_count":      eval.eligibleCount,
		"skipped_count":       eval.skippedCount,
	}
	if normScope.Kind == ScopeKindFilter {
		scopePayload["filter"] = SanitizeMap(normScope.Filter)
		scopePayload["is_unfiltered_all_pool"] = resolved.IsUnfilteredAllPool
	} else if normScope.Kind == ScopeKindIDs {
		scopePayload["ids_count"] = len(normScope.IDs)
	} else if normScope.Kind == ScopeKindSingle {
		scopePayload["account_id"] = normScope.AccountID
	}
	if action == AccountActionGroup {
		scopePayload["group_id"] = normParams.GroupID
	}
	if len(resolved.NormalizedScope) > 0 {
		scopePayload["normalized"] = SanitizeMap(resolved.NormalizedScope)
	}

	summaryText := fmt.Sprintf("accounts.%s (%s): %d targets (%d eligible, %d skipped)",
		action, normScope.Kind, len(eval.candidates), eval.eligibleCount, eval.skippedCount)

	header, replayed, err := e.store.CreateBatchOperation(ctx, BatchCreateInput{
		Module:             "accounts",
		Action:             action,
		ActorType:          "admin",
		ActorID:            actorID,
		SourceIP:           sourceIP,
		TargetType:         "account",
		TargetID:           targetID,
		TargetLabel:        targetLabel,
		ScopeKind:          normScope.Kind,
		ScopeDigest:        eval.previewDigest,
		Scope:              scopePayload,
		IdempotencyKey:     req.IdempotencyKey,
		RequestFingerprint: reqFP,
		CanCancel:          eval.eligibleCount > 0,
		Summary:            summaryText,
		Items:              batchItems,
		InitialEventMsg:    summaryText,
		InitialEventMeta: map[string]any{
			"scope_kind":          normScope.Kind,
			"accounts_generation": resolved.AccountsGeneration,
			"eligible_count":      eval.eligibleCount,
			"skipped_count":       eval.skippedCount,
		},
	})
	if err != nil {
		return OperationHeader{}, false, err
	}
	if replayed {
		return header, true, nil
	}

	// 7. 若存在待执行项（非全跳过终态），正式交接预留槽位并入公平轮询队列。
	if !IsTerminalOpStatus(header.Status) && needQueueSlot {
		enqueued := e.enqueueReservedJob(header.OperationID, action, normParams)
		slotConsumed = true
		if enqueued {
			e.wakeAllWorkers()
		}
	}

	return header, false, nil
}

// Cancel 幂等取消指定批次：调用 Store.RequestCancel 并仅中止该批次独立上下文，绝不影响其他并发批次。
func (e *AccountJobEngine) Cancel(ctx context.Context, opID string) (OperationHeader, error) {
	if e == nil || e.store == nil {
		return OperationHeader{}, ErrStoreUnavailable
	}
	header, err := e.store.RequestCancel(ctx, opID)
	if err != nil {
		return OperationHeader{}, err
	}

	e.schedMu.Lock()
	if job, ok := e.activeMeta[header.OperationID]; ok && job != nil {
		e.removeFromQueueLocked(header.OperationID)
		job.inQueue = false
		if job.cancel != nil {
			job.cancel()
		}
		if job.inFlight == 0 {
			delete(e.activeMeta, header.OperationID)
		}
	}
	e.schedMu.Unlock()

	return header, nil
}

func (e *AccountJobEngine) reserveQueueSlot() error {
	e.schedMu.Lock()
	defer e.schedMu.Unlock()
	if e.closed || e.paused.Load() {
		return ErrEnginePaused
	}
	if len(e.activeMeta)+e.reservedSlots >= e.maxQueueOps {
		return ErrQueueSaturated
	}
	e.reservedSlots++
	return nil
}

func (e *AccountJobEngine) releaseQueueSlot() {
	e.schedMu.Lock()
	if e.reservedSlots > 0 {
		e.reservedSlots--
	}
	e.schedMu.Unlock()
}

func (e *AccountJobEngine) enqueueReservedJob(opID, action string, params AccountJobParams) bool {
	e.schedMu.Lock()
	defer e.schedMu.Unlock()
	if e.reservedSlots > 0 {
		e.reservedSlots--
	}
	if e.closed || e.paused.Load() {
		return false
	}
	if _, exists := e.activeMeta[opID]; exists {
		return false
	}
	jobCtx, jobCancel := context.WithCancel(e.runCtx)
	e.activeMeta[opID] = &activeJob{
		opID:    opID,
		action:  action,
		params:  params,
		ctx:     jobCtx,
		cancel:  jobCancel,
		inQueue: true,
	}
	e.activeQueue = append(e.activeQueue, opID)
	return true
}

func (e *AccountJobEngine) removeFromQueueLocked(opID string) {
	if len(e.activeQueue) == 0 {
		return
	}
	out := e.activeQueue[:0]
	for _, id := range e.activeQueue {
		if id != opID {
			out = append(out, id)
		}
	}
	clear(e.activeQueue[len(out):])
	e.activeQueue = out
}

func (e *AccountJobEngine) wakeOneWorker() {
	select {
	case e.notifyCh <- struct{}{}:
	default:
	}
}

func (e *AccountJobEngine) wakeAllWorkers() {
	for i := 0; i < e.maxWorkers; i++ {
		select {
		case e.notifyCh <- struct{}{}:
		default:
			return
		}
	}
}

func (e *AccountJobEngine) notifyDrain() {
	select {
	case e.drainNotifyCh <- struct{}{}:
	default:
	}
}

func (e *AccountJobEngine) workerLoop() {
	defer e.wg.Done()
	for {
		job, ok := e.pickNextJobRoundRobin()
		if !ok {
			select {
			case <-e.stopCh:
				return
			case <-e.notifyCh:
				continue
			}
		}

		e.processOneItemFromJob(job)
	}
}

// pickNextJobRoundRobin 以严格轮询顺序从 activeQueue 头部取出一个活跃批次，
// 并将该批次移到队尾，确保并发小批次与万级大批次公平共享 worker 池。
func (e *AccountJobEngine) pickNextJobRoundRobin() (*activeJob, bool) {
	e.schedMu.Lock()
	defer e.schedMu.Unlock()

	if e.closed || e.paused.Load() || len(e.activeQueue) == 0 {
		return nil, false
	}

	for len(e.activeQueue) > 0 {
		opID := e.activeQueue[0]
		e.activeQueue = e.activeQueue[1:]
		job, exists := e.activeMeta[opID]
		if !exists || job == nil || job.ctx.Err() != nil {
			if exists && job != nil && job.inFlight == 0 {
				if job.cancel != nil {
					job.cancel()
				}
				delete(e.activeMeta, opID)
			}
			continue
		}
		// 轮询放回队尾，下一次挑选优先服务其他并发批次。
		e.activeQueue = append(e.activeQueue, opID)
		job.inQueue = true
		job.inFlight++
		e.totalInFlight++
		return job, true
	}
	return nil, false
}

func (e *AccountJobEngine) finishJobTurn(job *activeJob, removeFromQueue bool) {
	e.schedMu.Lock()
	if job.inFlight > 0 {
		job.inFlight--
	}
	if e.totalInFlight > 0 {
		e.totalInFlight--
	}
	if removeFromQueue {
		e.removeFromQueueLocked(job.opID)
		job.inQueue = false
	}
	if !job.inQueue && job.inFlight == 0 {
		if job.cancel != nil {
			job.cancel()
		}
		delete(e.activeMeta, job.opID)
	}
	inFlightNow := e.totalInFlight + e.inFlightSubmits
	moreWork := !e.closed && !e.paused.Load() && len(e.activeQueue) > 0
	e.schedMu.Unlock()

	if inFlightNow == 0 {
		e.notifyDrain()
	}
	if moreWork {
		e.wakeOneWorker()
	}
}

func (e *AccountJobEngine) persistCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 15*time.Second)
}

func (e *AccountJobEngine) completeItemWithRetry(
	opID, targetIDHash, finalStatus, reasonCode, errMsg string,
	result map[string]any,
) (OperationHeader, error) {
	backoffs := []time.Duration{25 * time.Millisecond, 75 * time.Millisecond}
	var (
		header OperationHeader
		err    error
	)
	for attempt := 0; attempt <= len(backoffs); attempt++ {
		pctx, pcancel := e.persistCtx()
		header, err = e.store.CompleteItem(pctx, opID, targetIDHash, finalStatus, reasonCode, errMsg, result)
		pcancel()
		if err == nil || errors.Is(err, ErrOperationNotFound) || errors.Is(err, ErrInvalidInput) || errors.Is(err, storage.ErrDatabaseUnavailable) {
			return header, err
		}
		if attempt < len(backoffs) {
			time.Sleep(backoffs[attempt])
		}
	}
	log.Printf("ops: CompleteItem failed after retries op_id=%s status=%s err=%s", opID, finalStatus, SanitizeText(err.Error(), 256))
	return header, err
}

func (e *AccountJobEngine) isShuttingDown() bool {
	return e.closing.Load() || (e.runCtx != nil && e.runCtx.Err() != nil)
}

func (e *AccountJobEngine) processOneItemFromJob(job *activeJob) {
	removeFromQueue := false
	defer func() {
		e.finishJobTurn(job, removeFromQueue)
	}()

	claimCtx, claimCancel := e.persistCtx()
	item, claimed, err := e.store.ClaimNextQueuedItem(claimCtx, job.opID)
	claimCancel()
	if err != nil {
		// 数据库临时故障或批次消失：若操作不存在则移出队列，否则短暂退避避免空转。
		if errors.Is(err, ErrOperationNotFound) {
			removeFromQueue = true
		} else {
			select {
			case <-time.After(10 * time.Millisecond):
			case <-e.stopCh:
			}
		}
		return
	}
	if !claimed {
		// 本批次已无 queued 目标（全部认领完毕或已取消）。
		removeFromQueue = true
		return
	}

	// 认领到一项后，若队列中还有工作，立即唤醒可能休眠的其他 worker 保持并行吞吐。
	e.wakeOneWorker()

	// 同账号级互斥锁：不同批次命中同一 accountID 时串行执行，不同 accountID 零阻塞并发。
	unlockAccount := e.lockAccount(item.TargetID)
	defer unlockAccount()

	// 获取账号锁后再次检查是否已被关闭或取消：
	// - 进程退出关闭：明确落 unknown + process_interrupted，绝不伪装成 cancelled_by_admin 或 succeeded；
	// - 管理员主动取消且尚未触发副作用：落 cancelled + cancelled_by_admin。
	if job.ctx.Err() != nil {
		cancelStatus := ItemStatusCancelled
		cancelReason := "cancelled_by_admin"
		cancelMsg := ""
		if e.isShuttingDown() {
			cancelStatus = ItemStatusUnknown
			cancelReason = "process_interrupted"
			cancelMsg = "operation interrupted by process shutdown"
		}
		header, completeErr := e.completeItemWithRetry(job.opID, item.TargetIDHash, cancelStatus, cancelReason, cancelMsg, nil)
		if completeErr == nil && (IsTerminalOpStatus(header.Status) || header.Counts.Queued == 0) {
			removeFromQueue = true
		}
		return
	}

	finalStatus, reasonCode, errMsg, result := e.executeAccountAction(job.ctx, job.action, job.params, item.TargetID)

	header, completeErr := e.completeItemWithRetry(job.opID, item.TargetIDHash, finalStatus, reasonCode, errMsg, result)
	if completeErr == nil && (IsTerminalOpStatus(header.Status) || header.Counts.Queued == 0) {
		removeFromQueue = true
	}
}

func (e *AccountJobEngine) executeAccountAction(ctx context.Context, action string, params AccountJobParams, accountID string) (status, reasonCode, msg string, result map[string]any) {
	switch action {
	case AccountActionProbe:
		if e.probeAccount == nil {
			return ItemStatusFailed, "action_not_configured", "probe handler is not configured", nil
		}
		out, err := e.probeAccount(ctx, accountID)
		if err != nil {
			if errors.Is(err, context.Canceled) && ctx.Err() != nil {
				if e.isShuttingDown() {
					return ItemStatusUnknown, "process_interrupted", "operation interrupted by process shutdown", nil
				}
				return ItemStatusCancelled, "cancelled_by_admin", "", nil
			}
			return ItemStatusFailed, "probe_error", SanitizeText(err.Error(), 512), nil
		}
		resMap := map[string]any{"result": out.Result}
		if out.Quota != nil {
			resMap["quota"] = *out.Quota
		}
		if strings.TrimSpace(out.RestoreAt) != "" {
			resMap["restore_at"] = strings.TrimSpace(out.RestoreAt)
		}
		switch strings.ToLower(strings.TrimSpace(out.Status)) {
		case ItemStatusSucceeded:
			return ItemStatusSucceeded, out.ReasonCode, SanitizeText(out.Message, 512), resMap
		case ItemStatusSkipped:
			return ItemStatusSkipped, out.ReasonCode, SanitizeText(out.Message, 512), resMap
		default:
			rc := out.ReasonCode
			if rc == "" {
				rc = "probe_failed"
			}
			return ItemStatusFailed, rc, SanitizeText(out.Message, 512), resMap
		}

	case AccountActionRefresh:
		return e.runOutcomeCallback(ctx, action, e.refreshAccount, accountID)
	case AccountActionEnable:
		if e.setAccountEnabled == nil {
			return ItemStatusFailed, "action_not_configured", "enable handler is not configured", nil
		}
		return e.runOutcomeCallback(ctx, action, func(c context.Context, id string) (AccountActionOutcome, error) {
			return e.setAccountEnabled(c, id, true)
		}, accountID)
	case AccountActionDisable:
		if e.setAccountEnabled == nil {
			return ItemStatusFailed, "action_not_configured", "disable handler is not configured", nil
		}
		return e.runOutcomeCallback(ctx, action, func(c context.Context, id string) (AccountActionOutcome, error) {
			return e.setAccountEnabled(c, id, false)
		}, accountID)
	case AccountActionGroup:
		if e.bindAccountGroup == nil {
			return ItemStatusFailed, "action_not_configured", "group handler is not configured", nil
		}
		targetGroup := strings.TrimSpace(params.GroupID)
		return e.runOutcomeCallback(ctx, action, func(c context.Context, id string) (AccountActionOutcome, error) {
			return e.bindAccountGroup(c, id, targetGroup)
		}, accountID)
	case AccountActionDelete:
		return e.runOutcomeCallback(ctx, action, e.deleteAccount, accountID)
	default:
		return ItemStatusFailed, "invalid_action", "unsupported account action", nil
	}
}

func (e *AccountJobEngine) runOutcomeCallback(
	ctx context.Context,
	action string,
	fn func(ctx context.Context, accountID string) (AccountActionOutcome, error),
	accountID string,
) (status, reasonCode, msg string, result map[string]any) {
	if fn == nil {
		return ItemStatusFailed, "action_not_configured", action + " handler is not configured", nil
	}
	out, err := fn(ctx, accountID)
	if err != nil {
		if errors.Is(err, context.Canceled) && ctx.Err() != nil {
			if e.isShuttingDown() {
				return ItemStatusUnknown, "process_interrupted", "operation interrupted by process shutdown", nil
			}
			return ItemStatusUnknown, "cancelled_in_flight", "action cancelled while in flight", nil
		}
		return ItemStatusFailed, action + "_error", SanitizeText(err.Error(), 512), nil
	}
	st := strings.ToLower(strings.TrimSpace(out.Status))
	if !IsTerminalItemStatus(st) {
		st = ItemStatusSucceeded
	}
	return st, strings.TrimSpace(out.ReasonCode), SanitizeText(out.Message, 512), SanitizeMap(out.Result)
}

func (e *AccountJobEngine) lockAccount(accountID string) func() {
	e.acctLockMu.Lock()
	entry, ok := e.acctLocks[accountID]
	if !ok {
		entry = &accountLockEntry{}
		e.acctLocks[accountID] = entry
	}
	entry.refs++
	e.acctLockMu.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		e.acctLockMu.Lock()
		entry.refs--
		if entry.refs <= 0 {
			delete(e.acctLocks, accountID)
		}
		e.acctLockMu.Unlock()
	}
}

func (e *AccountJobEngine) validateActionScopeParams(ctx context.Context, rawAction string, scope AccountScope, params AccountJobParams) (string, AccountScope, AccountJobParams, error) {
	action, normScope, normParams, err := normalizeAndValidateShape(rawAction, scope, params)
	if err != nil {
		return "", AccountScope{}, AccountJobParams{}, err
	}
	if action == AccountActionGroup {
		if err := e.validateTargetGroup(ctx, normParams); err != nil {
			return "", AccountScope{}, AccountJobParams{}, err
		}
	}
	return action, normScope, normParams, nil
}

func (e *AccountJobEngine) validateTargetGroup(ctx context.Context, params AccountJobParams) error {
	groupID := strings.TrimSpace(params.GroupID)
	if e.validateGroup != nil {
		if err := e.validateGroup(ctx, groupID); err != nil {
			return fmt.Errorf("%w: %s", ErrInvalidGroup, SanitizeText(err.Error(), 256))
		}
		return nil
	}
	if groupID == "" && !params.ClearGroup {
		return fmt.Errorf("%w: group_id is required", ErrInvalidGroup)
	}
	return nil
}

func normalizeAndValidateShape(rawAction string, scope AccountScope, params AccountJobParams) (string, AccountScope, AccountJobParams, error) {
	action := strings.ToLower(strings.TrimSpace(rawAction))
	if !IsValidAccountAction(action) {
		return "", AccountScope{}, AccountJobParams{}, fmt.Errorf("%w: unsupported action %q", ErrInvalidInput, rawAction)
	}

	normParams := AccountJobParams{
		GroupID:       strings.TrimSpace(params.GroupID),
		ClearGroup:    params.ClearGroup,
		ConfirmDelete: params.ConfirmDelete,
		ConfirmPhrase: strings.TrimSpace(params.ConfirmPhrase),
	}

	// 严禁非分组动作混入分组参数（特别是 delete + group_id 冲突必须硬拒绝）。
	if action != AccountActionGroup && (normParams.GroupID != "" || normParams.ClearGroup) {
		return "", AccountScope{}, AccountJobParams{}, fmt.Errorf("%w: group parameters are only valid for group action", ErrInvalidInput)
	}

	kind := strings.ToLower(strings.TrimSpace(scope.Kind))
	acctID := strings.TrimSpace(scope.AccountID)
	hasIDs := len(scope.IDs) > 0
	hasFilter := len(scope.Filter) > 0

	var normScope AccountScope
	switch kind {
	case ScopeKindSingle:
		if acctID == "" {
			return "", AccountScope{}, AccountJobParams{}, fmt.Errorf("%w: single scope requires account_id", ErrInvalidInput)
		}
		if hasIDs || hasFilter {
			return "", AccountScope{}, AccountJobParams{}, fmt.Errorf("%w: single scope cannot combine ids or filter", ErrInvalidInput)
		}
		normScope = AccountScope{Kind: ScopeKindSingle, AccountID: acctID}

	case ScopeKindIDs:
		if !hasIDs {
			return "", AccountScope{}, AccountJobParams{}, fmt.Errorf("%w: ids scope requires non-empty ids", ErrInvalidInput)
		}
		if acctID != "" || hasFilter {
			return "", AccountScope{}, AccountJobParams{}, fmt.Errorf("%w: ids scope cannot combine account_id or filter", ErrInvalidInput)
		}
		seen := make(map[string]struct{}, len(scope.IDs))
		dedup := make([]string, 0, len(scope.IDs))
		for _, rawID := range scope.IDs {
			trimmed := strings.TrimSpace(rawID)
			if trimmed == "" {
				return "", AccountScope{}, AccountJobParams{}, fmt.Errorf("%w: ids scope contains empty account id", ErrInvalidInput)
			}
			h := storage.HashKeySHA256(trimmed)
			if _, ok := seen[h]; ok {
				continue
			}
			seen[h] = struct{}{}
			dedup = append(dedup, trimmed)
		}
		normScope = AccountScope{Kind: ScopeKindIDs, IDs: dedup}

	case ScopeKindFilter:
		if acctID != "" || hasIDs {
			return "", AccountScope{}, AccountJobParams{}, fmt.Errorf("%w: filter scope cannot combine account_id or ids", ErrInvalidInput)
		}
		cleanFilter := make(map[string]any, len(scope.Filter))
		for k, v := range scope.Filter {
			cleanFilter[strings.TrimSpace(k)] = v
		}
		normScope = AccountScope{Kind: ScopeKindFilter, Filter: cleanFilter}

	default:
		return "", AccountScope{}, AccountJobParams{}, fmt.Errorf("%w: scope.kind must be filter, ids, or single", ErrInvalidInput)
	}

	return action, normScope, normParams, nil
}

type evaluatedCandidate struct {
	candidate  ScopedAccountCandidate
	eligible   bool
	skipReason string
}

type evaluatedScope struct {
	candidates    []evaluatedCandidate
	eligibleCount int
	skippedCount  int
	skipReasons   map[string]int
	previewDigest string
}

func evaluateResolvedScope(actorID, action string, scope AccountScope, params AccountJobParams, resolved ResolvedScope) (evaluatedScope, error) {
	seen := make(map[string]struct{}, len(resolved.Candidates))
	out := evaluatedScope{
		candidates:  make([]evaluatedCandidate, 0, len(resolved.Candidates)),
		skipReasons: make(map[string]int),
	}

	digestTargets := make([]string, 0, len(resolved.Candidates))
	for _, cand := range resolved.Candidates {
		id := strings.TrimSpace(cand.AccountID)
		if id == "" {
			return evaluatedScope{}, fmt.Errorf("%w: resolved candidate has empty account_id", ErrInvalidInput)
		}
		h := storage.HashKeySHA256(id)
		if _, dup := seen[h]; dup {
			continue
		}
		seen[h] = struct{}{}
		cand.AccountID = id

		eligible, skipReason := evaluateCandidateEligibility(action, params, cand)
		if eligible {
			out.eligibleCount++
			digestTargets = append(digestTargets, h+":1:")
		} else {
			out.skippedCount++
			out.skipReasons[skipReason]++
			digestTargets = append(digestTargets, h+":0:"+skipReason)
		}
		out.candidates = append(out.candidates, evaluatedCandidate{
			candidate:  cand,
			eligible:   eligible,
			skipReason: skipReason,
		})
	}

	// preview_digest 绑定操作者、动作、业务参数（不含删除确认弹窗字段）、范围类型、账号域代次与精确去重目标资格列表。
	digestPayload := map[string]any{
		"actor":               actorID,
		"action":              action,
		"group_id":            params.GroupID,
		"clear_group":         params.ClearGroup,
		"scope_kind":          scope.Kind,
		"accounts_generation": resolved.AccountsGeneration,
		"targets":             digestTargets,
	}
	raw, _ := json.Marshal(digestPayload)
	out.previewDigest = storage.HashKeySHA256(string(raw))
	return out, nil
}

func evaluateCandidateEligibility(action string, params AccountJobParams, cand ScopedAccountCandidate) (bool, string) {
	if cand.SkipReasons != nil {
		if custom := strings.TrimSpace(cand.SkipReasons[action]); custom != "" {
			return false, custom
		}
	}
	disabled := !cand.Enabled || isDisabledStatus(cand.Status)
	switch action {
	case AccountActionProbe:
		if disabled {
			return false, "account_disabled"
		}
		if !cand.CanProbe {
			return false, "probe_unsupported"
		}
		return true, ""
	case AccountActionRefresh:
		if disabled {
			return false, "account_disabled"
		}
		if !cand.CanRefresh {
			return false, "refresh_unsupported"
		}
		return true, ""
	case AccountActionEnable:
		if !disabled {
			return false, "already_enabled"
		}
		return true, ""
	case AccountActionDisable:
		if disabled {
			return false, "already_disabled"
		}
		return true, ""
	case AccountActionGroup:
		if strings.TrimSpace(cand.GroupID) == strings.TrimSpace(params.GroupID) {
			return false, "already_in_group"
		}
		return true, ""
	case AccountActionDelete:
		return true, ""
	default:
		return false, "unsupported_action"
	}
}

func isDisabledStatus(status string) bool {
	s := strings.ToLower(strings.TrimSpace(status))
	return s == "disabled" || s == "禁用"
}

func requiresDeletePhraseConfirmation(action string, scope AccountScope, resolved ResolvedScope) bool {
	if action != AccountActionDelete || scope.Kind != ScopeKindFilter {
		return false
	}
	if resolved.IsUnfilteredAllPool || resolved.IsChannelOnlyFilter {
		return true
	}
	return isChannelOnlyOrEmptyFilter(scope.Filter)
}

func isChannelOnlyOrEmptyFilter(filter map[string]any) bool {
	activeKeys := make([]string, 0, len(filter))
	for k, v := range filter {
		lowerKey := strings.ToLower(strings.TrimSpace(k))
		if lowerKey == "status_mode" || isEmptyFilterValue(v) {
			continue
		}
		activeKeys = append(activeKeys, lowerKey)
	}
	if len(activeKeys) == 0 {
		return true
	}
	for _, k := range activeKeys {
		switch k {
		case "channel", "channel_id", "source_type":
			continue
		default:
			return false
		}
	}
	return true
}

func isEmptyFilterValue(v any) bool {
	switch typed := v.(type) {
	case nil:
		return true
	case string:
		trimmed := strings.TrimSpace(typed)
		return trimmed == "" || strings.EqualFold(trimmed, "all")
	case []string:
		return len(typed) == 0
	case []any:
		return len(typed) == 0
	default:
		return false
	}
}

func computeSubmitFingerprint(actorID, action string, scope AccountScope, params AccountJobParams, expectedGen *uint64, previewDigest string) string {
	var genVal any
	if expectedGen != nil {
		genVal = *expectedGen
	}
	sortedIDs := append([]string(nil), scope.IDs...)
	sort.Strings(sortedIDs)
	raw, _ := json.Marshal(map[string]any{
		"actor":               actorID,
		"action":              action,
		"scope_kind":          scope.Kind,
		"account_id":          scope.AccountID,
		"ids":                 sortedIDs,
		"filter":              SanitizeMap(scope.Filter),
		"group_id":            params.GroupID,
		"clear_group":         params.ClearGroup,
		"confirm_delete":      params.ConfirmDelete,
		"confirm_phrase":      params.ConfirmPhrase,
		"expected_generation": genVal,
		"preview_digest":      strings.TrimSpace(previewDigest),
	})
	return storage.HashKeySHA256(string(raw))
}

func normalizeActorID(actor string) string {
	a := strings.TrimSpace(actor)
	if a == "" {
		return "admin"
	}
	return truncateUTF8Runes(SanitizeText(a, 64), 64)
}
