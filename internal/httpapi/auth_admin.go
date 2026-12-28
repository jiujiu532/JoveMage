package httpapi

import (
	"context"
	"errors"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/protocol"
)

const authBodyLimit = 64 << 10

// requireAdmin 校验有效的单管理员 Cookie 会话（写方法同时强制校验 Origin/Referer 同源与 X-CSRF-Token）。
// 校验失败时已写出 401/403 FastAPI detail 错误响应并返回 false。
func (s *Server) requireAdmin(w http.ResponseWriter, r *http.Request) (*auth.Identity, bool) {
	_, identity, ok := s.requireAdminSession(w, r)
	return identity, ok
}

// requireAdminSession 与 requireAdmin 相同，额外返回当前有效的内存 Session。
func (s *Server) requireAdminSession(w http.ResponseWriter, r *http.Request) (*auth.Session, *auth.Identity, bool) {
	sess, identity, err := auth.RequireAdminSession(s.sessions(), r)
	if err != nil {
		protocol.WriteError(w, r, err.Status, err.Detail)
		return nil, nil, false
	}
	return sess, identity, true
}

// handleAuthStatus 处理 GET|HEAD /auth/status：
// 仅识别有效的管理员会话 Cookie（绝不认任何 Bearer Token）；
// 未登录或已过期返回 200 {"ok":false,"authenticated":false}（不含 version）；
// 已登录返回 200 {"ok":true,"authenticated":true,"csrf_token":"...","version":"..."}（不含角色或密码字段）。
func (s *Server) handleAuthStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		s.methodNotAllowed(w, r)
		return
	}
	sess, ok := s.sessions().ValidateRequest(r)
	if !ok {
		protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{
			"ok":            false,
			"authenticated": false,
		})
		return
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{
		"ok":            true,
		"authenticated": true,
		"csrf_token":    sess.CSRFToken,
		"version":       s.version(),
	})
}

// handleAuthLogin 处理 POST /auth/login：
// 仅解析 JSON {"password":"..."} 校验唯一管理员密码（严禁接受 Authorization: Bearer 头或任何应用 API Key）；
// 支持按客户端来源的连续失败冷却限流（429 rate_limited）；
// 成功时签发 HttpOnly 会话 Cookie 并返回 {"ok":true,"authenticated":true,"csrf_token":"...","version":"..."}。
func (s *Server) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.methodNotAllowed(w, r)
		return
	}
	cfg := s.config()
	if s == nil || cfg == nil || !cfg.HasAdminCredential() {
		s.writeAuthEndpointError(w, r, http.StatusServiceUnavailable, "admin_not_configured", "管理员密码未配置，管理控制台保持关闭")
		return
	}

	clientSource := auth.ClientSourceFromRequest(r)
	if retryAfter, allowed := s.sessions().CheckRateLimit(clientSource); !allowed {
		secs := int(math.Ceil(retryAfter.Seconds()))
		if secs < 1 {
			secs = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		s.writeAuthEndpointError(w, r, http.StatusTooManyRequests, "rate_limited", "登录尝试过于频繁，请稍后再试")
		return
	}

	password, hasField, parseErr := parseAdminLoginPassword(r)
	if parseErr != nil {
		s.writeAuthEndpointError(w, r, http.StatusBadRequest, "invalid_request", parseErr.Error())
		return
	}
	if !hasField || strings.TrimSpace(password) == "" || !cfg.VerifyAdminPassword(password) {
		s.sessions().RecordLoginFailure(clientSource)
		s.writeAuthEndpointError(w, r, http.StatusUnauthorized, "invalid_credentials", "管理员密码错误")
		return
	}

	s.sessions().RecordLoginSuccess(clientSource)
	sess, err := s.sessions().CreateSession()
	if err != nil {
		if s.Logger != nil {
			s.Logger.Error(map[string]any{"event": "admin_session_create_failed"})
		}
		s.writeAuthEndpointError(w, r, http.StatusInternalServerError, "session_create_failed", "创建管理会话失败，请稍后重试")
		return
	}
	s.sessions().SetSessionCookie(w, r, sess)
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{
		"ok":            true,
		"authenticated": true,
		"csrf_token":    sess.CSRFToken,
		"version":       s.version(),
	})
}

// handleAuthLogout 处理 POST /auth/logout：
// 校验有效管理员会话 Cookie + 同源 Origin/Referer + X-CSRF-Token 后撤销当前会话并下发过期清除 Cookie。
func (s *Server) handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.methodNotAllowed(w, r)
		return
	}
	sess, _, ok := s.requireAdminSession(w, r)
	if !ok {
		return
	}
	s.sessions().RevokeSession(sess.ID)
	s.sessions().ClearSessionCookie(w, r)
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{"ok": true})
}

