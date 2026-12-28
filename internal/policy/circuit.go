package policy

import (
	"strings"
	"sync"
	"time"
)

const (
	StateClosed   = "closed"
	StateOpen     = "open"
	StateHalfOpen = "half_open"

	DefaultFailureThreshold = 5
	DefaultCooldown         = 5 * time.Minute
)

type CircuitConfig struct {
	FailureThreshold int
	Cooldown         time.Duration
	Now              func() time.Time
}

type CircuitSnapshot struct {
	Channel   string
	Resource  string
	State     string
	Open      bool
	FailCount int
	Until     time.Time
	Threshold int
	Cooldown  time.Duration
	OpenedNow bool
	ProbeHeld bool
}

type circuitState struct {
	failCount  int
	openUntil  time.Time
	openedAt   time.Time
	halfOpen   bool
	probeHeld  bool
	generation uint64
}

// CircuitPermit 携带本次放行时的熔断器世代，用于避免「熔断前已发出的慢请求在熔断开启后才返回」
// 时错误清除熔断状态或释放属于半开探针的占用权。
type CircuitPermit struct {
	channel    string
	resource   string
	generation uint64
	halfOpen   bool
	valid      bool
}

// HalfOpen 报告该放行凭据是否为半开恢复探针。
func (p CircuitPermit) HalfOpen() bool {
	return p.valid && p.halfOpen
}

// CircuitBreaker 按 channel/resource 隔离的进程内熔断器。
// 冷却后进入 half-open，Allow 只放行一个探针；成功清零关闭，探针失败立即 reopen。
// 客户端取消应调用 ReleaseProbe，释放探针但不改 failCount。
// 状态只存在内存：不写账号、不写号池、不落盘。
type CircuitBreaker struct {
	mu        sync.Mutex
	threshold int
	cooldown  time.Duration
	now       func() time.Time
	states    map[resourceKey]*circuitState
}

func NewCircuitBreaker(cfg CircuitConfig) *CircuitBreaker {
	threshold := cfg.FailureThreshold
	if threshold < 1 {
		threshold = DefaultFailureThreshold
	}
	cooldown := cfg.Cooldown
	if cooldown <= 0 {
		cooldown = DefaultCooldown
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &CircuitBreaker{
		threshold: threshold,
		cooldown:  cooldown,
		now:       now,
		states:    map[resourceKey]*circuitState{},
	}
}

func (c *CircuitBreaker) Allow(channel, resource string) bool {
	_, ok := c.AllowWithPermit(channel, resource)
	return ok
}

// AllowWithPermit 在放行时返回携带当前世代的 CircuitPermit。
func (c *CircuitBreaker) AllowWithPermit(channel, resource string) (CircuitPermit, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	snap := c.snapshotLocked(channel, resource, c.now())
	if snap.State == StateOpen {
		return CircuitPermit{}, false
	}
	state := c.stateLocked(channel, resource)
	if snap.State != StateHalfOpen {
		return CircuitPermit{
			channel:    channel,
			resource:   resource,
			generation: state.generation,
			halfOpen:   false,
			valid:      true,
		}, true
	}
	if state.probeHeld {
		return CircuitPermit{}, false
	}
	state.probeHeld = true
	return CircuitPermit{
		channel:    channel,
		resource:   resource,
		generation: state.generation,
		halfOpen:   true,
		valid:      true,
	}, true
}

func (c *CircuitBreaker) Status(channel, resource string) CircuitSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.snapshotLocked(channel, resource, c.now())
}

func (c *CircuitBreaker) RecordSuccess(channel, resource string) CircuitSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	state := c.stateLocked(channel, resource)
	state.failCount = 0
	state.openUntil = time.Time{}
	state.openedAt = time.Time{}
	state.halfOpen = false
	state.probeHeld = false
	state.generation++
	return c.snapshotLocked(channel, resource, c.now())
}

// RecordSuccessWithPermit 仅允许与当前熔断器世代匹配的请求（或半开探针本身）记录成功并关闭熔断；
// 若熔断器已因后续失败进入新一世代的 Open/HalfOpen，旧世代慢请求的迟到成功会被安全忽略，不会误清熔断。
func (c *CircuitBreaker) RecordSuccessWithPermit(permit CircuitPermit) CircuitSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if !permit.valid {
		return c.snapshotLocked(permit.channel, permit.resource, now)
	}
	snap := c.snapshotLocked(permit.channel, permit.resource, now)
	state := c.stateLocked(permit.channel, permit.resource)
	if snap.State == StateOpen || state.generation != permit.generation {
		return snap
	}
	if snap.State == StateHalfOpen && !permit.halfOpen {
		return snap
	}
	state.failCount = 0
	state.openUntil = time.Time{}
	state.openedAt = time.Time{}
	state.halfOpen = false
	state.probeHeld = false
	state.generation++
	return c.snapshotLocked(permit.channel, permit.resource, now)
}

