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
	ErrQuotaExhausted      = errors.New("quota exhausted")
	ErrReservationNotFound = errors.New("reservation not found")
	ErrPoolClosed          = errors.New("account pool closed")
)

const (
	SelectModeText  SelectMode = "text"
	SelectModeImage SelectMode = "image"
)

type SelectMode string

type Filter struct {
	SourceType  string
	ChannelID   string
	PlanType    string
	ExcludeIDs  []string
	RequireSlot bool
	Mode        SelectMode
}

type SelectOptions struct {
	Filter           Filter
	Wait             bool
	WaitEvery        time.Duration
	MaxWait          time.Duration
	Prefer           Availability
	AllowUnconfirmed bool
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
	Freshness   time.Duration
	Concurrency int
	Now         func() time.Time
	NewID       func() string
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

	// appliedGeneration 是最后一次成功 Reconcile 的 durable accounts 域 generation。
	// 与 state.WriterOwner 的 owner snapshot generation 是两套独立计数，不混用。
	appliedGeneration uint64
	// unavailableErr 非 nil 时 pool 整体 fail-closed：不再选择账号，禁止继续使用
	// 旧的（可能包含已删除凭据的）快照。通过 repository read-back + 同 generation
	// 重试 Reconcile 恢复；恢复失败则保持 unavailable。
	unavailableErr error
	// tombstones 是 durable 存储已删除、但仍有 in-flight 的账号 identity 集合：
	// 不再参与新 selection，允许现有 attempt 完成和 release，最后一次 release 清理。
	tombstones map[string]struct{}
}

func NewPool(repo Repository, cfg PoolConfig) *Pool {
	if repo == nil {
		repo = NewMemoryRepository()
	}
	pool := &Pool{
		repo:        repo,
		freshness:   FreshnessWindow(cfg.Freshness),
		concurrency: cfg.Concurrency,
		now:         cfg.Now,
		newID:       cfg.NewID,
		leases:      map[uint64]string{},
		inflight:    map[string]int{},
		tombstones:  map[string]struct{}{},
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
	// MaxWait 用真实时钟，freshness 仍走注入 now()，避免测试冻结时钟把等待卡死。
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
			if selectable := p.selectableLocked(opts.Filter); len(selectable) == 0 {
				return Reservation{}, p.selectionErrorLocked(opts.Filter)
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
	// tombstone 账号最后一次 release 后从仓库清理，允许现有 attempt 完成并结束。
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
	return p.repo.Apply(res.AccountID, func(account AccountSnapshot) AccountSnapshot {
		return ApplyTransition(account, outcome.Transition, p.now())
	})
}

// ApplyProbeResult 直接把探活结果应用到号池内存（无 reservation），供 ProbeRefresher
// 在 Durable 为 nil（内存后端）或无需落盘时使用。identity 是 opaque account identity
// （token:/cookie: SHA-256 前缀）。返回账号是否存在于池中。
func (p *Pool) ApplyProbeResult(identity string, transition Transition) bool {
	if identity == "" {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	account, ok := p.repo.Get(identity)
	if !ok {
		return false
	}
	p.repo.Put(ApplyTransition(account, transition, p.now()))
	return true
}

func (p *Pool) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	p.cond.Broadcast()
}

// AppliedGeneration 返回最后一次成功 Reconcile 的 durable accounts 域 generation。
func (p *Pool) AppliedGeneration() uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.appliedGeneration
}

// UnavailableErr 返回 pool 的 fail-closed 错误（nil 表示可用）。
func (p *Pool) UnavailableErr() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.unavailableErr
}

// MarkUnavailable 使 pool 整体 fail-closed：不再选择账号，禁止继续使用旧的、
// 可能包含已删除凭据的 snapshot。由 durable 写成功后 reconcile 失败时调用；
// 通过 repository read-back + 同 generation 重试 Reconcile 恢复。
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

// Reconcile 用 durable read-back 的账号列表原地同步内存号池（不替换 pool 指针）：
//   - 新账号插入并可参与选择；启用账号恢复可选资格（按新 raw 的 status/quota 重建）。
//   - 已存在账号保留当前 in-flight/reservation/runtime outcome，只更新 durable 配置字段。
//   - durable 已删除账号：in-flight=0 立即移除；否则保留 runtime slot 并标 tombstone，
//     禁止新 selection，最后一次 Release/ApplyOutcome 后清理。
//   - generation 落后于 appliedGeneration 时拒绝 stale apply；同 generation 允许
//     幂等重放（committed-but-degraded 后的 read-back 重试路径）。
//
// 锁序固定为 accounts transaction mutex → config writeMu → storage read-back → 本方法
// （pool 锁）。AttemptRunner/Select 不反向持有 repository mutex，不会死锁。
func (p *Pool) Reconcile(ctx context.Context, items []map[string]any, generation uint64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	// unavailableErr 只影响 Select（fail-closed 不使用旧快照）；Reconcile 是恢复路径，
	// 允许用 repository read-back + 同 generation 重试。成功后清除 unavailableErr。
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
	// 已从 durable 删除的账号：in-flight=0 立即移除，否则 tombstone（不再新选）。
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
	// 新/更新条目：保留 in-flight 与 runtime outcome（通过 mergeReconciledSnapshot），
	// 只更新 durable 配置字段；tombstone 账号不得以旧 identity 重新出现。
	// 按 durable items 输入顺序插入（不能用 next map 迭代——Go map 顺序随机，
	// 会让 MemoryRepository 的插入顺序非确定，进而破坏 Select 轮询的确定性）。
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

// mergeReconciledSnapshot 合并 durable 配置字段与既有 runtime outcome：
//   - status/quota/image_quota_unknown 只有在 durable 显式变化时才采纳 durable
//     （管理端禁用/额度调整生效），否则保留既有 runtime 状态（429/额度触发的限流等
//     未持久化 transition 不因无关的 bind/delete 丢失）。
//   - LastRemoteChecked 取两者中更新的值。
//   - Fields 以 durable raw 为准，同时保留既有 runtime-only 键
//     （last_remote_check_event/result）。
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
	if prev.Fields != nil {
		if merged.Fields == nil {
			merged.Fields = map[string]any{}
		}
		for key, value := range prev.Fields {
			if _, present := merged.Fields[key]; !present {
				merged.Fields[key] = value
			}
		}
	}
	return merged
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

func (p *Pool) selectableLocked(filter Filter) []AccountSnapshot {
	filter = normalizeFilter(filter)
	out := make([]AccountSnapshot, 0)
	for _, account := range p.snapshotsLocked(filter, true) {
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
	for _, account := range p.selectableLocked(filter) {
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

func (p *Pool) selectionErrorLocked(filter Filter) error {
	filter = normalizeFilter(filter)
	matched := 0
	limited := 0
	excluded := excludedSet(filter.ExcludeIDs)
	for _, account := range p.repo.List() {
		if _, tomb := p.tombstones[account.Identity()]; tomb {
			continue
		}
		if !matchesFilter(account, filter) || excluded[account.Identity()] {
			continue
		}
		matched++
		if IsLimitedStatus(account.Status) {
			limited++
		}
	}
	if filter.Mode == SelectModeImage && matched > 0 && limited == matched {
		return ErrQuotaExhausted
	}
	return ErrNoSelectableAccount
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
	if plan := strings.TrimSpace(filter.PlanType); plan != "" && !equalFold(account.PlanType, plan) {
		return false
	}
	return true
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