// handleAPIAuthPassword 处理 POST /api/auth/password：
// 受管理员会话 Cookie + CSRF/同源保护，校验当前密码并重置为新 PBKDF2 密码哈希，
// 成功后立即清空全部既有管理员会话（AC8）。
func (s *Server) handleAPIAuthPassword(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.methodNotAllowed(w, r)
		return
	}
	if _, _, ok := s.requireAdminSession(w, r); !ok {
		return
	}
	currentPassword, newPassword, parseErr := parseAdminPasswordReset(r)
	if parseErr != nil {
		s.writeAuthEndpointError(w, r, http.StatusBadRequest, "invalid_request", parseErr.Error())
		return
	}
	if strings.TrimSpace(currentPassword) == "" || strings.TrimSpace(newPassword) == "" {
		s.writeAuthEndpointError(w, r, http.StatusBadRequest, "validation_error", "当前密码与新密码均不能为空")
		return
	}
	cfg := s.config()
	if s == nil || cfg == nil {
		s.writeAuthEndpointError(w, r, http.StatusServiceUnavailable, "write_not_enabled", "配置存储未装配")
		return
	}
	if err := cfg.ResetAdminPassword(r.Context(), currentPassword, newPassword); err != nil {
		var authErr *config.AdminPasswordAuthError
		if errors.As(err, &authErr) {
			s.writeAuthEndpointError(w, r, http.StatusUnauthorized, "invalid_credentials", authErr.Error())
			return
		}
		var valErr *config.SettingsValidationError
		if errors.As(err, &valErr) {
			s.writeAuthEndpointError(w, r, http.StatusBadRequest, "validation_error", valErr.Error())
			return
		}
		var unavail *config.ConfigUnavailableError
		if errors.As(err, &unavail) {
			s.writeAuthEndpointError(w, r, http.StatusServiceUnavailable, "settings_unavailable", "配置存储暂不可用")
			return
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			s.writeAuthEndpointError(w, r, http.StatusServiceUnavailable, "cancelled", "密码重置请求已取消")
			return
		}
		if s.Logger != nil {
			s.Logger.Error(map[string]any{"event": "admin_password_reset_failed"})
		}
		s.writeAuthEndpointError(w, r, http.StatusInternalServerError, "password_reset_failed", "管理员密码更新失败，请稍后重试")
		return
	}

	// 密码重置成功：立即撤销全部既有管理员会话并清除客户端会话 Cookie。
	s.sessions().RevokeAll()
	s.sessions().ClearSessionCookie(w, r)
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) writeAuthEndpointError(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	protocol.WriteJSONFor(w, r.Method, status, map[string]any{
		"detail": map[string]any{
			"error": message,
			"code":  code,
		},
	})
}

func parseAdminLoginPassword(r *http.Request) (password string, hasField bool, err error) {
	if r == nil || r.Body == nil {
		return "", false, errors.New("请以 JSON 对象提交管理员密码")
	}
	rawBytes, readErr := io.ReadAll(io.LimitReader(r.Body, authBodyLimit+1))
	if readErr != nil {
		return "", false, errors.New("读取请求体失败")
	}
	if len(rawBytes) > authBodyLimit {
		return "", false, errors.New("请求体超过大小限制")
	}
	if len(strings.TrimSpace(string(rawBytes))) == 0 {
		return "", false, errors.New("请求体不能为空，请以 JSON 提交 password")
	}
	var raw map[string]any
	if unmarshalErr := jsonio.Unmarshal(rawBytes, &raw); unmarshalErr != nil || raw == nil {
		return "", false, errors.New("请求体必须是合法的 JSON 对象")
	}
	val, exists := raw["password"]
	if !exists || val == nil {
		return "", false, nil
	}
	pw, ok := val.(string)
	if !ok {
		return "", true, errors.New("password 字段必须是字符串")
	}
	return pw, true, nil
}

func parseAdminPasswordReset(r *http.Request) (currentPassword, newPassword string, err error) {
	if r == nil || r.Body == nil {
		return "", "", errors.New("请求体不能为空")
	}
	rawBytes, readErr := io.ReadAll(io.LimitReader(r.Body, authBodyLimit+1))
	if readErr != nil {
		return "", "", errors.New("读取请求体失败")
	}
	if len(rawBytes) > authBodyLimit {
		return "", "", errors.New("请求体超过大小限制")
	}
	if len(strings.TrimSpace(string(rawBytes))) == 0 {
		return "", "", errors.New("请求体不能为空")
	}
	var raw map[string]any
	if unmarshalErr := jsonio.Unmarshal(rawBytes, &raw); unmarshalErr != nil || raw == nil {
		return "", "", errors.New("请求体必须是合法的 JSON 对象")
	}
	curVal, curExists := raw["current_password"]
	newVal, newExists := raw["new_password"]
	if !curExists || curVal == nil || !newExists || newVal == nil {
		return "", "", errors.New("必须同时提供 current_password 与 new_password")
	}
	curStr, ok1 := curVal.(string)
	newStr, ok2 := newVal.(string)
	if !ok1 || !ok2 {
		return "", "", errors.New("current_password 与 new_password 必须是字符串")
	}
	return curStr, newStr, nil
}
