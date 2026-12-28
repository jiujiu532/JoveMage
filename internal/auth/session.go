package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultSessionCookieName 是单管理员会话的默认 HttpOnly Cookie 名称。
	DefaultSessionCookieName = "jovemage_session"
	// CSRFHeaderName 是所有管理端写请求必须携带的 CSRF 防护请求头。
	CSRFHeaderName = "X-CSRF-Token"
	// DefaultSessionTTL 是管理员会话的默认有效期。
	DefaultSessionTTL = 24 * time.Hour
	// DefaultMaxLoginFailures 是同一客户端来源触发冷却限流前的最大连续登录失败次数。
	DefaultMaxLoginFailures = 5
	// DefaultLoginLockoutWindow 是登录连续失败达到阈值后的冷却窗口时长。
	DefaultLoginLockoutWindow = 15 * time.Minute
	// DefaultMaxTrackedFailureSources 是登录限流表跟踪客户端来源的最大条数上界，防止随机源 IP 扫描导致内存无界增长。
	DefaultMaxTrackedFailureSources = 1024

	sessionTokenBytes = 32
)

// Session 表示服务端内存中维护的一条单管理员登录会话（绝不写入磁盘或备份）。
type Session struct {
	ID        string
	CSRFToken string
	CreatedAt time.Time
	ExpiresAt time.Time
}

// SessionOptions 配置 SessionManager 的时钟、过期时间、Cookie 名称与登录限流阈值。
type SessionOptions struct {
	Now               func() time.Time
	TTL               time.Duration
	CookieName        string
	MaxLoginFailures  int
	LockoutWindow     time.Duration
	MaxFailureSources int
}

type loginFailureEntry struct {
	count       int
	lastFailure time.Time
	lockedUntil time.Time
}

// SessionManager 管理唯一管理员的内存会话生命周期与登录暴力尝试限流。
type SessionManager struct {
	now               func() time.Time
	ttl               time.Duration
	cookieName        string
	maxLoginFailures  int
	lockoutWindow     time.Duration
	maxFailureSources int

	mu       sync.Mutex
	sessions map[string]Session
	failures map[string]loginFailureEntry
}

// NewSessionManager 创建内存会话管理器。未指定参数时使用安全默认值。
func NewSessionManager(opts SessionOptions) *SessionManager {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	ttl := opts.TTL
	if ttl <= 0 {
		ttl = DefaultSessionTTL
	}
	cookieName := strings.TrimSpace(opts.CookieName)
	if cookieName == "" {
		cookieName = DefaultSessionCookieName
	}
	maxFailures := opts.MaxLoginFailures
	if maxFailures <= 0 {
		maxFailures = DefaultMaxLoginFailures
	}
	lockoutWindow := opts.LockoutWindow
	if lockoutWindow <= 0 {
		lockoutWindow = DefaultLoginLockoutWindow
	}
	maxFailureSources := opts.MaxFailureSources
	if maxFailureSources <= 0 {
		maxFailureSources = DefaultMaxTrackedFailureSources
	}
	return &SessionManager{
		now:               nowFn,
		ttl:               ttl,
		cookieName:        cookieName,
		maxLoginFailures:  maxFailures,
		lockoutWindow:     lockoutWindow,
		maxFailureSources: maxFailureSources,
		sessions:          make(map[string]Session),
		failures:          make(map[string]loginFailureEntry),
	}
}

// CookieName 返回当前会话管理器使用的 Cookie 名称。
func (m *SessionManager) CookieName() string {
	if m == nil || m.cookieName == "" {
		return DefaultSessionCookieName
	}
	return m.cookieName
}

// CreateSession 创建一条带有高熵随机 session_id 与绑定 csrf_token 的管理员内存会话。
func (m *SessionManager) CreateSession() (*Session, error) {
	if m == nil {
		return nil, errors.New("auth: nil SessionManager")
	}
	sessionID, err := randomHexToken(sessionTokenBytes)
	if err != nil {
		return nil, err
	}
	csrfToken, err := randomHexToken(sessionTokenBytes)
	if err != nil {
		return nil, err
	}
	now := m.now().UTC()
	sess := Session{
		ID:        sessionID,
		CSRFToken: csrfToken,
		CreatedAt: now,
		ExpiresAt: now.Add(m.ttl),
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	m.purgeExpiredLocked(now)
	m.sessions[sess.ID] = sess
	copied := sess
	return &copied, nil
}

// ValidateRequest 仅从请求的管理员会话 Cookie 校验会话有效性；不读取任何 Authorization 头。
func (m *SessionManager) ValidateRequest(r *http.Request) (*Session, bool) {
	if m == nil || r == nil {
		return nil, false
	}
	cookie, err := r.Cookie(m.CookieName())
	if err != nil || cookie == nil {
		return nil, false
	}
	sessionID := strings.TrimSpace(cookie.Value)
	if sessionID == "" {
		return nil, false
	}
	now := m.now().UTC()

	m.mu.Lock()
	defer m.mu.Unlock()
	sess, exists := m.sessions[sessionID]
	if !exists {
		return nil, false
	}
	if !now.Before(sess.ExpiresAt) {
		delete(m.sessions, sessionID)
		return nil, false
	}
	copied := sess
	return &copied, true
}

// RevokeSession 撤销指定的单个管理员会话。
func (m *SessionManager) RevokeSession(sessionID string) {
	if m == nil {
		return
	}
	id := strings.TrimSpace(sessionID)
	if id == "" {
		return
	}
	m.mu.Lock()
	delete(m.sessions, id)
	m.mu.Unlock()
}

// RevokeAll 立即撤销全部既有管理员会话（例如重置管理员密码后调用）。
func (m *SessionManager) RevokeAll() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.sessions = make(map[string]Session)
	m.mu.Unlock()
}

