package auth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/storage"
)

const (
	// authIdemMaxRecords 是密钥写操作幂等记录的内存 FIFO 上界。
	authIdemMaxRecords = 256
	// authRestoreTimeout 保证请求取消后仍有一个有界窗口恢复已经被替换的主文件。
	authRestoreTimeout = 5 * time.Second
)

// DomainWriteMeta 是密钥写请求的控制元信息（不写入 auth_keys.json）。
type DomainWriteMeta struct {
	ExpectedGeneration *uint64
	IdempotencyKey     string
}

// Actor 标识发起写操作的调用方。
type Actor struct {
	ID string
}

// APIKeyCreate 是创建无角色独立应用 API Key 的输入 DTO。AllowedChannels 为 nil 或空表示全部保留渠道，
// AllowedRoutes 为 nil 或空表示不限 ChatGPT 线路（自动分流），IPAllow/IPDeny 为可选单密钥 IP/CIDR 黑白名单。
type APIKeyCreate struct {
	Name            string   `json:"name,omitempty"`
	AllowedChannels any      `json:"allowed_channels,omitempty"`
	AllowedRoutes   any      `json:"allowed_routes,omitempty"`
	IPAllow         []string `json:"ip_allow,omitempty"`
	IPDeny          []string `json:"ip_deny,omitempty"`
	Enabled         *bool    `json:"enabled,omitempty"`
}

// CreateAPIKeyRequest 是 APIKeyCreate 的语义别名。
type CreateAPIKeyRequest = APIKeyCreate

// APIKeyPatch 是更新应用 API Key 的输入 DTO；Fields 记录显式提供的字段。
// 显式提供 ip_allow / ip_deny 空切片将清空对应名单，未在 Fields 中声明则保持原值不变。
type APIKeyPatch struct {
	Fields        map[string]bool `json:"-"`
	Name          *string         `json:"name,omitempty"`
	Enabled       *bool           `json:"enabled,omitempty"`
	Scope         any             `json:"allowed_channels,omitempty"`
	AllowedRoutes any             `json:"allowed_routes,omitempty"`
	IPAllow       []string        `json:"ip_allow,omitempty"`
	IPDeny        []string        `json:"ip_deny,omitempty"`
}

// UpdateAPIKeyPatch 是 APIKeyPatch 的语义别名。
type UpdateAPIKeyPatch = APIKeyPatch

// HasField 报告 patch 是否显式提供指定字段。
func (p APIKeyPatch) HasField(name string) bool {
	if p.Fields == nil {
		return false
	}
	return p.Fields[name]
}

// APIKeyResult 是一次密钥写操作的结果投影。RawKey 仅在首次 Create 或首次 Rotate 成功响应中返回一次。
type APIKeyResult struct {
	Item               map[string]any   `json:"item,omitempty"`
	Items              []map[string]any `json:"items"`
	RawKey             string           `json:"key,omitempty"`
	Deleted            string           `json:"deleted,omitempty"`
	Generation         uint64           `json:"generation"`
	CurrentGeneration  uint64           `json:"current_generation"`
	PreviousGeneration uint64           `json:"previous_generation"`
	Idempotent         bool             `json:"idempotent"`
	Degraded           bool             `json:"degraded"`
}

// GenerationConflictError 表示 expected_generation 与当前 generation 不匹配。
type GenerationConflictError struct {
	Domain   string
	Expected uint64
	Current  uint64
}

func (e *GenerationConflictError) Error() string {
	domain := strings.TrimSpace(e.Domain)
	if domain == "" {
		domain = "api_keys"
	}
	return fmt.Sprintf("%s generation conflict: expected %d, current %d", domain, e.Expected, e.Current)
}

// IdempotencyConflictError 表示同一 idempotency_key 已用于不同的请求。
type IdempotencyConflictError struct {
	Key string
}

func (e *IdempotencyConflictError) Error() string {
	return fmt.Sprintf("api_keys idempotency conflict: key %q was already used with a different request", e.Key)
}

// SecretReplayUnavailableError 表示对生成一次性密钥（create/rotate）的幂等重放：
// 首次响应的明文 key 未缓存，不能重放同一 raw key。
type SecretReplayUnavailableError struct {
	CurrentGeneration uint64
}

func (e *SecretReplayUnavailableError) Error() string {
	return "api_keys: secret replay unavailable: raw key is not cached"
}

// NotFoundError 表示要操作的应用密钥不存在（404）。
type NotFoundError struct {
	Message string
}

func (e *NotFoundError) Error() string { return e.Message }

// ValidationError 表示业务校验失败（400）。
type ValidationError struct {
	Message string
}

func (e *ValidationError) Error() string { return e.Message }

// KeyValidationError 是 ValidationError 的语义别名，供密钥与 IP/CIDR 策略校验统一返回。
type KeyValidationError = ValidationError

