package policy

import (
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jiujiu532/jovemage/internal/observability"
)

// FeedbackKind 精确区分 5 类上游反馈，指导限流等待、人工验证暂停与重试禁令（R7 / AC7）。
type FeedbackKind string

const (
	// FeedbackNetworkTemporary ① 网络/传输临时故障（连接中断、上游 5xx、网关超时等）。
	FeedbackNetworkTemporary FeedbackKind = "network_temporary"
	// FeedbackQuotaExhausted ② 已确认额度耗尽（insufficient_quota）。
	FeedbackQuotaExhausted FeedbackKind = "insufficient_quota"
	// FeedbackRateLimited ③ 上游限流（rate_limit_exceeded），必须遵守等待时间。
	FeedbackRateLimited FeedbackKind = "rate_limit_exceeded"
	// FeedbackExplicitReject ④ 上游明确拒绝（内容安全拦截、参数非法、未授权能力），严禁重提。
	FeedbackExplicitReject FeedbackKind = "explicit_rejection"
	// FeedbackVerificationRequired ⑤ 要求人工验证/风控挑战（Turnstile/Arkose/403 challenge），
	// 严禁换号/换线路/换出口绕过，并将对应账号/能力置入暂停提示状态直至人工恢复。
	FeedbackVerificationRequired FeedbackKind = "verification_required"
)

const DefaultRateLimitWait = 30 * time.Second

// UpstreamFeedback 描述一次从上游或传输层观测到的分类反馈事件。
type UpstreamFeedback struct {
	Kind       FeedbackKind
	Channel    string
	AccountID  string        // 关联的不透明账号 Identity（空表示渠道/能力级反馈）
	Scope      string        // 能力/线路范围（如 "image"、"upload"、"edit"、"web"、"codex"；空表示整号/整渠道）
	StatusCode int           // 上游 HTTP 状态码（可选）
	Code       string        // 上游错误码（可选）
	RetryAfter time.Duration // 上游指示的等待时长（限流场景）
	Reason     string        // 诊断原因（内部强制经 RedactAuth 脱敏）
}

// RiskDecision 是风控保护层根据 5 类反馈生成的动作裁决。
type RiskDecision struct {
	Kind                 FeedbackKind
	HTTPStatus           int
	ErrorCode            string
	RetryAfter           time.Duration
	CooldownUntil        time.Time
	AllowAutoRetry       bool
	AllowRotateAccount   bool
	AllowSwitchLine      bool
	AllowSwitchEgress    bool
	PausedForManual      bool
	CountsCircuitFailure bool
	Reason               string
}

// GateStatus 描述某个 (Channel, AccountID, Scope) 当前在风控闸门中的通行状态。
type GateStatus struct {
	Allowed       bool
	Kind          FeedbackKind
	Paused        bool
	CooldownUntil time.Time
	RetryAfter    time.Duration
	Reason        string
	UpdatedAt     time.Time
}

type cooldownKey struct {
	channel   string
	accountID string
	scope     string
}

type cooldownEntry struct {
	kind          FeedbackKind
	paused        bool
	cooldownUntil time.Time
	cooldownSetAt time.Time
	pausedSetAt   time.Time
	reason        string
	updatedAt     time.Time
}

// CooldownConfig 配置风控冷却与人工验证暂停追踪器。
type CooldownConfig struct {
	DefaultRateLimitWait time.Duration
	Now                  func() time.Time
}

// CooldownTracker 管理限流等待冷却与待人工验证暂停状态（支持可控时钟注入）。
// 严格隔离不同渠道、账号与能力范围，并保证冷却与暂停状态单调不因迟到成功回退。
type CooldownTracker struct {
	mu          sync.Mutex
	defaultWait time.Duration
	now         func() time.Time
	entries     map[cooldownKey]*cooldownEntry
}