// CheckRateLimit 检查指定客户端来源是否处于登录失败冷却锁定期。
func (m *SessionManager) CheckRateLimit(source string) (retryAfter time.Duration, allowed bool) {
	if m == nil {
		return 0, true
	}
	key := normalizeClientSource(source)
	now := m.now().UTC()

	m.mu.Lock()
	defer m.mu.Unlock()
	entry, exists := m.failures[key]
	if !exists {
		return 0, true
	}
	if !entry.lockedUntil.IsZero() {
		if now.Before(entry.lockedUntil) {
			return entry.lockedUntil.Sub(now), false
		}
		delete(m.failures, key)
		return 0, true
	}
	if !entry.lastFailure.IsZero() && !now.Before(entry.lastFailure.Add(m.lockoutWindow)) {
		delete(m.failures, key)
		return 0, true
	}
	return 0, true
}

// RecordLoginFailure 记录一次登录密码校验失败；达到连续失败阈值时进入冷却锁定窗口。
func (m *SessionManager) RecordLoginFailure(source string) (locked bool, retryAfter time.Duration) {
	if m == nil {
		return false, 0
	}
	key := normalizeClientSource(source)
	now := m.now().UTC()

	m.mu.Lock()
	defer m.mu.Unlock()
	entry, exists := m.failures[key]
	if !exists && len(m.failures) >= m.maxFailureSources {
		m.purgeExpiredFailuresLocked(now)
		for len(m.failures) >= m.maxFailureSources {
			m.evictOldestFailureLocked(now)
		}
	}
	if exists && m.isFailureEntryExpiredLocked(entry, now) {
		entry = loginFailureEntry{}
	}
	entry.count++
	entry.lastFailure = now
	if entry.count >= m.maxLoginFailures {
		entry.lockedUntil = now.Add(m.lockoutWindow)
		m.failures[key] = entry
		return true, m.lockoutWindow
	}
	m.failures[key] = entry
	return false, 0
}

// RecordLoginSuccess 在管理员成功登录后重置该客户端来源的连续失败计数。
func (m *SessionManager) RecordLoginSuccess(source string) {
	if m == nil {
		return
	}
	key := normalizeClientSource(source)
	m.mu.Lock()
	delete(m.failures, key)
	m.mu.Unlock()
}

// SetSessionCookie 向响应写入 HttpOnly、SameSite=Lax（HTTPS 下启用 Secure）的会话 Cookie。
func (m *SessionManager) SetSessionCookie(w http.ResponseWriter, r *http.Request, sess *Session) {
	if w == nil || sess == nil {
		return
	}
	maxAge := int(m.ttl.Seconds())
	if maxAge <= 0 {
		maxAge = int(DefaultSessionTTL.Seconds())
	}
	http.SetCookie(w, &http.Cookie{
		Name:     m.CookieName(),
		Value:    sess.ID,
		Path:     "/",
		HttpOnly: true,
		Secure:   IsSecureRequest(r),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   maxAge,
		Expires:  sess.ExpiresAt,
	})
}

// ClearSessionCookie 下发立即过期的清除 Cookie（MaxAge: -1）。
func (m *SessionManager) ClearSessionCookie(w http.ResponseWriter, r *http.Request) {
	if w == nil {
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     m.CookieName(),
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   IsSecureRequest(r),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
		Expires:  time.Unix(0, 0).UTC(),
	})
}

func (m *SessionManager) purgeExpiredLocked(now time.Time) {
	for id, sess := range m.sessions {
		if !now.Before(sess.ExpiresAt) {
			delete(m.sessions, id)
		}
	}
	m.purgeExpiredFailuresLocked(now)
}