// KeyUnavailableError 表示密钥仓库因持久化恢复失败而进入 fail-closed 状态（503）。
type KeyUnavailableError struct {
	Err error
}

func (e *KeyUnavailableError) Error() string {
	if e == nil || e.Err == nil {
		return "api_keys: repository unavailable"
	}
	return "api_keys: repository unavailable: " + e.Err.Error()
}

func (e *KeyUnavailableError) Unwrap() error { return e.Err }

// KeyRepository 是组合根对 HTTP 暴露的无角色独立 API Key 管理端口。
type KeyRepository interface {
	KeySource
	Generation() uint64
	List(context.Context) ([]map[string]any, uint64, error)
	Create(context.Context, APIKeyCreate, DomainWriteMeta, Actor) (APIKeyResult, error)
	Update(context.Context, string, APIKeyPatch, DomainWriteMeta, Actor) (APIKeyResult, error)
	Rotate(context.Context, string, DomainWriteMeta, Actor) (APIKeyResult, error)
	Delete(context.Context, string, DomainWriteMeta, Actor) (APIKeyResult, error)
}

type keyIdemRecord struct {
	Actor       string
	Fingerprint string
	Result      APIKeyResult
}

// APIKeyRepository 是 auth_keys.json 的无角色应用密钥读写仓库。
// 每次写入都在进程内互斥锁下 reload 最新快照，原子落盘 + read-back checksum 校验，绝不缓存明文密钥。
type APIKeyRepository struct {
	path          string
	writer        storage.Writer
	reader        storage.Reader
	registry      *channels.Registry
	isAdminSecret func(string) bool

	mu             sync.Mutex
	gen            uint64
	idem           map[string]keyIdemRecord
	idemOrder      []string
	unavailableErr error
}

// NewKeyRepository 构造无角色应用 API Key 仓库。
func NewKeyRepository(writer storage.Writer, reader storage.Reader, authKeysPath string, registry *channels.Registry, isAdminSecret func(string) bool) *APIKeyRepository {
	return &APIKeyRepository{
		path:          strings.TrimSpace(authKeysPath),
		writer:        writer,
		reader:        reader,
		registry:      registry,
		isAdminSecret: isAdminSecret,
		idem:          make(map[string]keyIdemRecord),
	}
}

// LoadAuthKeys 实现 KeySource 只读接口，供 /v1/* 与媒体归属鉴权读取最新密钥列表。
func (r *APIKeyRepository) LoadAuthKeys() []map[string]any {
	if r == nil {
		return nil
	}
	if r.reader != nil {
		return r.reader.LoadAuthKeys()
	}
	if r.path == "" {
		return nil
	}
	payload, exists, err := readAuthKeysSnapshot(r.path)
	if err != nil || !exists {
		return nil
	}
	items, err := decodeAuthKeysItems(payload)
	if err != nil {
		return nil
	}
	return items
}

// Generation 返回当前密钥域 generation。
func (r *APIKeyRepository) Generation() uint64 {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.gen
}

