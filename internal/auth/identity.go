package auth

import (
	"net/http"
	"strings"

	"github.com/jiujiu532/jovemage/internal/config"
)

const (
	RoleAdmin = "admin"
	RoleUser  = "user"

	invalidKeyMessage = "密钥无效或已失效，请重新登录"
	adminOnlyMessage  = "需要管理员权限才能执行这个操作"
)

type Identity struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Role            string   `json:"role"`
	AllowedChannels []string `json:"allowed_channels,omitempty"`
}

type Error struct {
	Status int
	Detail any
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	return invalidKeyMessage
}

func BearerToken(r *http.Request) string {
	if r == nil {
		return ""
	}
	scheme, value, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(strings.TrimSpace(scheme), "bearer") {
		return ""
	}
	return strings.TrimSpace(value)
}

func APIKey(r *http.Request) string {
	if r == nil {
		return ""
	}
	return strings.TrimSpace(r.Header.Get("x-api-key"))
}

func TokenFromRequest(r *http.Request) string {
	if token := BearerToken(r); token != "" {
		return token
	}
	// 仅 Anthropic `/v1/messages` 兼容 x-api-key；其它 /v1 路由仍只认 Bearer。
	if r != nil && r.URL != nil && r.URL.Path == "/v1/messages" {
		return APIKey(r)
	}
	return ""
}

func Authenticate(store *config.Store, token string) (*Identity, *Error) {
	token = strings.TrimSpace(token)
	if store == nil || token == "" || token != store.AuthKey() {
		return nil, &Error{
			Status: http.StatusUnauthorized,
			Detail: map[string]any{"error": invalidKeyMessage},
		}
	}
	return &Identity{
		ID:   "admin",
		Name: "管理员",
		Role: RoleAdmin,
	}, nil
}

func RequireIdentity(store *config.Store, r *http.Request) (*Identity, *Error) {
	return Authenticate(store, BearerToken(r))
}

func RequireAdmin(store *config.Store, r *http.Request) (*Identity, *Error) {
	identity, err := RequireIdentity(store, r)
	if err != nil {
		return nil, err
	}
	if identity.Role != RoleAdmin {
		return nil, &Error{
			Status: http.StatusForbidden,
			Detail: map[string]any{"error": adminOnlyMessage},
		}
	}
	return identity, nil
}

func RequireV1Identity(store *config.Store, r *http.Request) (*Identity, *Error) {
	return Authenticate(store, TokenFromRequest(r))
}
