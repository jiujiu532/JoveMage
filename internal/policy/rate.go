package policy

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"
)

var (
	ErrRateBudgetTimeout = errors.New("rate budget timeout")
	ErrRateBudgetClosed  = errors.New("rate budget closed")
)

const DefaultRatePerSec = 5.0

type RateBudgetConfig struct {
	PerSec   float64
	Capacity float64
	Now      func() time.Time
}

type RateLease struct {
	Channel  string
	Resource string
	Kind     string
	done     *sync.Once
	release  func()
}

func (l RateLease) Release() {
	if l.done == nil {
		return
	}
	l.done.Do(func() {
		if l.release != nil {
			l.release()
		}
	})
}

type rateBucket struct {
	tokens    float64
	updatedAt time.Time
	rate      float64
	capacity  float64
	inUse     int
}

// RateBudget 按 channel/resource 隔离的进程内令牌预算。
// Acquire 尊重 context cancel/timeout；Close 立即唤醒 waiter；lease 可释放且不写账号。
type RateBudget struct {
	mu       sync.Mutex
	perSec   float64
	capacity float64
	now      func() time.Time
	buckets  map[resourceKey]*rateBucket
	closed   bool
	closeCh  chan struct{}
}

func NewRateBudget(cfg RateBudgetConfig) *RateBudget {
	perSec := cfg.PerSec
	if perSec <= 0 {
		perSec = DefaultRatePerSec
	}
	capacity := cfg.Capacity
	if capacity <= 0 {
		capacity = perSec
	}
	if capacity < 1 {
		capacity = 1
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &RateBudget{
		perSec:   perSec,
		capacity: capacity,
		now:      now,
		buckets:  map[resourceKey]*rateBucket{},
		closeCh:  make(chan struct{}),
	}
}

func (b *RateBudget) Acquire(ctx context.Context, channel, resource string) (RateLease, error) {
	if b == nil {
		return RateLease{}, ErrRateBudgetClosed
	}
	if ctx == nil {
		ctx = context.Background()
	}
	for {
		if lease, err, done := b.try(ctx, channel, resource); done {
			return lease, err
		}
		wait := b.nextWait(channel, resource)
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			err := ctx.Err()
			if errors.Is(err, context.DeadlineExceeded) {
				return RateLease{}, ErrRateBudgetTimeout
			}
			return RateLease{}, err
		case <-b.closedCh():
			timer.Stop()
			return RateLease{}, ErrRateBudgetClosed
		case <-timer.C:
		}
	}
}

func (b *RateBudget) TryAcquire(channel, resource string) (RateLease, bool) {
	lease, err, done := b.try(context.Background(), channel, resource)
	return lease, err == nil && done && lease.release != nil
}

func (b *RateBudget) try(ctx context.Context, channel, resource string) (RateLease, error, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return RateLease{}, ErrRateBudgetClosed, true
	}
	if err := ctx.Err(); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return RateLease{}, ErrRateBudgetTimeout, true
		}
		return RateLease{}, err, true
	}
	bucket := b.bucketLocked(channel, resource)
	b.refillLocked(bucket, b.now())
	if bucket.tokens < 1 {
		return RateLease{}, nil, false
	}
	return b.takeLocked(channel, resource, bucket), nil, true
}

func (b *RateBudget) InUse(channel, resource string) int {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	bucket := b.buckets[makeResourceKey(channel, resource)]
	if bucket == nil {
		return 0
	}
	return bucket.inUse
}

func (b *RateBudget) Close() {
	if b == nil {
		return
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	ch := b.closeCh
	b.mu.Unlock()
	close(ch)
}

func (b *RateBudget) closedCh() <-chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.closeCh
}

func (b *RateBudget) nextWait(channel, resource string) time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return time.Millisecond
	}
	bucket := b.bucketLocked(channel, resource)
	b.refillLocked(bucket, b.now())
	return b.waitDurationLocked(bucket)
}

func (b *RateBudget) takeLocked(channel, resource string, bucket *rateBucket) RateLease {
	bucket.tokens -= 1
	bucket.inUse++
	key := makeResourceKey(channel, resource)
	return RateLease{
		Channel:  strings.TrimSpace(channel),
		Resource: strings.TrimSpace(resource),
		Kind:     "token",
		done:     &sync.Once{},
		release:  func() { b.releaseToken(key) },
	}
}

func (b *RateBudget) releaseToken(key resourceKey) {
	b.mu.Lock()
	defer b.mu.Unlock()
	bucket := b.buckets[key]
	if bucket == nil {
		return
	}
	if bucket.inUse > 0 {
		bucket.inUse--
	}
}

func (b *RateBudget) bucketLocked(channel, resource string) *rateBucket {
	key := makeResourceKey(channel, resource)
	bucket := b.buckets[key]
	if bucket == nil {
		bucket = &rateBucket{
			tokens:    b.capacity,
			updatedAt: b.now(),
			rate:      b.perSec,
			capacity:  b.capacity,
		}
		b.buckets[key] = bucket
	}
	return bucket
}

func (b *RateBudget) refillLocked(bucket *rateBucket, now time.Time) {
	if bucket.updatedAt.IsZero() {
		bucket.updatedAt = now
		return
	}
	elapsed := now.Sub(bucket.updatedAt).Seconds()
	if elapsed <= 0 {
		return
	}
	tokens := bucket.tokens + elapsed*bucket.rate
	if tokens > bucket.capacity {
		tokens = bucket.capacity
	}
	bucket.tokens = tokens
	bucket.updatedAt = now
}

func (b *RateBudget) waitDurationLocked(bucket *rateBucket) time.Duration {
	need := 1 - bucket.tokens
	if need <= 0 {
		return time.Millisecond
	}
	rate := bucket.rate
	if rate <= 0 {
		rate = b.perSec
	}
	wait := time.Duration(need / rate * float64(time.Second))
	if wait < time.Millisecond {
		return time.Millisecond
	}
	return wait
}