func (c *CircuitBreaker) RecordFailure(channel, resource string) CircuitSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	snap := c.snapshotLocked(channel, resource, now)
	state := c.stateLocked(channel, resource)
	state.failCount++
	if snap.State == StateOpen {
		return c.snapshotLocked(channel, resource, now)
	}
	if snap.State == StateHalfOpen {
		state.halfOpen = false
		state.probeHeld = false
		state.openUntil = now.Add(c.cooldown)
		state.openedAt = now
		state.generation++
		out := c.snapshotLocked(channel, resource, now)
		out.OpenedNow = true
		return out
	}
	opened := false
	if state.failCount >= c.threshold {
		state.openUntil = now.Add(c.cooldown)
		state.openedAt = now
		state.halfOpen = false
		state.probeHeld = false
		state.generation++
		opened = true
	}
	out := c.snapshotLocked(channel, resource, now)
	out.OpenedNow = opened
	return out
}

// RecordFailureWithPermit 仅允许与当前熔断器世代匹配的请求（或当前世代的半开探针本身）计入失败；
// 若熔断器已进入新一世代（如旧世代慢请求在熔断开启或进入半开后才迟到失败），则安全忽略，
// 避免旧请求误打断新一世代的半开恢复探针或触发重复 reopen。
func (c *CircuitBreaker) RecordFailureWithPermit(permit CircuitPermit) CircuitSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if !permit.valid {
		return c.snapshotLocked(permit.channel, permit.resource, now)
	}
	snap := c.snapshotLocked(permit.channel, permit.resource, now)
	state := c.stateLocked(permit.channel, permit.resource)
	if state.generation != permit.generation {
		return snap
	}
	if snap.State == StateHalfOpen && !permit.halfOpen {
		return snap
	}
	state.failCount++
	if snap.State == StateOpen {
		return c.snapshotLocked(permit.channel, permit.resource, now)
	}
	if snap.State == StateHalfOpen {
		state.halfOpen = false
		state.probeHeld = false
		state.openUntil = now.Add(c.cooldown)
		state.openedAt = now
		state.generation++
		out := c.snapshotLocked(permit.channel, permit.resource, now)
		out.OpenedNow = true
		return out
	}
	opened := false
	if state.failCount >= c.threshold {
		state.openUntil = now.Add(c.cooldown)
		state.openedAt = now
		state.halfOpen = false
		state.probeHeld = false
		state.generation++
		opened = true
	}
	out := c.snapshotLocked(permit.channel, permit.resource, now)
	out.OpenedNow = opened
	return out
}

// ReleaseProbe 释放半开探针占用，不改 failCount / openUntil。
// 供客户端取消或尚未接线的 Runner 在 cancel 路径回收 probeHeld，避免永久占坑。
func (c *CircuitBreaker) ReleaseProbe(channel, resource string) CircuitSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	_ = c.snapshotLocked(channel, resource, now)
	state := c.stateLocked(channel, resource)
	state.probeHeld = false
	return c.snapshotLocked(channel, resource, now)
}

// ReleaseProbeWithPermit 仅当凭据就是当前世代的半开探针时才释放 probeHeld，避免旧慢请求误释放他人探针。
func (c *CircuitBreaker) ReleaseProbeWithPermit(permit CircuitPermit) CircuitSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	snap := c.snapshotLocked(permit.channel, permit.resource, now)
	if !permit.valid || !permit.halfOpen {
		return snap
	}
	state := c.stateLocked(permit.channel, permit.resource)
	if state.generation == permit.generation {
		state.probeHeld = false
	}
	return c.snapshotLocked(permit.channel, permit.resource, now)
}

func (c *CircuitBreaker) Reset(channel, resource string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if strings.TrimSpace(channel) == "" && strings.TrimSpace(resource) == "" {
		c.states = map[resourceKey]*circuitState{}
		return
	}
	delete(c.states, makeResourceKey(channel, resource))
}

func (c *CircuitBreaker) snapshotLocked(channel, resource string, now time.Time) CircuitSnapshot {
	state := c.stateLocked(channel, resource)
	openUntil := state.openUntil
	if !openUntil.IsZero() && now.Before(openUntil) {
		return CircuitSnapshot{
			Channel:   strings.TrimSpace(channel),
			Resource:  strings.TrimSpace(resource),
			State:     StateOpen,
			Open:      true,
			FailCount: state.failCount,
			Until:     openUntil,
			Threshold: c.threshold,
			Cooldown:  c.cooldown,
			ProbeHeld: state.probeHeld,
		}
	}
	if !openUntil.IsZero() && !now.Before(openUntil) {
		state.halfOpen = true
		state.openUntil = time.Time{}
		state.probeHeld = false
		state.generation++
	}
	name := StateClosed
	if state.halfOpen {
		name = StateHalfOpen
	}
	return CircuitSnapshot{
		Channel:   strings.TrimSpace(channel),
		Resource:  strings.TrimSpace(resource),
		State:     name,
		Open:      false,
		FailCount: state.failCount,
		Threshold: c.threshold,
		Cooldown:  c.cooldown,
		ProbeHeld: state.probeHeld,
	}
}

func (c *CircuitBreaker) stateLocked(channel, resource string) *circuitState {
	key := makeResourceKey(channel, resource)
	state := c.states[key]
	if state == nil {
		state = &circuitState{}
		c.states[key] = state
	}
	return state
}
