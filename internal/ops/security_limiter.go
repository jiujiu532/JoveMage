package ops

import (
	"strings"
	"sync"
	"time"
)

const (
	// DefaultSecurityEventWindow 是未认证安全事件去重折叠的默认滑动时间窗口（60 秒）。
	DefaultSecurityEventWindow = 60 * time.Second
	// DefaultSecurityEventMaxSources 是内存中跟踪的 (source_ip, action) 键上限，满时淘汰最旧条目防 OOM。
	DefaultSecurityEventMaxSources = 1024
)

// SecurityEventLimiterOptions 配置未认证安全事件限流器参数。
type SecurityEventLimiterOptions struct {
	Window     time.Duration
	MaxSources int
	Now        func() time.Time
}

// SecurityEventDecision 描述单次未认证安全事件是否应立即落库以及此前窗口内折叠计数。
type SecurityEventDecision struct {
	Allow           bool
	SuppressedCount int
	WindowSeconds   int
}

type securityEventKey struct {
	sourceIP string
	action   string
}

type securityEventBucket struct {
	windowStart time.Time
	lastSeen    time.Time
	suppressed  int
}

// SecurityEventLimiter 控制未认证安全事件（如登录失败、登录限流）向管理操作审计表落库的速率：
//   - 按 (source_ip, action) 维护 60s 滑动窗口，首条立即放行落库，窗口内重复失败仅在内存累加 suppressed_count；
//   - 严格限制总条目数 <= MaxSources（默认 1024），满时优先回收过期条目，仍满则淘汰最旧条目防内存泄漏；
//   - 与 auth.SessionManager 既有登录限流完全解耦，绝不干扰登录限流策略或 Retry-After 响应。
type SecurityEventLimiter struct {
	mu         sync.Mutex
	window     time.Duration
	maxSources int
	now        func() time.Time
	entries    map[securityEventKey]*securityEventBucket
	order      []securityEventKey
}

// NewSecurityEventLimiter 构造有界未认证安全事件限流器。
func NewSecurityEventLimiter(opts SecurityEventLimiterOptions) *SecurityEventLimiter {
	window := opts.Window
	if window <= 0 {
		window = DefaultSecurityEventWindow
	}
	maxSources := opts.MaxSources
	if maxSources <= 0 {
		maxSources = DefaultSecurityEventMaxSources
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &SecurityEventLimiter{
		window:     window,
		maxSources: maxSources,
		now:        nowFn,
		entries:    make(map[securityEventKey]*securityEventBucket),
	}
}

// Allow 判定 (sourceIP, action) 当前是否应写入一条新的安全事件审计记录：
//   - 首次出现或距上次窗口起点已满 Window：放行写入，并返回上一个窗口内折叠的 suppressed_count；
//   - 仍在当前窗口内：拒绝重复落库并在内存累加 suppressed_count。
func (l *SecurityEventLimiter) Allow(sourceIP, action string) SecurityEventDecision {
	if l == nil {
		return SecurityEventDecision{Allow: true}
	}
	key := securityEventKey{
		sourceIP: strings.TrimSpace(sourceIP),
		action:   strings.ToLower(strings.TrimSpace(action)),
	}
	now := l.now().UTC()
	windowSecs := int(l.window.Seconds())
	if windowSecs <= 0 {
		windowSecs = 1
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	if bucket, exists := l.entries[key]; exists && bucket != nil {
		if now.Sub(bucket.windowStart) < l.window {
			bucket.suppressed++
			bucket.lastSeen = now
			return SecurityEventDecision{
				Allow:           false,
				SuppressedCount: bucket.suppressed,
				WindowSeconds:   windowSecs,
			}
		}
		prevSuppressed := bucket.suppressed
		bucket.windowStart = now
		bucket.lastSeen = now
		bucket.suppressed = 0
		l.moveToBackLocked(key)
		return SecurityEventDecision{
			Allow:           true,
			SuppressedCount: prevSuppressed,
			WindowSeconds:   windowSecs,
		}
	}

	// 新来源键入表前检查有界上限：先回收已过窗条目，仍满则淘汰最旧条目并置零废弃槽位防内存与字符串引用滞留。
	if len(l.entries) >= l.maxSources {
		l.evictExpiredLocked(now)
	}
	evicted := 0
	for len(l.entries) >= l.maxSources && evicted < len(l.order) {
		oldest := l.order[evicted]
		delete(l.entries, oldest)
		evicted++
	}
	if evicted > 0 {
		remaining := copy(l.order, l.order[evicted:])
		for i := remaining; i < len(l.order); i++ {
			l.order[i] = securityEventKey{}
		}
		l.order = l.order[:remaining]
	}

	l.entries[key] = &securityEventBucket{
		windowStart: now,
		lastSeen:    now,
		suppressed:  0,
	}
	l.order = append(l.order, key)
	return SecurityEventDecision{
		Allow:           true,
		SuppressedCount: 0,
		WindowSeconds:   windowSecs,
	}
}

// SuppressedCount 返回指定 (sourceIP, action) 当前窗口内已折叠的重复次数（只读观测/测试用）。
func (l *SecurityEventLimiter) SuppressedCount(sourceIP, action string) int {
	if l == nil {
		return 0
	}
	key := securityEventKey{
		sourceIP: strings.TrimSpace(sourceIP),
		action:   strings.ToLower(strings.TrimSpace(action)),
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if bucket, ok := l.entries[key]; ok && bucket != nil {
		return bucket.suppressed
	}
	return 0
}

// Size 返回当前内存中跟踪的来源键数量（恒 <= MaxSources）。
func (l *SecurityEventLimiter) Size() int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.entries)
}

func (l *SecurityEventLimiter) evictExpiredLocked(now time.Time) {
	if len(l.order) == 0 {
		return
	}
	origLen := len(l.order)
	kept := l.order[:0]
	for _, k := range l.order {
		b, ok := l.entries[k]
		if !ok || b == nil {
			continue
		}
		if now.Sub(b.windowStart) >= l.window {
			delete(l.entries, k)
			continue
		}
		kept = append(kept, k)
	}
	// 将收缩后的尾部废弃槽位置零，避免底层数组长期持有已淘汰的字符串引用。
	for i := len(kept); i < origLen; i++ {
		l.order[i] = securityEventKey{}
	}
	l.order = kept
}

func (l *SecurityEventLimiter) moveToBackLocked(key securityEventKey) {
	for i, k := range l.order {
		if k == key {
			copy(l.order[i:], l.order[i+1:])
			l.order[len(l.order)-1] = key
			return
		}
	}
	l.order = append(l.order, key)
}
