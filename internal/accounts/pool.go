package accounts

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

var (
	ErrNoSelectableAccount = errors.New("no selectable account")
	// ErrDailyLimitReached 包装 ErrNoSelectableAccount，既可独立诊断单号每日软上限，又兼容既有 ErrNoSelectableAccount 判定。
	ErrDailyLimitReached   = fmt.Errorf("%w: daily image limit reached", ErrNoSelectableAccount)
	ErrQuotaExhausted      = errors.New("quota exhausted")
	ErrReservationNotFound = errors.New("reservation not found")
	ErrPoolClosed          = errors.New("account pool closed")
)

const (
	SelectModeText  SelectMode = "text"
	SelectModeImage SelectMode = "image"

	OperationImage  = "image"
	OperationEdit   = "edit"
	OperationUpload = "upload"
)

type SelectMode string

type Filter struct {
	SourceType  string
	ChannelID   string
	LineID      string
	PlanType    string
	ExcludeIDs  []string
	RequireSlot bool
	Mode        SelectMode
	// AllowedRoutes 可选限制 ChatGPT 线路白名单（"web" / "codex"）；nil 或空表示不限线路、自动分流。
	AllowedRoutes []string
	// DailyLimit 可选单号每日生图软上限（按东八区自然日计数）；<=0 表示不限制。
	DailyLimit int
	// Operation 指定请求所需能力（"image" 纯文生图 | "edit" 参考图编辑 | "upload" 上传）。
	// 当 Operation 为 "edit"/"upload" 或 RequireUpload 为 true 时，Web 线路受 UploadCooldown 限制，
	// 而 Codex 线路（编辑内嵌参考图不走网页上传）豁免 UploadCooldown；
	// 当为纯文生图（空或 "image" 且 !RequireUpload）时，仅处于 UploadCooldown 的账号仍正常可选。
	Operation     string
	RequireUpload bool
}

type SelectOptions struct {
	Filter           Filter
	Wait             bool
	WaitEvery        time.Duration
	MaxWait          time.Duration
	Prefer           Availability
	AllowUnconfirmed bool
	// RejectKnownZero 为 true 时，在选号阶段直接拦截已新鲜确认已知零余额
	// （!ImageQuotaUnknown && Quota == 0 && IsFresh）的账号，并在全部候选均因额度耗尽不可选时返回 ErrQuotaExhausted。
	RejectKnownZero bool
}

type Reservation struct {
	ID        string
	AccountID string
	Token     string
	ChannelID string
	Source    string
	LeaseID   uint64
}

type SlotView struct {
	AccountID string
	InFlight  int
	Capacity  int
}

type PoolConfig struct {
	Freshness             time.Duration
	Concurrency           int
	Now                   func() time.Time
	NewID                 func() string
	VerificationPersister func(identity string)
}

type Pool struct {
	mu          sync.Mutex
	cond        *sync.Cond
	repo        Repository
	freshness   time.Duration
	concurrency int
	now         func() time.Time
	newID       func() string
	rr          int
	leases      map[uint64]string
	nextLease   uint64
	inflight    map[string]int
	closed      bool

	appliedGeneration     uint64
	unavailableErr        error
	tombstones            map[string]struct{}
	verificationPersister func(identity string)
}

func NewPool(repo Repository, cfg PoolConfig) *Pool {
	if repo == nil {
		repo = NewMemoryRepository()
	}
	pool := &Pool{
		repo:                  repo,
		freshness:             FreshnessWindow(cfg.Freshness),
		concurrency:           cfg.Concurrency,
		now:                   cfg.Now,
		newID:                 cfg.NewID,
		leases:                map[uint64]string{},
		inflight:              map[string]int{},
		tombstones:            map[string]struct{}{},
		verificationPersister: cfg.VerificationPersister,
	}
	if pool.concurrency <= 0 {
		pool.concurrency = 1
	}
	if pool.now == nil {
		pool.now = func() time.Time { return time.Now().UTC() }
	}
	if pool.newID == nil {
		pool.newID = defaultID
	}
	pool.cond = sync.NewCond(&pool.mu)
	return pool
}

func (p *Pool) Metrics(filter Filter) Metrics {
	p.mu.Lock()
	defer p.mu.Unlock()
	return Evaluate(p.snapshotsLocked(filter, false), p.now(), p.freshness)
}

func (p *Pool) Snapshot(filter Filter) []AccountSnapshot {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.snapshotsLocked(filter, true)
}

// AllSnapshots 返回池中所有非 tombstone 的保留渠道账号快照（含 chatgpt、vivify、igly），
// 供全池额度巡检与跨渠道维护使用。
func (p *Pool) AllSnapshots() []AccountSnapshot {
	if p == nil || p.repo == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	items := p.repo.List()
	out := make([]AccountSnapshot, 0, len(items))
	for _, account := range items {
		if _, tomb := p.tombstones[account.Identity()]; tomb {
			continue
		}
		account.InFlight = p.inflight[account.Identity()]
		out = append(out, account)
	}
	return out
}

