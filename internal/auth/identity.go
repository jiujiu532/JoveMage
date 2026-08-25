package auth

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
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

// KeySource 是只读密钥表；实现不得在鉴权路径写入 last_used_at。
type KeySource interface {
	LoadAuthKeys() []map[string]any
}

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

func unauthorized() *Error {
	return &Error{
		Status: http.StatusUnauthorized,
		Detail: map[string]any{"error": invalidKeyMessage},
	}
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

func HashKey(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func Authenticate(store *config.Store, token string, keys KeySource) (*Identity, *Error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, unauthorized()
	}
	if store != nil {
		adminKey := strings.TrimSpace(store.AuthKey())
		if adminKey != "" && equalText(token, adminKey) {
			return &Identity{
				ID:   "admin",
				Name: "管理员",
				Role: RoleAdmin,
			}, nil
		}
	}
	if identity := matchStoredKey(keys, token); identity != nil {
		return identity, nil
	}
	return nil, unauthorized()
}

func RequireIdentity(store *config.Store, r *http.Request, keys KeySource) (*Identity, *Error) {
	return Authenticate(store, BearerToken(r), keys)
}

func RequireAdmin(store *config.Store, r *http.Request, keys KeySource) (*Identity, *Error) {
	identity, err := RequireIdentity(store, r, keys)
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

func RequireV1Identity(store *config.Store, r *http.Request, keys KeySource) (*Identity, *Error) {
	return Authenticate(store, TokenFromRequest(r), keys)
}

func RequireChannelAccess(identity *Identity, channelID, channelName string) *Error {
	if identity == nil {
		return unauthorized()
	}
	if identity.Role == RoleAdmin {
		return nil
	}
	if len(identity.AllowedChannels) == 0 {
		return nil
	}
	cid := strings.ToLower(strings.TrimSpace(channelID))
	for _, allowed := range identity.AllowedChannels {
		if allowed == cid {
			return nil
		}
	}
	name := strings.TrimSpace(channelName)
	if name == "" {
		name = cid
	}
	return &Error{
		Status: http.StatusForbidden,
		Detail: map[string]any{"error": fmt.Sprintf("当前密钥无权使用「%s」渠道", name)},
	}
}

func matchStoredKey(keys KeySource, token string) *Identity {
	if keys == nil {
		return nil
	}
	candidateHash := HashKey(token)
	for _, item := range keys.LoadAuthKeys() {
		if item == nil {
			continue
		}
		if !keyEnabled(item["enabled"]) {
			continue
		}
		role := strings.ToLower(strings.TrimSpace(asAuthString(item["role"])))
		if role != RoleAdmin && role != RoleUser {
			continue
		}
		storedHash := strings.TrimSpace(asAuthString(item["key_hash"]))
		if storedHash == "" || !equalText(storedHash, candidateHash) {
			continue
		}
		name := strings.TrimSpace(asAuthString(item["name"]))
		if name == "" {
			if role == RoleAdmin {
				name = "管理员密钥"
			} else {
				name = "普通用户"
			}
		}
		id := strings.TrimSpace(asAuthString(item["id"]))
		if id == "" {
			id = keyIDFromStoredHash(storedHash)
		}
		return &Identity{
			ID:              id,
			Name:            name,
			Role:            role,
			AllowedChannels: normalizeAllowedChannels(item["allowed_channels"]),
		}
	}
	return nil
}

func keyEnabled(value any) bool {
	if value == nil {
		return true
	}
	switch typed := value.(type) {
	case bool:
		return typed
	case int:
		return typed != 0
	case int64:
		return typed != 0
	case float64:
		return typed != 0
	default:
		return true
	}
}

func normalizeAllowedChannels(raw any) []string {
	items, ok := raw.([]any)
	if !ok {
		if typed, ok := raw.([]string); ok {
			out := make([]string, 0, len(typed))
			seen := map[string]struct{}{}
			for _, item := range typed {
				cid := strings.ToLower(strings.TrimSpace(item))
				if cid == "" {
					continue
				}
				if _, exists := seen[cid]; exists {
					continue
				}
				seen[cid] = struct{}{}
				out = append(out, cid)
			}
			if len(out) == 0 {
				return nil
			}
			return out
		}
		return nil
	}
	out := make([]string, 0, len(items))
	seen := map[string]struct{}{}
	for _, item := range items {
		cid := strings.ToLower(strings.TrimSpace(asAuthString(item)))
		if cid == "" {
			continue
		}
		if _, exists := seen[cid]; exists {
			continue
		}
		seen[cid] = struct{}{}
		out = append(out, cid)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func equalText(left, right string) bool {
	if len(left) != len(right) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(left), []byte(right)) == 1
}

func asAuthString(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	default:
		return strings.TrimSpace(fmt.Sprint(typed))
	}
}

// keyIDFromStoredHash 从存储的 key_hash 派生稳定的账号标识前缀。
// 正常数据下 key_hash 是 64 位 SHA-256 hex，但手工改短/脏数据不得因越界切片触发 panic。
func keyIDFromStoredHash(storedHash string) string {
	if len(storedHash) >= 12 {
		return storedHash[:12]
	}
	return storedHash
}