func (m *SessionManager) isFailureEntryExpiredLocked(entry loginFailureEntry, now time.Time) bool {
	if !entry.lockedUntil.IsZero() {
		return !now.Before(entry.lockedUntil)
	}
	if !entry.lastFailure.IsZero() {
		return !now.Before(entry.lastFailure.Add(m.lockoutWindow))
	}
	return true
}

func (m *SessionManager) purgeExpiredFailuresLocked(now time.Time) {
	for k, entry := range m.failures {
		if m.isFailureEntryExpiredLocked(entry, now) {
			delete(m.failures, k)
		}
	}
}

// evictOldestFailureLocked 在限流表容量满时淘汰最旧的一条记录：
// 优先淘汰尚未进入冷却锁定的最旧扫描来源，避免随机 IP 洪泛冲掉已处于锁定期的暴力破解来源。
func (m *SessionManager) evictOldestFailureLocked(now time.Time) {
	var (
		oldestUnlockedKey  string
		oldestUnlockedTime time.Time
		hasUnlocked        bool

		oldestLockedKey  string
		oldestLockedTime time.Time
		hasLocked        bool
	)
	for k, entry := range m.failures {
		isLocked := !entry.lockedUntil.IsZero() && now.Before(entry.lockedUntil)
		if !isLocked {
			if !hasUnlocked || entry.lastFailure.Before(oldestUnlockedTime) {
				oldestUnlockedKey = k
				oldestUnlockedTime = entry.lastFailure
				hasUnlocked = true
			}
			continue
		}
		if !hasLocked || entry.lastFailure.Before(oldestLockedTime) {
			oldestLockedKey = k
			oldestLockedTime = entry.lastFailure
			hasLocked = true
		}
	}
	if hasUnlocked {
		delete(m.failures, oldestUnlockedKey)
		return
	}
	if hasLocked {
		delete(m.failures, oldestLockedKey)
	}
}

// IsSecureRequest 报告当前请求是否通过 TLS 或 HTTPS 反向代理发起。
func IsSecureRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	if r.TLS != nil {
		return true
	}
	forwarded := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto"))
	if forwarded == "" {
		return false
	}
	first, _, _ := strings.Cut(forwarded, ",")
	return strings.EqualFold(strings.TrimSpace(first), "https")
}

// ClientSourceFromRequest 提取用于登录限流的客户端来源标识（基于连接 RemoteAddr IP，避免伪造转发头绕过）。
func ClientSourceFromRequest(r *http.Request) string {
	if r == nil {
		return "unknown"
	}
	raw := strings.TrimSpace(r.RemoteAddr)
	if raw == "" {
		return "local"
	}
	if host, _, err := net.SplitHostPort(raw); err == nil && strings.TrimSpace(host) != "" {
		return strings.TrimSpace(host)
	}
	return raw
}

func normalizeClientSource(source string) string {
	trimmed := strings.TrimSpace(source)
	if trimmed == "" {
		return "unknown"
	}
	return trimmed
}

// IsMutatingMethod 报告 HTTP 方法是否为需要强制 CSRF 与同源校验的写方法。
func IsMutatingMethod(method string) bool {
	switch strings.ToUpper(strings.TrimSpace(method)) {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	default:
		return true
	}
}

// RequireAdminSession 校验有效的管理员会话 Cookie；若请求为写操作（POST/PUT/PATCH/DELETE），
// 同时强制校验 Origin/Referer 同源与 X-CSRF-Token 请求头。绝不接受任何 Bearer Token 或 API Key。
func RequireAdminSession(sessions *SessionManager, r *http.Request) (*Session, *Identity, *Error) {
	sess, ok := sessions.ValidateRequest(r)
	if !ok {
		return nil, nil, &Error{
			Status: http.StatusUnauthorized,
			Detail: map[string]any{
				"error": "未登录或管理员会话已失效，请重新登录",
				"code":  "unauthorized",
			},
		}
	}
	if r != nil && IsMutatingMethod(r.Method) {
		if originErr := VerifySameOrigin(r); originErr != nil {
			return nil, nil, originErr
		}
		if csrfErr := VerifyCSRFToken(r, sess); csrfErr != nil {
			return nil, nil, csrfErr
		}
	}
	return sess, &Identity{
		ID:   "admin",
		Name: "管理员",
	}, nil
}