// RuntimeSnapshotMap 单次持锁导出池中所有非 tombstone 账号的轻量运行态映射（以 Identity 为键），
// 供只读有效状态分类与汇总使用，零 DB 查询、零网络探测。
func (p *Pool) RuntimeSnapshotMap() map[string]AccountSnapshot {
	if p == nil || p.repo == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	items := p.repo.List()
	out := make(map[string]AccountSnapshot, len(items))
	for _, account := range items {
		id := account.Identity()
		if id == "" {
			continue
		}
		if _, tomb := p.tombstones[id]; tomb {
			continue
		}
		account.InFlight = p.inflight[id]
		out[id] = account
	}
	return out
}

// GetAccount 按不透明 Identity 或原始凭据查找单条账号快照副本。
func (p *Pool) GetAccount(idOrToken string) (AccountSnapshot, bool) {
	if p == nil || p.repo == nil {
		return AccountSnapshot{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	snap, ok := p.repo.Get(idOrToken)
	if !ok {
		return AccountSnapshot{}, false
	}
	if _, tomb := p.tombstones[snap.Identity()]; tomb {
		return AccountSnapshot{}, false
	}
	snap.InFlight = p.inflight[snap.Identity()]
	return snap, true
}

// GetAccountByStrictID 仅按稳定不透明 account_id 精确查找单条账号快照副本，绝不回落匹配明文凭据。
func (p *Pool) GetAccountByStrictID(accountID string) (AccountSnapshot, bool) {
	if p == nil || p.repo == nil {
		return AccountSnapshot{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	snap, ok := p.repo.GetByStrictID(accountID)
	if !ok {
		return AccountSnapshot{}, false
	}
	if _, tomb := p.tombstones[snap.Identity()]; tomb {
		return AccountSnapshot{}, false
	}
	snap.InFlight = p.inflight[snap.Identity()]
	return snap, true
}

func (p *Pool) Slots() []SlotView {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]SlotView, 0, len(p.inflight))
	for id, count := range p.inflight {
		out = append(out, SlotView{AccountID: id, InFlight: count, Capacity: p.concurrency})
	}
	return out
}

func (p *Pool) InFlight(id string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.inflight[id]
}

func (p *Pool) Select(ctx context.Context, opts SelectOptions) (Reservation, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	opts.Filter = normalizeFilter(opts.Filter)
	waitEvery := opts.WaitEvery
	if waitEvery <= 0 {
		waitEvery = 20 * time.Millisecond
	}
	var waitDeadline time.Time
	if opts.MaxWait > 0 {
		waitDeadline = time.Now().Add(opts.MaxWait)
	}

	stopWait := make(chan struct{})
	var once sync.Once
	wake := func() { once.Do(func() { close(stopWait) }) }
	go func() {
		select {
		case <-ctx.Done():
			p.mu.Lock()
			p.cond.Broadcast()
			p.mu.Unlock()
			wake()
		case <-stopWait:
		}
	}()
	defer wake()

	p.mu.Lock()
	defer p.mu.Unlock()
	for {
		if p.closed {
			return Reservation{}, ErrPoolClosed
		}
		if err := ctx.Err(); err != nil {
			return Reservation{}, err
		}
		if !waitDeadline.IsZero() && !time.Now().Before(waitDeadline) {
			return Reservation{}, context.DeadlineExceeded
		}
		if p.unavailableErr != nil {
			return Reservation{}, fmt.Errorf("accounts pool unavailable: %w", p.unavailableErr)
		}

		ready := p.readyLocked(opts)
		if len(ready) == 0 {
			if selectable := p.selectableLocked(opts); len(selectable) == 0 {
				return Reservation{}, p.selectionErrorLocked(opts)
			}
			if !opts.Wait {
				return Reservation{}, ErrNoSelectableAccount
			}
			p.waitLocked(waitEvery)
			continue
		}

		account := ready[p.rr%len(ready)]
		p.rr++
		id := account.Identity()
		if opts.Filter.RequireSlot {
			p.inflight[id]++
			p.nextLease++
			leaseID := p.nextLease
			p.leases[leaseID] = id
			return Reservation{
				ID:        p.newID(),
				AccountID: id,
				Token:     account.AccessToken,
				ChannelID: account.ChannelID,
				Source:    account.SourceType,
				LeaseID:   leaseID,
			}, nil
		}
		return Reservation{
			ID:        p.newID(),
			AccountID: id,
			Token:     account.AccessToken,
			ChannelID: account.ChannelID,
			Source:    account.SourceType,
		}, nil
	}
}

func (p *Pool) Release(res Reservation) {
	if res.LeaseID == 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	id, ok := p.leases[res.LeaseID]
	if !ok {
		return
	}
	delete(p.leases, res.LeaseID)
	current := p.inflight[id]
	if current <= 1 {
		delete(p.inflight, id)
	} else {
		p.inflight[id] = current - 1
	}
	if p.inflight[id] == 0 {
		if _, tomb := p.tombstones[id]; tomb {
			delete(p.tombstones, id)
			p.repo.Remove(id)
		}
	}
	p.cond.Broadcast()
}

func (p *Pool) ApplyOutcome(res Reservation, outcome Outcome) (AccountSnapshot, bool) {
	p.Release(res)
	if outcome.Transition.Noop() {
		account, ok := p.repo.Get(res.AccountID)
		return account, ok
	}
	p.mu.Lock()
	out, ok := p.repo.Apply(res.AccountID, func(account AccountSnapshot) AccountSnapshot {
		return ApplyTransition(account, outcome.Transition, p.now())
	})
	var persister func(string)
	if ok {
		p.cond.Broadcast()
		if outcome.Transition.VerificationRequired != nil {
			persister = p.verificationPersister
		}
	}
	p.mu.Unlock()
	if ok && persister != nil {
		persister(out.Identity())
	}
	return out, ok
}

// ApplyProbeResult 直接把探活结果应用到号池内存（无 reservation）。
func (p *Pool) ApplyProbeResult(identity string, transition Transition) bool {
	return p.ApplyProbeResultIfMatch(identity, "", transition)
}

// ApplyProbeResultIfMatch 在持有号池锁内校验账号凭据快照指纹后再应用探活结果；
// 若 expectedCredDigest 非空且当前账号凭据指纹已变化，则丢弃该陈旧探活结果并返回 false。
func (p *Pool) ApplyProbeResultIfMatch(identity, expectedCredDigest string, transition Transition) bool {
	if identity == "" {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	account, ok := p.repo.Get(identity)
	if !ok {
		return false
	}
	if expectedCredDigest != "" && AccountProbeCredentialFingerprint(account) != expectedCredDigest {
		return false
	}
	p.repo.Put(ApplyTransition(account, transition, p.now()))
	p.cond.Broadcast()
	return true
}

// SetVerificationPersister 绑定人工验证暂停状态的持久化回调（由 AccountsDomain 装配）。
func (p *Pool) SetVerificationPersister(fn func(identity string)) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.verificationPersister = fn
}

// PausedVerificationCount 返回当前处于待人工验证暂停（challenge pause）状态的账号数。
func (p *Pool) PausedVerificationCount() int {
	if p == nil || p.repo == nil {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	count := 0
	for _, account := range p.repo.List() {
		if _, tomb := p.tombstones[account.Identity()]; tomb {
			continue
		}
		if account.VerificationRequired {
			count++
		}
	}
	return count
}

// RecordImageCooldown 记录生图运行时冷却（与账号持久 Status 解耦，单调不缩短既有冷却）。
func (p *Pool) RecordImageCooldown(accountID string, duration time.Duration, reason string) (AccountSnapshot, bool) {
	if p == nil || strings.TrimSpace(accountID) == "" || duration <= 0 {
		return AccountSnapshot{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now().UTC()
	until := now.Add(duration)
	safeReason := SanitizeReason(reason)
	out, ok := p.repo.Apply(accountID, func(account AccountSnapshot) AccountSnapshot {
		if until.After(account.ImageCooldownUntil) {
			account.ImageCooldownUntil = until
		}
		account.ImageCooldownSetAt = now
		if safeReason != "" {
			if account.Fields == nil {
				account.Fields = map[string]any{}
			}
			account.Fields["last_image_cooldown_reason"] = safeReason
		}
		return account
	})
	if ok {
		p.cond.Broadcast()
	}
	return out, ok
}

// RecordUploadCooldown 记录参考图上传运行时冷却（与账号持久 Status 解耦，不影响纯文生图）。
func (p *Pool) RecordUploadCooldown(accountID string, duration time.Duration, reason string) (AccountSnapshot, bool) {
	if p == nil || strings.TrimSpace(accountID) == "" || duration <= 0 {
		return AccountSnapshot{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now().UTC()
	until := now.Add(duration)
	safeReason := SanitizeReason(reason)
	out, ok := p.repo.Apply(accountID, func(account AccountSnapshot) AccountSnapshot {
		if until.After(account.UploadCooldownUntil) {
			account.UploadCooldownUntil = until
		}
		account.UploadCooldownSetAt = now
		if safeReason != "" {
			if account.Fields == nil {
				account.Fields = map[string]any{}
			}
			account.Fields["last_upload_cooldown_reason"] = safeReason
		}
		return account
	})
	if ok {
		p.cond.Broadcast()
	}
	return out, ok
}

// RecordVerificationRequired 将账号置入待人工验证暂停状态（不修改持久禁用状态，记录脱敏原因），
// 若已绑定持久化仓库则同步落盘至 accounts.json，避免进程重启后丢失暂停状态。
func (p *Pool) RecordVerificationRequired(accountID string, reason string) (AccountSnapshot, bool) {
	if p == nil || strings.TrimSpace(accountID) == "" {
		return AccountSnapshot{}, false
	}
	p.mu.Lock()
	now := p.now().UTC()
	safeReason := SanitizeReason(reason)
	if safeReason == "" {
		safeReason = "human verification required"
	}
	out, ok := p.repo.Apply(accountID, func(account AccountSnapshot) AccountSnapshot {
		account.VerificationRequired = true
		account.VerificationReason = safeReason
		account.VerificationSetAt = now
		if account.Fields == nil {
			account.Fields = map[string]any{}
		}
		account.Fields["verification_required"] = true
		account.Fields["verification_reason"] = safeReason
		account.Fields["verification_set_at"] = now.Format(time.RFC3339Nano)
		return account
	})
	var persister func(string)
	if ok {
		p.cond.Broadcast()
		persister = p.verificationPersister
	}
	p.mu.Unlock()
	if ok && persister != nil {
		persister(out.Identity())
	}
	return out, ok
}

// ResolveVerification 人工确认或受控解除账号的验证暂停状态，并同步持久化清除磁盘标记。
func (p *Pool) ResolveVerification(accountID string) (AccountSnapshot, bool) {
	if p == nil || strings.TrimSpace(accountID) == "" {
		return AccountSnapshot{}, false
	}
	p.mu.Lock()
	out, ok := p.repo.Apply(accountID, func(account AccountSnapshot) AccountSnapshot {
		account.VerificationRequired = false
		account.VerificationReason = ""
		account.VerificationSetAt = time.Time{}
		if account.Fields != nil {
			delete(account.Fields, "verification_required")
			delete(account.Fields, "verification_reason")
			delete(account.Fields, "verification_set_at")
		}
		return account
	})
	var persister func(string)
	if ok {
		p.cond.Broadcast()
		persister = p.verificationPersister
	}
	p.mu.Unlock()
	if ok && persister != nil {
		persister(out.Identity())
	}
	return out, ok
}

// RecordDailyImageUsage 按固定东八区自然日（YYYY-MM-DD）累加账号当日生图数量；跨日自动重置为 count。
func (p *Pool) RecordDailyImageUsage(accountID string, count int, now time.Time) {
	if p == nil || strings.TrimSpace(accountID) == "" || count <= 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if now.IsZero() {
		now = p.now()
	}
	today := DailyImageDateInShanghai(now)
	_, ok := p.repo.Apply(accountID, func(account AccountSnapshot) AccountSnapshot {
		if strings.TrimSpace(account.DailyImageDate) != today {
			account.DailyImageDate = today
			account.DailyImageCount = count
		} else {
			account.DailyImageCount += count
		}
		if account.Fields == nil {
			account.Fields = map[string]any{}
		}
		account.Fields["daily_image_date"] = account.DailyImageDate
		account.Fields["daily_image_count"] = account.DailyImageCount
		return account
	})
	if ok {
		p.cond.Broadcast()
	}
}

// ClearAccountCooldown 一次性清除指定账号的生图冷却、上传冷却、人工验证暂停、历史限流状态与已知零余额拦截窗口，
// 仅当实际清除了上述任意状态时返回 true，并在释放号池锁之后调用 verificationPersister 同步持久化清除验证暂停标记。
func (p *Pool) ClearAccountCooldown(accountID string) bool {
	if p == nil || strings.TrimSpace(accountID) == "" {
		return false
	}
	p.mu.Lock()
	canonicalID, changed, found := p.clearAccountCooldownLocked(accountID)
	var persister func(string)
	if found && changed {
		persister = p.verificationPersister
	}
	p.mu.Unlock()
	if found && changed && persister != nil {
		persister(canonicalID)
	}
	return changed
}

// ClearAccountCooldownNoPersist 仅清除号池内存中的冷却、人工验证暂停、历史限流状态与已知零余额拦截窗口，
// 不回调 verificationPersister，供 AccountsDomain 在已持有 d.mu 时按单向锁序（d.mu -> pool.mu）安全调用。
func (p *Pool) ClearAccountCooldownNoPersist(accountID string) bool {
	if p == nil || strings.TrimSpace(accountID) == "" {
		return false
	}
	p.mu.Lock()
	_, changed, _ := p.clearAccountCooldownLocked(accountID)
	p.mu.Unlock()
	return changed
}

// clearAccountCooldownLocked 在持有 p.mu 时严格按稳定不透明 ID 精确清理账号运行时阻塞态，并准确报告是否有实际状态变更。
func (p *Pool) clearAccountCooldownLocked(accountID string) (canonicalID string, changed bool, found bool) {
	if p == nil || p.repo == nil {
		return "", false, false
	}
	targetSnap, exists := p.repo.GetByStrictID(accountID)
	if !exists {
		return "", false, false
	}
	targetID := targetSnap.Identity()
	if _, tomb := p.tombstones[targetID]; tomb {
		return "", false, false
	}
	out, ok := p.repo.Apply(targetID, func(account AccountSnapshot) AccountSnapshot {
		if !account.ImageCooldownUntil.IsZero() || !account.ImageCooldownSetAt.IsZero() {
			account.ImageCooldownUntil = time.Time{}
			account.ImageCooldownSetAt = time.Time{}
			changed = true
		}
		if !account.UploadCooldownUntil.IsZero() || !account.UploadCooldownSetAt.IsZero() {
			account.UploadCooldownUntil = time.Time{}
			account.UploadCooldownSetAt = time.Time{}
			changed = true
		}
		if account.VerificationRequired || account.VerificationReason != "" || !account.VerificationSetAt.IsZero() {
			account.VerificationRequired = false
			account.VerificationReason = ""
			account.VerificationSetAt = time.Time{}
			changed = true
		}
		wasLimited := IsLimitedStatus(account.Status)
		wasKnownZero := !account.ImageQuotaUnknown && account.Quota <= 0 && !account.LastRemoteChecked.IsZero()
		if wasLimited {
			account.Status = StatusNormal
			if account.Fields == nil {
				account.Fields = map[string]any{}
			}
			account.Fields["status"] = StatusNormal
			changed = true
		}
		if wasLimited || wasKnownZero {
			if !account.LastRemoteChecked.IsZero() {
				account.LastRemoteChecked = time.Time{}
				if wasKnownZero {
					changed = true
				}
			}
			if account.Fields != nil {
				delete(account.Fields, "last_remote_checked_at")
			}
		}
		if account.Fields != nil {
			for _, field := range []string{
				"last_image_cooldown_reason",
				"last_upload_cooldown_reason",
				"verification_required",
				"verification_reason",
				"verification_set_at",
				"restore_at",
				"quota_reset_at",
				"rate_limited_until",
				"cooldown_until",
			} {
				if _, exists := account.Fields[field]; exists {
					delete(account.Fields, field)
					changed = true
				}
			}
		}
		return account
	})
	if !ok {
		return "", false, false
	}
	if changed {
		p.cond.Broadcast()
	}
	return out.Identity(), changed, true
}

// RecordAttemptSuccess 在一次业务请求成功完成时通知号池，严格遵守等待时间与人工验证门禁：
//   - 绝不自动清除 VerificationRequired（必须经 ResolveVerification 人工/受控解除）；
//   - 凡当前仍处于未到期的冷却期（now.Before(CooldownUntil)），绝不允许因任何并发成功请求提前清零，
//     必须遵守冷却等待时间自然到期后才可回收过期冷却状态；
//   - 纯文生图（operation="image"）只回收已到期的 ImageCooldown，绝不触碰 UploadCooldown。
func (p *Pool) RecordAttemptSuccess(accountID string, operation string, requestStartedAt time.Time) (AccountSnapshot, bool) {
	if p == nil || strings.TrimSpace(accountID) == "" {
		return AccountSnapshot{}, false
	}
	_ = requestStartedAt
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now().UTC()
	op := strings.ToLower(strings.TrimSpace(operation))
	usedUpload := op == OperationEdit || op == OperationUpload

	out, ok := p.repo.Apply(accountID, func(account AccountSnapshot) AccountSnapshot {
		if account.VerificationRequired {
			return account
		}
		if !account.ImageCooldownUntil.IsZero() && !now.Before(account.ImageCooldownUntil) {
			account.ImageCooldownUntil = time.Time{}
		}
		if usedUpload && !account.UploadCooldownUntil.IsZero() && !now.Before(account.UploadCooldownUntil) {
			account.UploadCooldownUntil = time.Time{}
		}
		return account
	})
	if ok {
		p.cond.Broadcast()
	}
	return out, ok
}

// RecordQuotaObservation 在可控时钟下记录一次远端额度观测（保护已知零值不被旧正数覆盖）。
func (p *Pool) RecordQuotaObservation(accountID string, observedQuota *int, unknown bool) (AccountSnapshot, bool) {
	if p == nil || strings.TrimSpace(accountID) == "" {
		return AccountSnapshot{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now().UTC()
	out, ok := p.repo.Apply(accountID, func(account AccountSnapshot) AccountSnapshot {
		return ApplyQuotaObservation(account, observedQuota, unknown, now)
	})
	if ok {
		p.cond.Broadcast()
	}
	return out, ok
}

func (p *Pool) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	p.cond.Broadcast()
}

func (p *Pool) AppliedGeneration() uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.appliedGeneration
}

func (p *Pool) UnavailableErr() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.unavailableErr
}

func (p *Pool) MarkUnavailable(err error) {
	if err == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.unavailableErr == nil {
		p.unavailableErr = err
	}
	p.cond.Broadcast()
}

func (p *Pool) Reconcile(ctx context.Context, items []map[string]any, generation uint64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if generation < p.appliedGeneration {
		return fmt.Errorf("accounts pool stale reconcile: generation %d < applied %d", generation, p.appliedGeneration)
	}
	next := make(map[string]AccountSnapshot, len(items))
	for _, raw := range items {
		if raw == nil {
			continue
		}
		snap, ok := SnapshotFromRaw(raw)
		if !ok {
			continue
		}
		if id := snap.Identity(); id != "" {
			next[id] = snap
		}
	}
	existing := make(map[string]AccountSnapshot, len(p.repo.List()))
	for _, snap := range p.repo.List() {
		existing[snap.Identity()] = snap
	}
	for id := range existing {
		if _, keep := next[id]; keep {
			continue
		}
		if p.inflight[id] > 0 {
			p.tombstones[id] = struct{}{}
		} else {
			p.repo.Remove(id)
		}
	}
	for _, raw := range items {
		if raw == nil {
			continue
		}
		snap, ok := SnapshotFromRaw(raw)
		if !ok {
			continue
		}
		id := snap.Identity()
		if id == "" {
			continue
		}
		if _, tomb := p.tombstones[id]; tomb {
			continue
		}
		if prev, ok := existing[id]; ok {
			snap = mergeReconciledSnapshot(prev, snap)
		}
		p.repo.Put(snap)
	}
	p.appliedGeneration = generation
	p.unavailableErr = nil
	p.cond.Broadcast()
	return nil
}

// mergeReconciledSnapshot 合并 durable 配置字段与既有运行时状态（包括分级冷却与人工验证暂停）：
// 一次无关的配置写或列表刷新不会清除内存中的生图冷却、上传冷却或验证暂停状态。
func mergeReconciledSnapshot(prev, durable AccountSnapshot) AccountSnapshot {
	merged := durable
	if asString(prev.Fields["status"]) != asString(durable.Fields["status"]) {
		merged.Status = durable.Status
	} else {
		merged.Status = prev.Status
	}
	if asInt(prev.Fields["quota"]) != asInt(durable.Fields["quota"]) {
		merged.Quota = durable.Quota
	} else {
		merged.Quota = prev.Quota
	}
	if asBool(prev.Fields["image_quota_unknown"]) != asBool(durable.Fields["image_quota_unknown"]) {
		merged.ImageQuotaUnknown = durable.ImageQuotaUnknown
	} else {
		merged.ImageQuotaUnknown = prev.ImageQuotaUnknown
	}
	if prev.LastRemoteChecked.After(durable.LastRemoteChecked) {
		merged.LastRemoteChecked = prev.LastRemoteChecked
	}

	// 保留运行时分级限制；人工验证暂停已支持持久化，若 durable 显式携带该字段则以 durable 为准，否则保留内存状态。
	merged.ImageCooldownUntil = prev.ImageCooldownUntil
	merged.ImageCooldownSetAt = prev.ImageCooldownSetAt
	merged.UploadCooldownUntil = prev.UploadCooldownUntil
	merged.UploadCooldownSetAt = prev.UploadCooldownSetAt
	// 保留运行期最新的东八区自然日生图计数，并同步写回 Fields 避免无关配置同步冲掉当日软上限统计。
	switch {
	case prev.DailyImageDate > durable.DailyImageDate:
		merged.DailyImageDate = prev.DailyImageDate
		merged.DailyImageCount = prev.DailyImageCount
	case prev.DailyImageDate == durable.DailyImageDate && prev.DailyImageCount > durable.DailyImageCount:
		merged.DailyImageDate = prev.DailyImageDate
		merged.DailyImageCount = prev.DailyImageCount
	}
	if merged.DailyImageDate != "" {
		if merged.Fields == nil {
			merged.Fields = map[string]any{}
		}
		merged.Fields["daily_image_date"] = merged.DailyImageDate
		merged.Fields["daily_image_count"] = merged.DailyImageCount
	}
	_, durableHasVer := durable.Fields["verification_required"]
	if durable.VerificationRequired || durableHasVer {
		merged.VerificationRequired = durable.VerificationRequired
		merged.VerificationReason = durable.VerificationReason
		merged.VerificationSetAt = durable.VerificationSetAt
	} else {
		merged.VerificationRequired = prev.VerificationRequired
		merged.VerificationReason = prev.VerificationReason
		merged.VerificationSetAt = prev.VerificationSetAt
	}

	if prev.Fields != nil {
		if merged.Fields == nil {
			merged.Fields = map[string]any{}
		}
		for key, value := range prev.Fields {
			if isVolatileReconcileField(key) {
				continue
			}
			if _, present := merged.Fields[key]; !present {
				merged.Fields[key] = value
			}
		}
	}
	return merged
}

// isVolatileReconcileField 标识会被持久化侧在恢复/续期/解除验证时主动清除的易失冷却、重置与错误字段，
// reconcile 合并时禁止从旧内存快照 prev.Fields 中复活这些已清除字段。
func isVolatileReconcileField(key string) bool {
	switch key {
	case "restore_at",
		"quota_reset_at",
		"rate_limited_until",
		"cooldown_until",
		"reset_at",
		"reset_after",
		"last_refresh_error",
		"last_image_cooldown_reason",
		"last_upload_cooldown_reason",
		"verification_required",
		"verification_reason",
		"verification_set_at",
		"client_id",
		"chatgpt_account_id":
		return true
	default:
		return false
	}
}

func (p *Pool) waitLocked(every time.Duration) {
	timer := time.AfterFunc(every, func() {
		p.mu.Lock()
		p.cond.Broadcast()
		p.mu.Unlock()
	})
	p.cond.Wait()
	timer.Stop()
}

func (p *Pool) snapshotsLocked(filter Filter, attachInFlight bool) []AccountSnapshot {
	filter = normalizeFilter(filter)
	items := p.repo.List()
	out := make([]AccountSnapshot, 0, len(items))
	excluded := excludedSet(filter.ExcludeIDs)
	for _, account := range items {
		if _, tomb := p.tombstones[account.Identity()]; tomb {
			continue
		}
		if !matchesFilter(account, filter) {
			continue
		}
		if excluded[account.Identity()] {
			continue
		}
		if attachInFlight {
			account.InFlight = p.inflight[account.Identity()]
		}
		out = append(out, account)
	}
	return out
}

func (p *Pool) selectableLocked(opts SelectOptions) []AccountSnapshot {
	filter := normalizeFilter(opts.Filter)
	now := p.now()
	requireUpload := filterRequiresUpload(filter)
	out := make([]AccountSnapshot, 0)
	for _, account := range p.snapshotsLocked(filter, true) {
		effectiveRequireUpload := accountRequiresUploadCheck(account, filter, requireUpload)
		if account.RuntimeBlockedFor(effectiveRequireUpload, now) {
			continue
		}
		if filter.DailyLimit > 0 && account.ReachedDailyLimit(filter.DailyLimit, now) {
			continue
		}
		if filter.Mode == SelectModeImage && opts.RejectKnownZero && p.isFreshKnownZeroLocked(account, now) {
			continue
		}
		if selectableFor(account, filter) {
			out = append(out, account)
		}
	}
	return out
}

func (p *Pool) readyLocked(opts SelectOptions) []AccountSnapshot {
	filter := normalizeFilter(opts.Filter)
	out := make([]AccountSnapshot, 0)
	now := p.now()
	for _, account := range p.selectableLocked(opts) {
		if filter.RequireSlot && p.inflight[account.Identity()] >= p.concurrency {
			continue
		}
		kind := Classify(account, now, p.freshness)
		if !allowAvailability(kind, opts) {
			if filter.Mode != SelectModeText || !IsLimitedStatus(account.Status) {
				continue
			}
		}
		out = append(out, account)
	}
	return out
}

func (p *Pool) selectionErrorLocked(opts SelectOptions) error {
	filter := normalizeFilter(opts.Filter)
	now := p.now()
	matched := 0
	exhaustedCount := 0
	dailyLimitedCount := 0
	requireUpload := filterRequiresUpload(filter)
	excluded := excludedSet(filter.ExcludeIDs)
	for _, account := range p.repo.List() {
		if _, tomb := p.tombstones[account.Identity()]; tomb {
			continue
		}
		if !matchesFilter(account, filter) || excluded[account.Identity()] {
			continue
		}
		// 已禁用账号不计入活跃候选总数，避免混合池（禁用 + 零余额 + 达日上限）误降级为 503。
		if IsDisabledAccount(account) {
			continue
		}
		matched++
		if IsLimitedStatus(account.Status) || (opts.RejectKnownZero && p.isFreshKnownZeroLocked(account, now)) {
			exhaustedCount++
			continue
		}
		effectiveRequireUpload := accountRequiresUploadCheck(account, filter, requireUpload)
		if filter.DailyLimit > 0 && selectableFor(account, filter) &&
			!account.RuntimeBlockedFor(effectiveRequireUpload, now) &&
			account.ReachedDailyLimit(filter.DailyLimit, now) {
			dailyLimitedCount++
		}
	}
	if filter.Mode == SelectModeImage && matched > 0 && exhaustedCount == matched {
		return ErrQuotaExhausted
	}
	if dailyLimitedCount > 0 && dailyLimitedCount+exhaustedCount == matched {
		return ErrDailyLimitReached
	}
	return ErrNoSelectableAccount
}

// ResolveEffectiveLine 计算账号在给定 allowedRoutes 约束下的实际执行线路：
//   - 非 chatgpt 渠道返回其原渠道/线路；
//   - chatgpt 渠道：先检查显式 Fields["line"]（"web" 返回 "web"，"codex" 返回 "codex"）；
//   - 若密钥仅授权 Codex（!allowWeb && allowCodex，且已排除显式 "web"），直接返回 "codex"，绝不静默落入 "web"；
//   - 否则若账号为 Codex（acc.IsCodex || SourceType == "codex"）且允许 "codex" 返回 "codex"，其余返回 "web"。
func ResolveEffectiveLine(acc AccountSnapshot, allowedRoutes []string) string {
	ch := ChannelIDOf(acc.SourceType, acc.ChannelID)
	if ch != "chatgpt" {
		return ch
	}
	if acc.Fields != nil {
		switch strings.ToLower(strings.TrimSpace(asString(acc.Fields["line"]))) {
		case "web":
			return "web"
		case "codex":
			return "codex"
		}
	}
	allowWeb, allowCodex := resolveAllowedRouteFlags(allowedRoutes)
	if !allowWeb && allowCodex {
		return "codex"
	}
	isCodex := acc.IsCodex || strings.EqualFold(strings.TrimSpace(acc.SourceType), "codex") || asBool(acc.Fields["is_codex"])
	if isCodex && allowCodex {
		return "codex"
	}
	return "web"
}

func resolveAllowedRouteFlags(allowedRoutes []string) (allowWeb, allowCodex bool) {
	if len(allowedRoutes) == 0 {
		return true, true
	}
	for _, raw := range allowedRoutes {
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "web":
			allowWeb = true
		case "codex":
			allowCodex = true
		}
	}
	return allowWeb, allowCodex
}

// accountRequiresUploadCheck 在双轨冷却语义下判定给定候选账号是否需要检查 UploadCooldownUntil：
// 对于编辑/上传请求，若 ChatGPT 候选账号实际走 codex 线路（内嵌参考图不走网页上传），豁免上传冷却；
// 走 web 线路时照常检查上传冷却。
func accountRequiresUploadCheck(account AccountSnapshot, filter Filter, requireUpload bool) bool {
	if !requireUpload {
		return false
	}
	if ChannelIDOf(account.SourceType, account.ChannelID) != "chatgpt" {
		return true
	}
	line := strings.ToLower(strings.TrimSpace(filter.LineID))
	var effectiveLine string
	switch line {
	case "codex", "web":
		effectiveLine = line
	default:
		effectiveLine = ResolveEffectiveLine(account, filter.AllowedRoutes)
	}
	return effectiveLine != "codex"
}

// IsFreshKnownZero 报告账号在给定时刻是否已新鲜确认已知零余额（!ImageQuotaUnknown && Quota <= 0 && IsFresh）。
func (p *Pool) IsFreshKnownZero(account AccountSnapshot, now time.Time) bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	freshness := p.freshness
	p.mu.Unlock()
	return !account.ImageQuotaUnknown && account.Quota <= 0 && IsFresh(account.LastRemoteChecked, now, freshness)
}

func (p *Pool) isFreshKnownZeroLocked(account AccountSnapshot, now time.Time) bool {
	return !account.ImageQuotaUnknown && account.Quota <= 0 && IsFresh(account.LastRemoteChecked, now, p.freshness)
}

func filterRequiresUpload(filter Filter) bool {
	if filter.RequireUpload {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(filter.Operation)) {
	case OperationEdit, OperationUpload:
		return true
	default:
		return false
	}
}

func normalizeFilter(filter Filter) Filter {
	mode := SelectMode(strings.ToLower(strings.TrimSpace(string(filter.Mode))))
	switch mode {
	case SelectModeText:
		filter.Mode = SelectModeText
		filter.RequireSlot = false
	default:
		filter.Mode = SelectModeImage
		filter.RequireSlot = true
	}
	return filter
}

func selectableFor(account AccountSnapshot, filter Filter) bool {
	if filter.Mode == SelectModeText {
		return TextSelectable(account)
	}
	return ImageSelectable(account)
}

func allowAvailability(kind Availability, opts SelectOptions) bool {
	if kind == AvailabilityUnavailable {
		return false
	}
	switch opts.Prefer {
	case AvailabilityCurrent:
		return kind == AvailabilityCurrent
	case AvailabilityUnconfirmed:
		return kind == AvailabilityUnconfirmed || kind == AvailabilityCurrent
	case AvailabilityEstimated:
		return true
	}
	if kind == AvailabilityUnconfirmed && !opts.AllowUnconfirmed && opts.Prefer != "" {
		return false
	}
	return true
}

func matchesFilter(account AccountSnapshot, filter Filter) bool {
	explicit := strings.TrimSpace(filter.SourceType) != "" || strings.TrimSpace(filter.ChannelID) != ""
	if !explicit && IsBypassSourceType(account.SourceType, account.ChannelID) {
		return false
	}
	if source := strings.TrimSpace(filter.SourceType); source != "" && account.SourceType != NormalizeSourceType(source) {
		return false
	}
	if !MatchesChannel(account.SourceType, account.ChannelID, filter.ChannelID) {
		return false
	}
	line := strings.ToLower(strings.TrimSpace(filter.LineID))
	if line != "" && !MatchesLine(account, filter.ChannelID, line) {
		return false
	}
	if !matchesAllowedRoutes(account, filter.ChannelID, line, filter.AllowedRoutes) {
		return false
	}
	if plan := strings.TrimSpace(filter.PlanType); plan != "" && !equalFold(account.PlanType, plan) {
		return false
	}
	return true
}

// matchesAllowedRoutes 在 ChatGPT 渠道且 LineID 为空或 "auto" 时按 AllowedRoutes 过滤候选账号。
func matchesAllowedRoutes(account AccountSnapshot, channelID, lineID string, allowedRoutes []string) bool {
	if len(allowedRoutes) == 0 {
		return true
	}
	ch := strings.ToLower(strings.TrimSpace(channelID))
	if ch == "" {
		ch = ChannelIDOf(account.SourceType, account.ChannelID)
	}
	if ch != "chatgpt" || (lineID != "" && lineID != "auto") {
		return true
	}
	allowWeb, allowCodex := resolveAllowedRouteFlags(allowedRoutes)
	if !allowWeb && !allowCodex {
		return false
	}
	if allowWeb && allowCodex {
		return true
	}
	explicitLine := strings.ToLower(strings.TrimSpace(mapString(account.Fields, "line")))
	if allowCodex && !allowWeb {
		if explicitLine == "web" {
			return false
		}
		if explicitLine == "codex" || explicitLine == "both" || explicitLine == "all" || explicitLine == "auto" {
			return true
		}
		source := strings.ToLower(strings.TrimSpace(account.SourceType))
		return account.IsCodex || asBool(account.Fields["is_codex"]) || source == "codex" || source == "chatgpt"
	}
	// 仅限 web：排除显式固定 line=="codex" 的账号，其余正常 ChatGPT 账号均可选。
	return explicitLine != "codex"
}

// MatchesLine 在号池锁内原子判定账号是否获准在目标渠道的专属线路（如 ChatGPT web vs codex）上执行，杜绝跨线路借号竞态。
func MatchesLine(account AccountSnapshot, channelID, lineID string) bool {
	ch := strings.ToLower(strings.TrimSpace(channelID))
	if ch == "" {
		ch = ChannelIDOf(account.SourceType, account.ChannelID)
	}
	line := strings.ToLower(strings.TrimSpace(lineID))
	if ch != "chatgpt" || line == "" || line == "auto" {
		return true
	}
	if account.Fields != nil {
		if explicitLine := strings.ToLower(strings.TrimSpace(asString(account.Fields["line"]))); explicitLine != "" {
			if explicitLine == "both" || explicitLine == "all" || explicitLine == "auto" {
				return true
			}
			return explicitLine == line
		}
	}
	source := strings.ToLower(strings.TrimSpace(account.SourceType))
	switch line {
	case "codex":
		return account.IsCodex || asBool(account.Fields["is_codex"]) || source == "codex" || source == "chatgpt"
	case "web":
		return source == "web" || source == "chatgpt" || source == "codex" || account.IsCodex || asBool(account.Fields["is_codex"])
	default:
		return false
	}
}

func excludedSet(ids []string) map[string]bool {
	out := map[string]bool{}
	for _, id := range ids {
		if text := strings.TrimSpace(id); text != "" {
			out[text] = true
		}
	}
	return out
}

func equalFold(left, right string) bool {
	return strings.EqualFold(strings.TrimSpace(left), strings.TrimSpace(right))
}

func defaultID() string {
	return fmt.Sprintf("%d", time.Now().UTC().UnixNano())
}
