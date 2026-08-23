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
	failCount int
	openUntil time.Time
	openedAt  time.Time
	halfOpen  bool
	probeHeld bool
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
	c.mu.Lock()
	defer c.mu.Unlock()
	snap := c.snapshotLocked(channel, resource, c.now())
	if snap.State == StateOpen {
		return false
	}
	if snap.State != StateHalfOpen {
		return true
	}
	state := c.stateLocked(channel, resource)
	if state.probeHeld {
		return false
	}
	state.probeHeld = true
	return true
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
	return c.snapshotLocked(channel, resource, c.now())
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
		opened = true
	}
	out := c.snapshotLocked(channel, resource, now)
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