// VerifySameOrigin 按 RFC 6454 严格校验管理写请求的 Origin 与 Referer 头：
// 若携带 Origin 或 Referer 头，必须仅含单条非空合法值，且其 (scheme, host, port) 三元组必须与当前请求完全同源；
// 多条重复头、空白值、跨协议、跨主机、跨端口或格式非法一律 fail-closed 返回 403。
func VerifySameOrigin(r *http.Request) *Error {
	if r == nil {
		return forbiddenError("origin_forbidden", "请求来源校验失败")
	}
	reqHost := strings.TrimSpace(r.Host)
	if reqHost == "" && r.URL != nil {
		reqHost = strings.TrimSpace(r.URL.Host)
	}
	reqScheme := "http"
	if IsSecureRequest(r) {
		reqScheme = "https"
	}

	if originVals := r.Header.Values("Origin"); len(originVals) > 0 {
		if len(originVals) != 1 {
			return forbiddenError("origin_forbidden", "拒绝跨域管理写请求：检测到多条 Origin 请求头")
		}
		origin := strings.TrimSpace(originVals[0])
		if origin == "" || !matchesExactOriginHeader(origin, reqHost, reqScheme) {
			return forbiddenError("origin_forbidden", "拒绝跨域管理写请求：Origin 与当前站点不同源")
		}
	}
	if refererVals := r.Header.Values("Referer"); len(refererVals) > 0 {
		if len(refererVals) != 1 {
			return forbiddenError("origin_forbidden", "拒绝跨域管理写请求：检测到多条 Referer 请求头")
		}
		referer := strings.TrimSpace(refererVals[0])
		if referer == "" || !matchesRequestOrigin(referer, reqHost, reqScheme) {
			return forbiddenError("origin_forbidden", "拒绝跨域管理写请求：Referer 与当前站点不同源")
		}
	}
	return nil
}

// VerifyCSRFToken 以常量时间校验请求头 X-CSRF-Token 是否与当前管理员会话绑定的 token 一致；
// 存在多条重复头时按 csrf_invalid fail-closed 拒绝。
func VerifyCSRFToken(r *http.Request, sess *Session) *Error {
	if r == nil || sess == nil || strings.TrimSpace(sess.CSRFToken) == "" {
		return forbiddenError("csrf_invalid", "缺少或无效的 CSRF 令牌")
	}
	csrfVals := r.Header.Values(CSRFHeaderName)
	if len(csrfVals) == 0 {
		return forbiddenError("csrf_missing", "管理写操作必须携带 X-CSRF-Token 请求头")
	}
	if len(csrfVals) != 1 {
		return forbiddenError("csrf_invalid", "CSRF 令牌校验失败")
	}
	candidate := strings.TrimSpace(csrfVals[0])
	if candidate == "" {
		return forbiddenError("csrf_missing", "管理写操作必须携带 X-CSRF-Token 请求头")
	}
	if len(candidate) != len(sess.CSRFToken) ||
		subtle.ConstantTimeCompare([]byte(candidate), []byte(sess.CSRFToken)) != 1 {
		return forbiddenError("csrf_invalid", "CSRF 令牌校验失败")
	}
	return nil
}

func matchesExactOriginHeader(rawOrigin, reqHost, reqScheme string) bool {
	if strings.Contains(rawOrigin, ",") || strings.ContainsAny(rawOrigin, " \t\r\n") {
		return false
	}
	parsed, err := url.Parse(rawOrigin)
	if err != nil || parsed == nil || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return false
	}
	return matchesRequestOrigin(rawOrigin, reqHost, reqScheme)
}

func matchesRequestOrigin(rawHeaderURL, reqHost, reqScheme string) bool {
	if reqHost == "" || strings.EqualFold(rawHeaderURL, "null") {
		return false
	}
	parsed, err := url.Parse(rawHeaderURL)
	if err != nil || parsed == nil || parsed.User != nil {
		return false
	}
	scheme := strings.ToLower(strings.TrimSpace(parsed.Scheme))
	if scheme != "http" && scheme != "https" {
		return false
	}
	if !strings.EqualFold(scheme, reqScheme) {
		return false
	}
	if strings.TrimSpace(parsed.Host) == "" {
		return false
	}
	left := canonicalHostPort(parsed.Host, scheme)
	right := canonicalHostPort(reqHost, reqScheme)
	return left != "" && left == right
}

func canonicalHostPort(hostPort, defaultScheme string) string {
	trimmed := strings.ToLower(strings.TrimSpace(hostPort))
	if trimmed == "" {
		return ""
	}
	host, port, err := net.SplitHostPort(trimmed)
	if err != nil {
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			host = strings.TrimSuffix(strings.TrimPrefix(trimmed, "["), "]")
		} else if strings.Contains(trimmed, ":") {
			return ""
		} else {
			host = trimmed
		}
		port = defaultPortForScheme(defaultScheme)
	} else if port == "" {
		return ""
	}
	host = strings.Trim(host, "[]")
	if host == "" {
		return ""
	}
	return net.JoinHostPort(host, port)
}

func defaultPortForScheme(scheme string) string {
	if strings.EqualFold(strings.TrimSpace(scheme), "https") {
		return "443"
	}
	return "80"
}

func forbiddenError(code, message string) *Error {
	return &Error{
		Status: http.StatusForbidden,
		Detail: map[string]any{
			"error": message,
			"code":  code,
		},
	}
}

func randomHexToken(numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}
