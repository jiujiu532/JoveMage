package proxy

import (
	"context"
	"errors"
	"sync"
	"time"
)

var (
	ErrLeaseClosed     = errors.New("proxy lease manager closed")
	ErrLeaseTimeout    = errors.New("proxy lease timeout")
	ErrNoProxyNode     = errors.New("no selectable proxy node")
	ErrAcquireCanceled = errors.New("proxy lease canceled")
)

type AcquireOptions struct {
	Resolve   ResolveOptions
	Isolation Isolation
	WaitEvery time.Duration
}

type Lease struct {
	ID      uint64
	WaitMS  int
	Profile RuntimeProfile
	done    *sync.Once
	release func()
}

func (l *Lease) Release() {
	if l == nil || l.done == nil {
		return
	}
	l.done.Do(func() {
		if l.release != nil {
			l.release()
		}
	})
}

type leaseRecord struct {
	key string
}

// LeaseManager 按 egress key / node image concurrency 预留槽位。
// Acquire 等待并尊重 cancel/timeout；Release 幂等；panic 路径可用 defer Release。
type LeaseManager struct {
	mu       sync.Mutex
	cond     *sync.Cond
	resolver *Resolver
	inflight map[string]int
	leases   map[uint64]leaseRecord
	nextID   uint64
	closed   bool
	now      func() time.Time
}

func NewLeaseManager(resolver *Resolver, now func() time.Time) *LeaseManager {
	if resolver == nil {
		resolver = NewResolver(nil, nil)
	}
	if now == nil {
		now = time.Now
	}
	m := &LeaseManager{
		resolver: resolver,
		inflight: map[string]int{},
		leases:   map[uint64]leaseRecord{},
		now:      now,
	}
	m.cond = sync.NewCond(&m.mu)
	return m
}

func (m *LeaseManager) Acquire(ctx context.Context, opts AcquireOptions) (*Lease, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	waitEvery := opts.WaitEvery
	if waitEvery <= 0 {
		waitEvery = 20 * time.Millisecond
	}
	if opts.Resolve.Isolation == (Isolation{}) {
		opts.Resolve.Isolation = opts.Isolation
	}
	started := m.now()

	stopWait := make(chan struct{})
	var once sync.Once
	wake := func() { once.Do(func() { close(stopWait) }) }
	go func() {
		select {
		case <-ctx.Done():
			m.mu.Lock()
			m.cond.Broadcast()
			m.mu.Unlock()
			wake()
		case <-stopWait:
		}
	}()
	defer wake()

	m.mu.Lock()
	defer m.mu.Unlock()
	for {
		if m.closed {
			return nil, ErrLeaseClosed
		}
		if err := ctx.Err(); err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				return nil, ErrLeaseTimeout
			}
			if errors.Is(err, context.Canceled) {
				return nil, ErrAcquireCanceled
			}
			return nil, err
		}

		resolve := opts.Resolve
		resolve.Inflight = cloneIntMap(m.inflight)
		profile := m.resolver.Resolve(resolve)
		limit := profile.ImageConcurrencyLimit
		key := stringsTrim(profile.EgressKey)
		if key == "" {
			key = EgressKeyForProxy(profile.ProxyURL)
		}
		if profile.Busy {
			m.waitLocked(waitEvery)
			continue
		}
		if profile.UnresolvedTerminal() {
			return nil, ErrNoProxyNode
		}
		if err := profile.ValidateEgress(); err != nil {
			return nil, ErrNoProxyNode
		}
		if limit <= 0 || profile.ProxyURL == "" {
			waitMS := elapsedMS(started, m.now())
			out := profile.Clone()
			out.ImageEgressWaitMS = waitMS
			return &Lease{Profile: out, WaitMS: waitMS, done: &sync.Once{}}, nil
		}
		if m.inflight[key] < limit {
			m.inflight[key]++
			m.nextID++
			id := m.nextID
			m.leases[id] = leaseRecord{key: key}
			waitMS := elapsedMS(started, m.now())
			out := profile.Clone()
			out.ImageEgressReserved = true
			out.ImageEgressWaitMS = waitMS
			return &Lease{
				ID:      id,
				WaitMS:  waitMS,
				Profile: out,
				done:    &sync.Once{},
				release: func() { m.releaseID(id) },
			}, nil
		}
		m.waitLocked(waitEvery)
	}
}

func (m *LeaseManager) InFlight(key string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.inflight[stringsTrim(key)]
}

func (m *LeaseManager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	m.cond.Broadcast()
}

func (m *LeaseManager) releaseID(id uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.leases[id]
	if !ok {
		return
	}
	delete(m.leases, id)
	current := m.inflight[rec.key]
	if current <= 1 {
		delete(m.inflight, rec.key)
	} else {
		m.inflight[rec.key] = current - 1
	}
	m.cond.Broadcast()
}

func (m *LeaseManager) waitLocked(every time.Duration) {
	timer := time.AfterFunc(every, func() {
		m.mu.Lock()
		m.cond.Broadcast()
		m.mu.Unlock()
	})
	m.cond.Wait()
	timer.Stop()
}

func elapsedMS(started, now time.Time) int {
	waitMS := int(now.Sub(started) / time.Millisecond)
	if waitMS < 0 {
		return 0
	}
	return waitMS
}

func cloneIntMap(in map[string]int) map[string]int {
	if len(in) == 0 {
		return map[string]int{}
	}
	out := make(map[string]int, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}