// NewCooldownTracker 创建风控冷却与验证暂停追踪器。
func NewCooldownTracker(cfg CooldownConfig) *CooldownTracker {
	wait := cfg.DefaultRateLimitWait
	if wait <= 0 {
		wait = DefaultRateLimitWait
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &CooldownTracker{
		defaultWait: wait,
		now:         nowFn,
		entries:     make(map[cooldownKey]*cooldownEntry),
	}
}

func (t *CooldownTracker) clockNow() time.Time {
	if t == nil || t.now == nil {
		return time.Now().UTC()
	}
	return t.now().UTC()
}

// Record 记录一笔上游反馈并返回严格遵守 R7 规则的裁决结果。
func (t *CooldownTracker) Record(fb UpstreamFeedback) RiskDecision {
	now := t.clockNow()
	safeReason := sanitizePolicyReason(fb.Reason)
	key := makeCooldownKey(fb.Channel, fb.AccountID, fb.Scope)

	switch fb.Kind {
	case FeedbackQuotaExhausted:
		if safeReason == "" {
			safeReason = "confirmed upstream quota exhausted"
		}
		return RiskDecision{
			Kind:                 FeedbackQuotaExhausted,
			HTTPStatus:           http.StatusTooManyRequests,
			ErrorCode:            "insufficient_quota",
			AllowAutoRetry:       false,
			AllowRotateAccount:   true,  // 允许号池选同渠道同线路的其他有额度账号
			AllowSwitchLine:      false, // R12：不跨线路重提
			AllowSwitchEgress:    false,
			PausedForManual:      false,
			CountsCircuitFailure: false,
			Reason:               safeReason,
		}

	case FeedbackRateLimited:
		wait := fb.RetryAfter
		if wait <= 0 {
			if t != nil && t.defaultWait > 0 {
				wait = t.defaultWait
			} else {
				wait = DefaultRateLimitWait
			}
		}
		until := now.Add(wait)
		if safeReason == "" {
			safeReason = "upstream rate limit exceeded; respect retry-after window"
		}
		if t != nil {
			t.mu.Lock()
			entry := t.entryLocked(key)
			// 单调不回退：若已有更晚的冷却截止时间则保持更晚值。
			if until.After(entry.cooldownUntil) {
				entry.cooldownUntil = until
			} else {
				until = entry.cooldownUntil
			}
			entry.cooldownSetAt = now
			if !entry.paused {
				entry.kind = FeedbackRateLimited
				entry.reason = safeReason
			}
			entry.updatedAt = now
			t.mu.Unlock()
		}
		return RiskDecision{
			Kind:                 FeedbackRateLimited,
			HTTPStatus:           http.StatusTooManyRequests,
			ErrorCode:            "rate_limit_exceeded",
			RetryAfter:           until.Sub(now),
			CooldownUntil:        until,
			AllowAutoRetry:       false,
			AllowRotateAccount:   false,
			AllowSwitchLine:      false,
			AllowSwitchEgress:    false,
			PausedForManual:      false,
			CountsCircuitFailure: false,
			Reason:               safeReason,
		}

	case FeedbackExplicitReject:
		status := fb.StatusCode
		if status < 400 || status >= 500 || status == http.StatusTooManyRequests {
			status = http.StatusBadRequest
		}
		if safeReason == "" {
			safeReason = "request explicitly rejected by upstream"
		}
		code := strings.TrimSpace(fb.Code)
		if code == "" {
			code = "request_rejected"
		}
		return RiskDecision{
			Kind:                 FeedbackExplicitReject,
			HTTPStatus:           status,
			ErrorCode:            code,
			AllowAutoRetry:       false,
			AllowRotateAccount:   false,
			AllowSwitchLine:      false,
			AllowSwitchEgress:    false,
			PausedForManual:      false,
			CountsCircuitFailure: false,
			Reason:               safeReason,
		}

	case FeedbackVerificationRequired:
		if safeReason == "" {
			safeReason = "upstream human verification required; paused until manual resolution"
		}
		if t != nil {
			t.mu.Lock()
			entry := t.entryLocked(key)
			entry.kind = FeedbackVerificationRequired
			entry.paused = true
			entry.pausedSetAt = now
			entry.reason = safeReason
			entry.updatedAt = now
			t.mu.Unlock()
		}
		status := fb.StatusCode
		if status != http.StatusForbidden && status != http.StatusServiceUnavailable {
			status = http.StatusForbidden
		}
		return RiskDecision{
			Kind:                 FeedbackVerificationRequired,
			HTTPStatus:           status,
			ErrorCode:            "verification_required",
			AllowAutoRetry:       false,
			AllowRotateAccount:   false,
			AllowSwitchLine:      false,
			AllowSwitchEgress:    false,
			PausedForManual:      true,
			CountsCircuitFailure: false,
			Reason:               safeReason,
		}

	default:
		if safeReason == "" {
			safeReason = "temporary network or upstream transport failure"
		}
		status := http.StatusBadGateway
		if fb.StatusCode == http.StatusServiceUnavailable || fb.StatusCode == http.StatusGatewayTimeout {
			status = fb.StatusCode
		}
		return RiskDecision{
			Kind:                 FeedbackNetworkTemporary,
			HTTPStatus:           status,
			ErrorCode:            "upstream_unavailable",
			AllowAutoRetry:       false,
			AllowRotateAccount:   false,
			AllowSwitchLine:      false,
			AllowSwitchEgress:    false,
			PausedForManual:      false,
			CountsCircuitFailure: true,
			Reason:               safeReason,
		}
	}
}

// Check 检查给定 (channel, accountID, scope) 是否受人工验证暂停或限流冷却拦截。
// 检查顺序同时覆盖渠道全局级、该账号整号级以及该账号具体能力级，互不串扰其他账号或渠道。
func (t *CooldownTracker) Check(channel, accountID, scope string) GateStatus {
	if t == nil {
		return GateStatus{Allowed: true}
	}
	now := t.clockNow()
	normChan := normalizeToken(channel)
	normAcc := strings.TrimSpace(accountID)
	normScope := normalizeToken(scope)

	scopes := scopesToInspect(normScope)
	candidates := make([]cooldownKey, 0, len(scopes)*2)
	for _, sc := range scopes {
		candidates = append(candidates, cooldownKey{channel: normChan, accountID: "", scope: sc})
	}
	if normAcc != "" {
		for _, sc := range scopes {
			candidates = append(candidates, cooldownKey{channel: normChan, accountID: normAcc, scope: sc})
		}
	}

	t.mu.Lock()
	defer t.mu.Unlock()

	var latestCooldown GateStatus
	for _, k := range candidates {
		entry := t.entries[k]
		if entry == nil {
			continue
		}
		// 人工验证暂停优先级最高，且不会随时间自动解除。
		if entry.paused {
			return GateStatus{
				Allowed:   false,
				Kind:      FeedbackVerificationRequired,
				Paused:    true,
				Reason:    entry.reason,
				UpdatedAt: entry.updatedAt,
			}
		}
		if !entry.cooldownUntil.IsZero() && now.Before(entry.cooldownUntil) {
			rem := entry.cooldownUntil.Sub(now)
			if latestCooldown.Allowed || entry.cooldownUntil.After(latestCooldown.CooldownUntil) {
				latestCooldown = GateStatus{
					Allowed:       false,
					Kind:          FeedbackRateLimited,
					CooldownUntil: entry.cooldownUntil,
					RetryAfter:    rem,
					Reason:        entry.reason,
					UpdatedAt:     entry.updatedAt,
				}
			}
		}
	}
	if !latestCooldown.CooldownUntil.IsZero() {
		return latestCooldown
	}
	return GateStatus{Allowed: true}
}

// Allow 报告目标当前是否允许发起上游请求。
func (t *CooldownTracker) Allow(channel, accountID, scope string) bool {
	return t.Check(channel, accountID, scope).Allowed
}

// RecordSuccessAt 在请求成功完成时通知追踪器。
// 严格遵守限流等待时间与人工验证门禁：
//  1. 绝不自动清除待人工验证暂停状态（必须经 ResolveVerification 人工/受控解除）；
//  2. 凡当前仍处于未到期的冷却期（now.Before(entry.cooldownUntil)），绝不允许被任何成功请求提前清零，
//     必须等待 Retry-After 窗口自然到期后才可回收已过期状态。
func (t *CooldownTracker) RecordSuccessAt(channel, accountID, scope string, requestStartedAt time.Time) {
	if t == nil {
		return
	}
	_ = requestStartedAt
	now := t.clockNow()
	normScope := normalizeToken(scope)
	scopes := []string{normScope}
	if normScope == "edit" {
		// 与 accounts.Pool.RecordAttemptSuccess 完全对称：edit 成功同时清理 edit/image/upload 轨上已到期的冷却条目。
		scopes = []string{"edit", "image", "upload"}
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	for _, sc := range scopes {
		key := makeCooldownKey(channel, accountID, sc)
		entry := t.entries[key]
		if entry == nil || entry.paused {
			continue
		}
		if !entry.cooldownUntil.IsZero() && now.Before(entry.cooldownUntil) {
			continue
		}
		// 冷却已到期且非人工验证暂停，直接删除条目避免空壳残留与内存增长。
		delete(t.entries, key)
	}
}

// scopesToInspect 返回检查给定操作作用域时需要一并核查的关联作用域列表。
// 参考图编辑（"edit"）同时依赖上传（"upload"）与生图（"image"），任一处于冷却或暂停均须拦截；
// 纯文生图（"image"）只检查 "" 与 "image"，不受 "upload" 冷却影响。
func scopesToInspect(normScope string) []string {
	switch normScope {
	case "":
		return []string{""}
	case "edit":
		return []string{"", "edit", "image", "upload"}
	default:
		return []string{"", normScope}
	}
}

// ResolveVerification 人工确认或受控恢复后解除对应目标的验证暂停状态。
func (t *CooldownTracker) ResolveVerification(channel, accountID, scope string) bool {
	if t == nil {
		return false
	}
	key := makeCooldownKey(channel, accountID, scope)
	now := t.clockNow()

	t.mu.Lock()
	defer t.mu.Unlock()
	entry := t.entries[key]
	if entry == nil || !entry.paused {
		return false
	}
	entry.paused = false
	entry.pausedSetAt = time.Time{}
	entry.updatedAt = now
	if entry.cooldownUntil.IsZero() || !now.Before(entry.cooldownUntil) {
		delete(t.entries, key)
	} else {
		entry.kind = FeedbackRateLimited
	}
	return true
}

// ClearAccount 人工解除指定账号在任意 scope 下的限流冷却与验证暂停记录（不误清其他账号或渠道级记录）。
func (t *CooldownTracker) ClearAccount(channel, accountID string) bool {
	if t == nil {
		return false
	}
	wantAccount := strings.TrimSpace(accountID)
	if wantAccount == "" {
		return false
	}
	wantChannel := normalizeToken(channel)

	now := t.clockNow()
	t.mu.Lock()
	defer t.mu.Unlock()
	cleared := false
	for key, entry := range t.entries {
		if key.accountID != wantAccount {
			continue
		}
		if wantChannel != "" && key.channel != wantChannel {
			continue
		}
		if entry != nil && (entry.paused || (!entry.cooldownUntil.IsZero() && now.Before(entry.cooldownUntil))) {
			cleared = true
		}
		delete(t.entries, key)
	}
	return cleared
}

func (t *CooldownTracker) entryLocked(key cooldownKey) *cooldownEntry {
	entry := t.entries[key]
	if entry == nil {
		entry = &cooldownEntry{}
		t.entries[key] = entry
	}
	return entry
}

func makeCooldownKey(channel, accountID, scope string) cooldownKey {
	return cooldownKey{
		channel:   normalizeToken(channel),
		accountID: strings.TrimSpace(accountID),
		scope:     normalizeToken(scope),
	}
}

func normalizeToken(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}

func sanitizePolicyReason(reason string) string {
	trimmed := strings.TrimSpace(reason)
	if trimmed == "" {
		return ""
	}
	return observability.RedactAuth(trimmed, 300)
}

// ParseRetryAfter 解析 HTTP Retry-After 头（支持秒数与 HTTP-date 格式），使用注入的 now 计算剩余等待时长。
func ParseRetryAfter(raw string, now time.Time) (time.Duration, bool) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return 0, false
	}
	if secs, err := strconv.ParseFloat(text, 64); err == nil {
		if secs <= 0 {
			return 0, false
		}
		return time.Duration(secs * float64(time.Second)), true
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if parsed, err := http.ParseTime(text); err == nil {
		diff := parsed.UTC().Sub(now.UTC())
		if diff <= 0 {
			return 0, false
		}
		return diff, true
	}
	return 0, false
}

// ClassifyHTTPFeedback 根据上游 HTTP 状态码、响应头与响应体特征识别 5 类风控反馈及 Retry-After。
func ClassifyHTTPFeedback(status int, headers map[string]string, body string, now time.Time) (FeedbackKind, time.Duration) {
	lowerBody := strings.ToLower(body)
	cfMitigated := strings.ToLower(headerLookup(headers, "cf-mitigated"))

	// 1. 人工验证 / 风控挑战（Turnstile / Arkose / Cloudflare Challenge）优先识别
	if strings.Contains(cfMitigated, "challenge") ||
		containsAny(lowerBody,
			"turnstile", "arkose", "fun_captcha", "funcaptcha",
			"verification_required", "human verification",
			"cf-chl-bypass", "just a moment", "challenge_required", "captcha",
		) {
		return FeedbackVerificationRequired, 0
	}

	// 2. 已确认额度耗尽
	if containsAny(lowerBody,
		"insufficient_quota", "billing_hard_limit_reached",
		"quota_exceeded", "quota exhausted", "taste_exhausted",
		"no remaining credits", "credits exhausted",
	) {
		return FeedbackQuotaExhausted, 0
	}

	retryAfter, _ := ParseRetryAfter(headerLookup(headers, "retry-after", "x-ratelimit-reset-after"), now)

	// 3. 上游限流
	if status == http.StatusTooManyRequests ||
		containsAny(lowerBody, "rate_limit_exceeded", "too_many_requests", "rate limit") {
		return FeedbackRateLimited, retryAfter
	}

	// 4. 上游明确拒绝（内容安全拦截、参数非法、不支持的能力）
	if containsAny(lowerBody,
		"content_policy_violation", "safety_system", "moderation_blocked",
		"invalid_request_error", "unsupported_operation", "not_authorized_for_capability",
	) || (status >= 400 && status < 500 && status != http.StatusRequestTimeout) {
		return FeedbackExplicitReject, 0
	}

	// 5. 网络/传输临时故障（status == 0, 408, 5xx 等）
	return FeedbackNetworkTemporary, retryAfter
}

func headerLookup(headers map[string]string, names ...string) string {
	if len(headers) == 0 {
		return ""
	}
	for k, v := range headers {
		lk := strings.ToLower(strings.TrimSpace(k))
		for _, want := range names {
			if lk == strings.ToLower(strings.TrimSpace(want)) && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
	}
	return ""
}

func containsAny(haystack string, needles ...string) bool {
	for _, n := range needles {
		if strings.Contains(haystack, n) {
			return true
		}
	}
	return false
}
