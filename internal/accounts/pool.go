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

func (p *Pool) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	p.cond.Broadcast()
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
