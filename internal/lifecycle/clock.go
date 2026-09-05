package lifecycle

import (
	"sync"
	"time"
)

// Clock 是生命周期 runtime 的可注入时钟源。Job.Run 每次触发时收到
// Clock.Now() 的当前时间，用于计算 retention cutoff、判断到期等；
// 生产使用 RealClock，离线测试使用 StaticClock 手动推进时间。
type Clock interface {
	Now() time.Time
}

// RealClock 返回真实当前时间（UTC）。
type RealClock struct{}

// Now 返回 time.Now().UTC()。
func (RealClock) Now() time.Time { return time.Now().UTC() }

// StaticClock 是可在测试中手动推进/设置的固定时钟。所有读写在内部锁下进行，
// 可被并发 Job goroutine 安全读取。
type StaticClock struct {
	mu  sync.Mutex
	now time.Time
}

// NewStaticClock 构造一个从 start 开始的静态时钟；start 为零值时使用当前 UTC 时间。
func NewStaticClock(start time.Time) *StaticClock {
	if start.IsZero() {
		start = time.Now().UTC()
	}
	return &StaticClock{now: start}
}

// Now 返回当前固定时间。
func (c *StaticClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// Advance 把固定时间推进 d。
func (c *StaticClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// Set 把固定时间设置为 t。
func (c *StaticClock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
}
