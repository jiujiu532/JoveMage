package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"

	"github.com/jiujiu532/jovemage/internal/config"
)

const (
	invalidAPIKeyMessage = "API 密钥无效或已失效"
	legacyAdminRole      = "admin"
)

// KeySource 是只读应用密钥表；实现不得在鉴权路径写入 last_used_at。
type KeySource interface {
	LoadAuthKeys() []map[string]any
}

// FastKeyLookup 是 KeySource 的可选 O(1) 按哈希查询接口，供高频鉴权路径避免全表遍历。
type FastKeyLookup interface {
	LookupAuthKeyByHash(ctx context.Context, keyHash string) (map[string]any, bool, error)
}

// Identity 表示已通过认证的访问主体（管理员会话或独立应用 API Key），不含任何多用户角色字段。
type Identity struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	AllowedChannels []string `json:"allowed_channels,omitempty"`
	AllowedRoutes   []string `json:"allowed_routes,omitempty"`
}

// Error 表示认证或授权失败的 HTTP 状态码与响应详情。
type Error struct {
	Status int
	Detail any
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	if detailMap, ok := e.Detail.(map[string]any); ok {
		if msg, ok := detailMap["error"].(string); ok && strings.TrimSpace(msg) != "" {
			return msg
		}
	}
	return invalidAPIKeyMessage
}

func unauthorizedAPIKey() *Error {
	return &Error{
		Status: http.StatusUnauthorized,
		Detail: map[string]any{"error": invalidAPIKeyMessage},
	}
}

// HashPassword 使用标准 PBKDF2-HMAC-SHA256 生成管理员口令哈希。
func HashPassword(password string) (string, error) {
	return config.HashAdminPassword(password)
}

// VerifyPassword 以常量时间校验候选密码是否匹配 PBKDF2-HMAC-SHA256 哈希。
func VerifyPassword(encodedHash, password string) bool {
	return config.VerifyAdminPasswordHash(encodedHash, password)
}

// BearerToken 仅从 Authorization: Bearer <token> 请求头提取凭据。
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

// HashKey 计算应用 API Key 的 SHA-256 十六进制摘要。
func HashKey(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// RequireAPIKey 专用于 /v1/* 业务接口及按归属鉴权的媒体访问：
//   - 仅读取 Authorization: Bearer <API_KEY>（绝不认 x-api-key、管理员密码或管理员会话 Cookie）；
//   - 仅匹配 LoadAuthKeys() 中 enabled == true 且非 role == "admin" 的应用密钥记录；
//   - 即使请求同时携带有效管理员会话 Cookie，缺失或无效的 Bearer 仍一律返回 401。
func RequireAPIKey(r *http.Request, keys KeySource) (*Identity, *Error) {
	token := BearerToken(r)
	if token == "" {
		return nil, unauthorizedAPIKey()
	}
	if fast, ok := keys.(FastKeyLookup); ok && fast != nil {
		ctx := context.Background()
		if r != nil && r.Context() != nil {
			ctx = r.Context()
		}
		candidateHash := HashKey(token)
		item, found, err := fast.LookupAuthKeyByHash(ctx, candidateHash)
		if err != nil {
			return nil, &Error{
				Status: http.StatusServiceUnavailable,
				Detail: map[string]any{"error": "API 密钥服务暂不可用"},
			}
		}
		if !found || item == nil {
			return nil, unauthorizedAPIKey()
		}
		if identity := identityFromStoredItem(item, candidateHash); identity != nil {
			return identity, nil
		}
		return nil, unauthorizedAPIKey()
	}
	if identity := matchStoredAPIKey(keys, token); identity != nil {
		return identity, nil
	}
	return nil, unauthorizedAPIKey()
}

// RequireChannelAccess 校验当前应用 API Key 是否获准调用指定保留渠道。
func RequireChannelAccess(identity *Identity, channelID, channelName string) *Error {
	if identity == nil {
		return unauthorizedAPIKey()
	}
	cid := strings.ToLower(strings.TrimSpace(channelID))
	if !IsRetainedChannelID(cid) {
		name := strings.TrimSpace(channelName)
		if name == "" {
			name = cid
		}
		return &Error{
			Status: http.StatusForbidden,
			Detail: map[string]any{"error": fmt.Sprintf("当前密钥无权使用「%s」渠道", name)},
		}
	}
	// nil 表示未限制渠道（允许全部保留渠道）；非 nil 空切片或仅含已下线渠道则无权访问任何渠道。
	if identity.AllowedChannels == nil {
		return nil
	}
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

func matchStoredAPIKey(keys KeySource, token string) *Identity {
	if keys == nil {
		return nil
	}
	candidateHash := HashKey(token)
	if fast, ok := keys.(FastKeyLookup); ok && fast != nil {
		item, found, err := fast.LookupAuthKeyByHash(context.Background(), candidateHash)
		if err != nil || !found || item == nil {
			return nil
		}
		return identityFromStoredItem(item, candidateHash)
	}
	for _, item := range keys.LoadAuthKeys() {
		if identity := identityFromStoredItem(item, candidateHash); identity != nil {
			return identity
		}
	}
	return nil
}

func identityFromStoredItem(item map[string]any, candidateHash string) *Identity {
	if item == nil {
		return nil
	}
	if !keyEnabled(item["enabled"]) {
		return nil
	}
	// 拒绝任何历史遗留的 role == "admin" 记录，仅认无角色新记录或非 admin 调用密钥。
	role := strings.ToLower(strings.TrimSpace(asAuthString(item["role"])))
	if role == legacyAdminRole {
		return nil
	}
	storedHash := strings.TrimSpace(asAuthString(item["key_hash"]))
	if storedHash == "" || !equalText(storedHash, candidateHash) {
		return nil
	}
	name := strings.TrimSpace(asAuthString(item["name"]))
	if name == "" {
		name = "应用密钥"
	}
	id := strings.TrimSpace(asAuthString(item["id"]))
	if id == "" {
		id = keyIDFromStoredHash(storedHash)
	}
	return &Identity{
		ID:              id,
		Name:            name,
		AllowedChannels: normalizeAllowedChannels(item["allowed_channels"]),
		AllowedRoutes:   normalizeAllowedRoutesForDisplay(item["allowed_routes"]),
	}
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

// keyIDFromStoredHash 从存储的 key_hash 派生稳定的密钥标识前缀。
func keyIDFromStoredHash(storedHash string) string {
	if len(storedHash) >= 12 {
		return storedHash[:12]
	}
	return storedHash
}