// List 返回全部独立应用密钥的脱敏公开投影与当前 generation。
func (r *APIKeyRepository) List(ctx context.Context) ([]map[string]any, uint64, error) {
	if r == nil {
		return nil, 0, errors.New("auth: nil APIKeyRepository")
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	items, err := r.reloadLocked()
	if err != nil {
		return nil, r.gen, err
	}
	return r.publicItemsFrom(items), r.gen, nil
}

// Create 创建一把新的无角色独立应用 API Key。完整明文密钥仅在本次成功响应返回一次。
func (r *APIKeyRepository) Create(ctx context.Context, input APIKeyCreate, meta DomainWriteMeta, actor Actor) (APIKeyResult, error) {
	if r == nil {
		return APIKeyResult{}, errors.New("auth: nil APIKeyRepository")
	}
	if err := ctx.Err(); err != nil {
		return APIKeyResult{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return APIKeyResult{}, err
	}
	items, err := r.reloadLocked()
	if err != nil {
		return APIKeyResult{}, err
	}
	prevGen := r.gen
	idemKey := strings.TrimSpace(meta.IdempotencyKey)
	enabled := true
	if input.Enabled != nil {
		enabled = *input.Enabled
	}
	fp := fingerprint(actor.ID, "create_key", map[string]any{
		"name":     strings.TrimSpace(input.Name),
		"scope":    scopeFingerprintValue(input.AllowedChannels),
		"routes":   scopeFingerprintValue(input.AllowedRoutes),
		"ip_allow": ipListFingerprintValue(input.IPAllow),
		"ip_deny":  ipListFingerprintValue(input.IPDeny),
		"enabled":  enabled,
	})
	if rec, err := r.checkIdemLocked(idemKey, actor.ID, fp); err != nil {
		return APIKeyResult{}, err
	} else if rec != nil {
		return APIKeyResult{}, &SecretReplayUnavailableError{CurrentGeneration: r.gen}
	}
	if meta.ExpectedGeneration != nil && *meta.ExpectedGeneration != prevGen {
		return APIKeyResult{}, &GenerationConflictError{Domain: "api_keys", Expected: *meta.ExpectedGeneration, Current: prevGen}
	}
	name, err := r.buildNameLocked(items, input.Name, "")
	if err != nil {
		return APIKeyResult{}, err
	}
	scope, err := ValidateAllowedChannels(r.registry, input.AllowedChannels)
	if err != nil {
		return APIKeyResult{}, err
	}
	routes, err := NormalizeAllowedRoutes(input.AllowedRoutes)
	if err != nil {
		return APIKeyResult{}, err
	}
	ipRule, err := NormalizeIPListRule(IPListRule{Allow: input.IPAllow, Deny: input.IPDeny})
	if err != nil {
		return APIKeyResult{}, err
	}
	rawKey, keyHash, err := r.generateKeyHashLocked(items, "")
	if err != nil {
		return APIKeyResult{}, err
	}
	item := map[string]any{
		"id":               r.generateUniqueKeyIDLocked(items),
		"name":             name,
		"key_hash":         keyHash,
		"key_prefix":       MaskKeyPrefix(rawKey),
		"enabled":          enabled,
		"allowed_channels": scope,
		"created_at":       nowISO(),
		"rotated_at":       nil,
		"last_used_at":     nil,
	}
	if len(routes) > 0 {
		item["allowed_routes"] = routes
	}
	if len(ipRule.Allow) > 0 {
		item["ip_allow"] = ipRule.Allow
	}
	if len(ipRule.Deny) > 0 {
		item["ip_deny"] = ipRule.Deny
	}
	next := append(cloneAuthItems(items), item)
	result := APIKeyResult{
		Item:   PublicAPIKey(r.registry, item),
		Items:  r.publicItemsFrom(next),
		RawKey: rawKey,
	}
	return r.commitLocked(ctx, next, prevGen, fp, idemKey, actor.ID, result)
}

// Update 按需修改指定应用密钥的 name、allowed_channels 或 enabled 状态（不接受也不返回明文密钥）。
func (r *APIKeyRepository) Update(ctx context.Context, keyID string, patch APIKeyPatch, meta DomainWriteMeta, actor Actor) (APIKeyResult, error) {
	if r == nil {
		return APIKeyResult{}, errors.New("auth: nil APIKeyRepository")
	}
	keyID = strings.TrimSpace(keyID)
	if keyID == "" {
		return APIKeyResult{}, &NotFoundError{Message: "指定的 API 密钥不存在，可能已被删除"}
	}
	if !patch.HasField("name") && !patch.HasField("enabled") && !patch.HasField("allowed_channels") && !patch.HasField("allowed_routes") && !patch.HasField("ip_allow") && !patch.HasField("ip_deny") {
		return APIKeyResult{}, &ValidationError{Message: "还没有检测到改动，请修改后再保存"}
	}
	if err := ctx.Err(); err != nil {
		return APIKeyResult{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return APIKeyResult{}, err
	}
	items, err := r.reloadLocked()
	if err != nil {
		return APIKeyResult{}, err
	}
	prevGen := r.gen
	idemKey := strings.TrimSpace(meta.IdempotencyKey)
	fp := fingerprint(actor.ID, "update_key", map[string]any{
		"id":    keyID,
		"patch": patchFingerprintValue(patch),
	})
	if rec, err := r.checkIdemLocked(idemKey, actor.ID, fp); err != nil {
		return APIKeyResult{}, err
	} else if rec != nil {
		result := rec.Result
		result.Idempotent = true
		result.CurrentGeneration = r.gen
		return result, nil
	}
	if meta.ExpectedGeneration != nil && *meta.ExpectedGeneration != prevGen {
		return APIKeyResult{}, &GenerationConflictError{Domain: "api_keys", Expected: *meta.ExpectedGeneration, Current: prevGen}
	}
	idx := indexAPIKey(items, keyID)
	if idx < 0 {
		return APIKeyResult{}, &NotFoundError{Message: "指定的 API 密钥不存在，可能已被删除"}
	}
	next := cloneAuthItems(items)
	item := next[idx]
	if patch.HasField("name") && patch.Name != nil {
		name, err := r.buildNameLocked(items, *patch.Name, keyID)
		if err != nil {
			return APIKeyResult{}, err
		}
		item["name"] = name
	}
	if patch.HasField("enabled") && patch.Enabled != nil {
		item["enabled"] = *patch.Enabled
	}
	if patch.HasField("allowed_channels") {
		if isZeroEffectiveRestrictedScope(r.registry, item["allowed_channels"]) && isExplicitEmptyScopeSlice(patch.Scope) {
			return APIKeyResult{}, &ValidationError{Message: "该密钥原授权渠道均已下线，请显式指定有效保留渠道，或传 null 放开全部保留渠道"}
		}
		scope, err := ValidateAllowedChannels(r.registry, patch.Scope)
		if err != nil {
			return APIKeyResult{}, err
		}
		item["allowed_channels"] = scope
	}
	if patch.HasField("allowed_routes") {
		routes, err := NormalizeAllowedRoutes(patch.AllowedRoutes)
		if err != nil {
			return APIKeyResult{}, err
		}
		if len(routes) > 0 {
			item["allowed_routes"] = routes
		} else {
			delete(item, "allowed_routes")
		}
	}
	if patch.HasField("ip_allow") {
		allow, err := normalizeIPListEntriesWithField("ip_allow", patch.IPAllow)
		if err != nil {
			return APIKeyResult{}, err
		}
		if len(allow) > 0 {
			item["ip_allow"] = allow
		} else {
			delete(item, "ip_allow")
		}
	}
	if patch.HasField("ip_deny") {
		deny, err := normalizeIPListEntriesWithField("ip_deny", patch.IPDeny)
		if err != nil {
			return APIKeyResult{}, err
		}
		if len(deny) > 0 {
			item["ip_deny"] = deny
		} else {
			delete(item, "ip_deny")
		}
	}
	delete(item, "role")
	next[idx] = item
	result := APIKeyResult{
		Item:  PublicAPIKey(r.registry, item),
		Items: r.publicItemsFrom(next),
	}
	return r.commitLocked(ctx, next, prevGen, fp, idemKey, actor.ID, result)
}

// Rotate 轮换指定应用密钥：保留原稳定 id、name、allowed_channels、enabled 及历史用量归属不变，
// 生成全新随机 sk-... 密钥并更新 key_hash / key_prefix / rotated_at。旧密钥立即失效，新密钥明文仅返回一次。
func (r *APIKeyRepository) Rotate(ctx context.Context, keyID string, meta DomainWriteMeta, actor Actor) (APIKeyResult, error) {
	if r == nil {
		return APIKeyResult{}, errors.New("auth: nil APIKeyRepository")
	}
	keyID = strings.TrimSpace(keyID)
	if keyID == "" {
		return APIKeyResult{}, &NotFoundError{Message: "指定的 API 密钥不存在，可能已被删除"}
	}
	if err := ctx.Err(); err != nil {
		return APIKeyResult{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return APIKeyResult{}, err
	}
	items, err := r.reloadLocked()
	if err != nil {
		return APIKeyResult{}, err
	}
	prevGen := r.gen
	idemKey := strings.TrimSpace(meta.IdempotencyKey)
	fp := fingerprint(actor.ID, "rotate_key", map[string]any{"id": keyID})
	if rec, err := r.checkIdemLocked(idemKey, actor.ID, fp); err != nil {
		return APIKeyResult{}, err
	} else if rec != nil {
		return APIKeyResult{}, &SecretReplayUnavailableError{CurrentGeneration: r.gen}
	}
	if meta.ExpectedGeneration != nil && *meta.ExpectedGeneration != prevGen {
		return APIKeyResult{}, &GenerationConflictError{Domain: "api_keys", Expected: *meta.ExpectedGeneration, Current: prevGen}
	}
	idx := indexAPIKey(items, keyID)
	if idx < 0 {
		return APIKeyResult{}, &NotFoundError{Message: "指定的 API 密钥不存在，可能已被删除"}
	}
	next := cloneAuthItems(items)
	item := next[idx]
	oldHash := strings.TrimSpace(asAuthString(item["key_hash"]))
	rawKey, keyHash, err := r.generateKeyHashLocked(items, oldHash)
	if err != nil {
		return APIKeyResult{}, err
	}
	item["id"] = keyID
	item["key_hash"] = keyHash
	item["key_prefix"] = MaskKeyPrefix(rawKey)
	item["rotated_at"] = nowISO()
	delete(item, "role")
	next[idx] = item

	result := APIKeyResult{
		Item:   PublicAPIKey(r.registry, item),
		Items:  r.publicItemsFrom(next),
		RawKey: rawKey,
	}
	return r.commitLocked(ctx, next, prevGen, fp, idemKey, actor.ID, result)
}

// Delete 删除指定的独立应用 API Key。
func (r *APIKeyRepository) Delete(ctx context.Context, keyID string, meta DomainWriteMeta, actor Actor) (APIKeyResult, error) {
	if r == nil {
		return APIKeyResult{}, errors.New("auth: nil APIKeyRepository")
	}
	keyID = strings.TrimSpace(keyID)
	if keyID == "" {
		return APIKeyResult{}, &NotFoundError{Message: "指定的 API 密钥不存在，可能已被删除"}
	}
	if err := ctx.Err(); err != nil {
		return APIKeyResult{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return APIKeyResult{}, err
	}
	items, err := r.reloadLocked()
	if err != nil {
		return APIKeyResult{}, err
	}
	prevGen := r.gen
	idemKey := strings.TrimSpace(meta.IdempotencyKey)
	fp := fingerprint(actor.ID, "delete_key", map[string]any{"id": keyID})
	if rec, err := r.checkIdemLocked(idemKey, actor.ID, fp); err != nil {
		return APIKeyResult{}, err
	} else if rec != nil {
		result := rec.Result
		result.Idempotent = true
		result.CurrentGeneration = r.gen
		return result, nil
	}
	if meta.ExpectedGeneration != nil && *meta.ExpectedGeneration != prevGen {
		return APIKeyResult{}, &GenerationConflictError{Domain: "api_keys", Expected: *meta.ExpectedGeneration, Current: prevGen}
	}
	idx := indexAPIKey(items, keyID)
	if idx < 0 {
		return APIKeyResult{}, &NotFoundError{Message: "指定的 API 密钥不存在，可能已被删除"}
	}
	next := make([]map[string]any, 0, len(items)-1)
	for i, item := range items {
		if i == idx {
			continue
		}
		next = append(next, cloneAuthItem(item))
	}
	result := APIKeyResult{
		Items:   r.publicItemsFrom(next),
		Deleted: keyID,
	}
	return r.commitLocked(ctx, next, prevGen, fp, idemKey, actor.ID, result)
}

func (r *APIKeyRepository) checkIdemLocked(key, actorID, fp string) (*keyIdemRecord, error) {
	if key == "" {
		return nil, nil
	}
	if rec, ok := r.idem[key]; ok {
		if rec.Actor == actorID && rec.Fingerprint == fp {
			copied := rec
			return &copied, nil
		}
		return nil, &IdempotencyConflictError{Key: key}
	}
	return nil, nil
}

func (r *APIKeyRepository) commitLocked(ctx context.Context, next []map[string]any, prevGen uint64, fp, idemKey, actorID string, result APIKeyResult) (APIKeyResult, error) {
	if err := ctx.Err(); err != nil {
		return APIKeyResult{}, err
	}
	if r.writer == nil {
		return APIKeyResult{}, errors.New("auth: no auth_keys writer configured")
	}
	if strings.TrimSpace(r.path) == "" {
		return APIKeyResult{}, errors.New("auth: auth_keys path is empty")
	}
	prevRaw, prevExists, snapshotErr := readAuthKeysSnapshot(r.path)
	if snapshotErr != nil {
		return APIKeyResult{}, snapshotErr
	}
	candidateChecksum, err := jsonio.Checksum(map[string]any{"items": next})
	if err != nil {
		return APIKeyResult{}, fmt.Errorf("api_keys: checksum encode: %w", err)
	}
	degraded := false
	if err := r.writer.SaveAuthKeys(ctx, next); err != nil {
		var backupErr *jsonio.BackupError
		if !errors.As(err, &backupErr) {
			return APIKeyResult{}, err
		}
		degraded = true
	}
	readback, readErr := readAuthKeysRaw(r.path)
	if readErr != nil {
		if degraded {
			r.unavailableErr = fmt.Errorf("api_keys: read-back failed after degraded write: %w", readErr)
			return APIKeyResult{}, &KeyUnavailableError{Err: r.unavailableErr}
		}
		restoreErr := r.restoreSnapshotLocked(r.path, prevRaw, prevExists)
		return APIKeyResult{}, fmt.Errorf("api_keys: read-back failed after write: %w (restore: %v)", readErr, restoreErr)
	}
	readChecksum, err := jsonio.Checksum(readback)
	if err != nil {
		if degraded {
			r.unavailableErr = fmt.Errorf("api_keys: read-back checksum encode failed after degraded write: %w", err)
			return APIKeyResult{}, &KeyUnavailableError{Err: r.unavailableErr}
		}
		restoreErr := r.restoreSnapshotLocked(r.path, prevRaw, prevExists)
		return APIKeyResult{}, fmt.Errorf("api_keys: read-back checksum encode: %w (restore: %v)", err, restoreErr)
	}
	if candidateChecksum != readChecksum {
		if degraded {
			r.unavailableErr = errors.New("api_keys: read-back checksum mismatch after degraded write")
			return APIKeyResult{}, &KeyUnavailableError{Err: r.unavailableErr}
		}
		restoreErr := r.restoreSnapshotLocked(r.path, prevRaw, prevExists)
		return APIKeyResult{}, fmt.Errorf("api_keys: read-back checksum mismatch: primary changed unexpectedly (restore: %v)", restoreErr)
	}

	r.gen = prevGen + 1
	result.Generation = r.gen
	result.CurrentGeneration = r.gen
	result.PreviousGeneration = prevGen
	result.Degraded = degraded

	if idemKey != "" {
		stored := result
		stored.RawKey = ""
		if r.idem == nil {
			r.idem = make(map[string]keyIdemRecord)
		}
		r.idem[idemKey] = keyIdemRecord{Actor: actorID, Fingerprint: fp, Result: stored}
		r.idemOrder = append(r.idemOrder, idemKey)
		r.trimIdem()
	}
	return result, nil
}

func (r *APIKeyRepository) trimIdem() {
	if len(r.idem) <= authIdemMaxRecords {
		return
	}
	for len(r.idem) > authIdemMaxRecords && len(r.idemOrder) > 0 {
		oldest := r.idemOrder[0]
		r.idemOrder = r.idemOrder[1:]
		delete(r.idem, oldest)
	}
}

func (r *APIKeyRepository) unavailableLocked() error {
	if r == nil || r.unavailableErr == nil {
		return nil
	}
	return &KeyUnavailableError{Err: r.unavailableErr}
}

func (r *APIKeyRepository) reloadLocked() ([]map[string]any, error) {
	if err := r.unavailableLocked(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(r.path) == "" {
		return nil, errors.New("api_keys: auth_keys path is empty")
	}
	payload, exists, err := readAuthKeysSnapshot(r.path)
	if err != nil {
		return nil, fmt.Errorf("api_keys: reload failed: %w", err)
	}
	if !exists {
		return []map[string]any{}, nil
	}
	return decodeAuthKeysItems(payload)
}

func decodeAuthKeysItems(payload any) ([]map[string]any, error) {
	var rawItems []any
	switch typed := payload.(type) {
	case []any:
		rawItems = typed
	case map[string]any:
		items, ok := typed["items"].([]any)
		if !ok {
			return nil, errors.New("api_keys: auth_keys object must contain an items array")
		}
		rawItems = items
	default:
		return nil, errors.New("api_keys: auth_keys root must be an array or items object")
	}
	out := make([]map[string]any, 0, len(rawItems))
	for index, raw := range rawItems {
		item, ok := raw.(map[string]any)
		if !ok || item == nil {
			return nil, fmt.Errorf("api_keys: auth_keys item %d must be an object", index)
		}
		out = append(out, cloneAuthItem(item))
	}
	return out, nil
}

func (r *APIKeyRepository) publicItemsFrom(items []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if item == nil {
			continue
		}
		if pub := PublicAPIKey(r.registry, item); pub != nil {
			out = append(out, pub)
		}
	}
	return out
}

func (r *APIKeyRepository) buildNameLocked(items []map[string]any, name, excludeID string) (string, error) {
	candidate := strings.TrimSpace(name)
	if candidate == "" {
		return r.buildDefaultNameLocked(items, excludeID), nil
	}
	if r.hasNameLocked(items, candidate, excludeID) {
		return "", &ValidationError{Message: "这个密钥名称已经在使用中了，请换一个更容易区分的名称"}
	}
	return candidate, nil
}

func (r *APIKeyRepository) buildDefaultNameLocked(items []map[string]any, excludeID string) string {
	base := "应用密钥"
	if !r.hasNameLocked(items, base, excludeID) {
		return base
	}
	suffix := 2
	for {
		candidate := fmt.Sprintf("%s %d", base, suffix)
		if !r.hasNameLocked(items, candidate, excludeID) {
			return candidate
		}
		suffix++
	}
}

func (r *APIKeyRepository) hasNameLocked(items []map[string]any, name, excludeID string) bool {
	candidate := strings.TrimSpace(name)
	if candidate == "" {
		return false
	}
	for _, item := range items {
		if item == nil {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(authString(item["role"])), legacyAdminRole) {
			continue
		}
		if excludeID != "" && effectiveItemID(item) == excludeID {
			continue
		}
		if authString(item["name"]) == candidate {
			return true
		}
	}
	return false
}

func (r *APIKeyRepository) generateUniqueKeyIDLocked(items []map[string]any) string {
	for {
		id := generateKeyID()
		conflict := false
		for _, item := range items {
			if item != nil && effectiveItemID(item) == id {
				conflict = true
				break
			}
		}
		if !conflict {
			return id
		}
	}
}

func (r *APIKeyRepository) generateKeyHashLocked(items []map[string]any, disallowHash string) (string, string, error) {
	for {
		rawKey := generateRawKey()
		if r.isAdminSecret != nil && r.isAdminSecret(rawKey) {
			continue
		}
		keyHash := HashKey(rawKey)
		if disallowHash != "" && equalText(keyHash, disallowHash) {
			continue
		}
		if r.hasKeyHashLocked(items, keyHash) {
			continue
		}
		return rawKey, keyHash, nil
	}
}

func (r *APIKeyRepository) hasKeyHashLocked(items []map[string]any, keyHash string) bool {
	for _, item := range items {
		if item == nil {
			continue
		}
		stored := strings.TrimSpace(asAuthString(item["key_hash"]))
		if stored != "" && equalText(stored, keyHash) {
			return true
		}
	}
	return false
}

// ValidateAllowedChannels 校验写入路径的 allowed_channels：
//   - nil 或空切片 → nil（表示允许全部保留渠道）；
//   - 非空切片必须仅包含合法的保留渠道（chatgpt / vivify / igly），
//     传入已删除渠道（firefly / gptimage2 / elss / tokshub）或未知渠道一律返回 400 ValidationError。
func ValidateAllowedChannels(reg *channels.Registry, raw any) ([]string, error) {
	if raw == nil {
		return nil, nil
	}
	var items []any
	switch typed := raw.(type) {
	case []any:
		items = typed
	case []string:
		items = make([]any, 0, len(typed))
		for _, item := range typed {
			items = append(items, item)
		}
	default:
		return nil, &ValidationError{Message: "allowed_channels 必须是字符串数组"}
	}
	if len(items) == 0 {
		return nil, nil
	}
	seen := map[string]struct{}{}
	out := make([]string, 0, len(items))
	for _, item := range items {
		text, ok := item.(string)
		if !ok {
			return nil, &ValidationError{Message: "allowed_channels 元素必须是字符串"}
		}
		cid := strings.ToLower(strings.TrimSpace(text))
		if cid == "" {
			return nil, &ValidationError{Message: "allowed_channels 包含空白渠道名"}
		}
		if !IsRetainedChannelID(cid) {
			return nil, &ValidationError{Message: fmt.Sprintf("allowed_channels 包含不支持或已移除的渠道：%s", cid)}
		}
		if reg != nil {
			if _, exists := reg.Get(cid); !exists {
				return nil, &ValidationError{Message: fmt.Sprintf("allowed_channels 包含未知渠道：%s", cid)}
			}
		}
		if _, dup := seen[cid]; dup {
			continue
		}
		seen[cid] = struct{}{}
		out = append(out, cid)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

func isZeroEffectiveRestrictedScope(reg *channels.Registry, raw any) bool {
	display := NormalizeScopeForDisplay(reg, raw)
	return display != nil && len(display) == 0
}

func isExplicitEmptyScopeSlice(raw any) bool {
	switch typed := raw.(type) {
	case []any:
		return len(typed) == 0
	case []string:
		return len(typed) == 0
	default:
		return false
	}
}

func effectiveItemID(item map[string]any) string {
	if item == nil {
		return ""
	}
	if id := authString(item["id"]); id != "" {
		return id
	}
	if h := authString(item["key_hash"]); h != "" {
		return keyIDFromStoredHash(h)
	}
	return ""
}

func indexAPIKey(items []map[string]any, keyID string) int {
	for i, item := range items {
		if item == nil {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(authString(item["role"])), legacyAdminRole) {
			continue
		}
		if authString(item["key_hash"]) == "" {
			continue
		}
		if effectiveItemID(item) == keyID {
			return i
		}
	}
	return -1
}

func fingerprint(actor, op string, payload map[string]any) string {
	sum, err := jsonio.Checksum(map[string]any{"actor": actor, "op": op, "payload": payload})
	if err != nil {
		return fmt.Sprintf("%s:%s", actor, op)
	}
	return sum
}

func scopeFingerprintValue(raw any) any {
	if raw == nil {
		return nil
	}
	var items []string
	seen := map[string]struct{}{}
	appendDedupe := func(s string) {
		cid := strings.ToLower(strings.TrimSpace(s))
		if cid == "" {
			return
		}
		if _, dup := seen[cid]; dup {
			return
		}
		seen[cid] = struct{}{}
		items = append(items, cid)
	}
	switch typed := raw.(type) {
	case []any:
		for _, item := range typed {
			appendDedupe(asAuthString(item))
		}
	case []string:
		for _, item := range typed {
			appendDedupe(item)
		}
	default:
		return raw
	}
	if len(items) == 0 {
		return nil
	}
	return items
}

func ipListFingerprintValue(entries []string) any {
	if len(entries) == 0 {
		return nil
	}
	if norm, err := NormalizeIPListEntries(entries); err == nil {
		if len(norm) == 0 {
			return nil
		}
		return norm
	}
	return cloneStringSlice(entries)
}

func patchFingerprintValue(patch APIKeyPatch) map[string]any {
	out := map[string]any{}
	if patch.HasField("name") && patch.Name != nil {
		out["name"] = strings.TrimSpace(*patch.Name)
	}
	if patch.HasField("enabled") && patch.Enabled != nil {
		out["enabled"] = *patch.Enabled
	}
	if patch.HasField("allowed_channels") {
		out["allowed_channels"] = scopeFingerprintValue(patch.Scope)
	}
	if patch.HasField("allowed_routes") {
		out["allowed_routes"] = scopeFingerprintValue(patch.AllowedRoutes)
	}
	if patch.HasField("ip_allow") {
		out["ip_allow"] = ipListFingerprintValue(patch.IPAllow)
	}
	if patch.HasField("ip_deny") {
		out["ip_deny"] = ipListFingerprintValue(patch.IPDeny)
	}
	return out
}

func cloneAuthItem(item map[string]any) map[string]any {
	if item == nil {
		return map[string]any{}
	}
	raw, err := json.Marshal(item)
	if err != nil {
		out := make(map[string]any, len(item))
		for key, value := range item {
			out[key] = value
		}
		return out
	}
	var out map[string]any
	if err := jsonio.Unmarshal(raw, &out); err != nil || out == nil {
		return map[string]any{}
	}
	return out
}

func cloneAuthItems(items []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		out = append(out, cloneAuthItem(item))
	}
	return out
}

func readAuthKeysRaw(path string) (any, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var payload any
	if err := jsonio.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	return payload, nil
}

func readAuthKeysSnapshot(path string) (payload any, exists bool, err error) {
	status, readErr := jsonio.ReadJSON(path, &payload)
	if readErr == nil {
		if _, decodeErr := decodeAuthKeysItems(payload); decodeErr != nil {
			if status.Recovered {
				return nil, false, decodeErr
			}
			bakPayload, bakOK, bakErr := readBackupAuthKeysSnapshot(path)
			if bakErr != nil {
				return nil, false, bakErr
			}
			if bakOK {
				return bakPayload, true, nil
			}
			return nil, false, decodeErr
		}
		return payload, true, nil
	}
	if jsonio.IsReadNotExist(readErr) {
		return nil, false, nil
	}
	return nil, false, fmt.Errorf("api_keys: snapshot failed: %w", readErr)
}

func readBackupAuthKeysSnapshot(path string) (payload any, ok bool, err error) {
	bakPath := jsonio.BackupPath(path)
	raw, readErr := os.ReadFile(bakPath)
	if readErr != nil {
		if errors.Is(readErr, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, readErr
	}
	var bakPayload any
	if err := jsonio.Unmarshal(raw, &bakPayload); err != nil {
		return nil, false, nil
	}
	if _, decodeErr := decodeAuthKeysItems(bakPayload); decodeErr != nil {
		return nil, false, nil
	}
	return bakPayload, true, nil
}

func (r *APIKeyRepository) restoreSnapshotLocked(path string, prevRaw any, prevExists bool) error {
	restoreCtx, cancel := context.WithTimeout(context.Background(), authRestoreTimeout)
	defer cancel()
	err := restoreAuthKeys(restoreCtx, path, prevRaw, prevExists)
	if err != nil {
		r.unavailableErr = fmt.Errorf("snapshot restore failed: %w", err)
	}
	return err
}

func restoreAuthKeys(ctx context.Context, path string, prevRaw any, prevExists bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !prevExists {
		primaryErr := os.Remove(path)
		if primaryErr != nil && !errors.Is(primaryErr, os.ErrNotExist) {
			return fmt.Errorf("remove primary: %w", primaryErr)
		}
		backupErr := os.Remove(path + ".bak")
		if backupErr != nil && !errors.Is(backupErr, os.ErrNotExist) {
			return fmt.Errorf("remove backup: %w", backupErr)
		}
		return nil
	}
	return jsonio.WriteJSON(ctx, path, prevRaw, jsonio.WithBackup())
}

// generateRawKey 生成高熵随机独立应用密钥：`sk-` + 32 位 base64url。
func generateRawKey() string {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "sk-" + strings.TrimRight(base64.URLEncoding.EncodeToString(
			[]byte(fmt.Sprintf("%d-%d", time.Now().UnixNano(), rawKeyFallback.Add(1)))), "=")
	}
	return "sk-" + base64.RawURLEncoding.EncodeToString(buf)
}

var rawKeyFallback atomic.Uint64

// generateKeyID 生成 12 位十六进制稳定密钥 ID。
func generateKeyID() string {
	buf := make([]byte, 6)
	if _, err := rand.Read(buf); err != nil {
		return hex.EncodeToString([]byte(fmt.Sprintf("%d", time.Now().UnixNano())))[:12]
	}
	return hex.EncodeToString(buf)
}

func nowISO() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.999999-07:00")
}

var _ KeyRepository = (*APIKeyRepository)(nil)
