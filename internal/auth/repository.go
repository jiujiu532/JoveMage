package auth

// 本文件实现 Phase C3a Auth Users 域写核心：auth_keys.json 的 create/update/delete，
// 走 auth_users mutex（每次写 reload 最新 auth_keys.json，保留 unknown 字段，写回
// {"items":[...]}）+ generation/idempotency + 原子写 + read-back/checksum +
// BackupError degraded，与 C1/C2 使用同一原子写边界。
//
// owner gate（active+go 且 flag 开启）由 internal/httpapi 在调用前通过
// control.Manager.WithWrite 统一施加；本包不依赖 control，保持低层可测试。
//
// 安全约束：
//   - 存储只保存 SHA-256 key_hash；明文 key 只在首次 create 成功响应返回一次，
//     幂等重放绝不返回明文 key（SecretReplayUnavailable）。
//   - idempotency record 只保存 actor、canonical fingerprint、public result 与
//     commit generation，不保存明文 key。
//   - create 固定 role=user；HTTP update/delete 只管理 role=user，外部预置 stored
//     admin 返回 NotFoundError（404）。repository 内部 mutation 保留 last-admin
//     防自锁不变量（checkLastAdminOnRemove），供未来受控 admin-key 入口复用。
//   - allowed_channels 三态：未传=不改、null/[]=全部、非空 list=小写去重；非空
//     list 中任何未知渠道整体拒绝（禁止静默扩大权限）。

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
	// authIdemMaxRecords 是 auth_users 域 idempotency 记录的 FIFO 上界。
	authIdemMaxRecords = 256
	// authRestoreTimeout 保证请求取消后仍有一个有界窗口恢复已经被替换的主文件。
	authRestoreTimeout = 5 * time.Second
)

// DomainWriteMeta 是 auth_users 写请求的控制元信息（不写入 auth_keys.json）。
type DomainWriteMeta struct {
	ExpectedGeneration *uint64
	IdempotencyKey     string
}

// Actor 标识发起写操作的调用方。
type Actor struct {
	ID string
}

// AuthUserCreate 是创建用户密钥的 DTO。AllowedChannels 为 nil 表示全部渠道。
type AuthUserCreate struct {
	Name            string
	AllowedChannels any
}

// AuthUserPatch 是更新用户密钥的 DTO；Fields 记录哪些字段显式提供（fields-present
// bitmap），未提供的字段保持原值。Scope 仅在 Fields["allowed_channels"] 时生效：
// nil=全部渠道，[]any=待校验白名单。
type AuthUserPatch struct {
	Fields  map[string]bool
	Name    *string
	Enabled *bool
	Key     *string
	Scope   any
}

// HasField 报告 patch 是否显式提供指定字段。
func (p AuthUserPatch) HasField(name string) bool {
	if p.Fields == nil {
		return false
	}
	return p.Fields[name]
}

// AuthUserResult 是一次 auth_users 写的结果投影。RawKey 仅首次 create 成功时返回；
// idempotency 记录与 replay 中 RawKey 始终为空。Generation 是本次/原提交的域
// generation，CurrentGeneration 是响应时域的当前 generation（避免 replay 后把旧
// generation 当作当前 fencing token）。
type AuthUserResult struct {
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
	return fmt.Sprintf("auth_users generation conflict: expected %d, current %d", e.Expected, e.Current)
}

// IdempotencyConflictError 表示同一 idempotency_key 已用于不同的请求。
type IdempotencyConflictError struct {
	Key string
}

func (e *IdempotencyConflictError) Error() string {
	return fmt.Sprintf("auth_users idempotency conflict: key %q was already used with a different request", e.Key)
}

// SecretReplayUnavailableError 表示对 secret-bearing create 的幂等重放：首次响应的
// 明文 key 未缓存，不能重放同一 raw key，客户端必须新建密钥。
type SecretReplayUnavailableError struct {
	CurrentGeneration uint64
}

func (e *SecretReplayUnavailableError) Error() string {
	return "auth_users: secret replay unavailable: raw key is not cached; create a new key"
}

// NotFoundError 表示要操作的 user key 不存在（对应 Python 404）。
type NotFoundError struct {
	Message string
}

func (e *NotFoundError) Error() string { return e.Message }

// ValidationError 表示业务校验失败（对应 Python ValueError → 400）。
type ValidationError struct {
	Message string
}

func (e *ValidationError) Error() string { return e.Message }

// AuthUsersRepository 是 C3a 组合根对 HTTP 暴露的写端口。
type AuthUsersRepository interface {
	List(context.Context) ([]map[string]any, uint64, error)
	Create(context.Context, AuthUserCreate, DomainWriteMeta, Actor) (AuthUserResult, error)
	Update(context.Context, string, AuthUserPatch, DomainWriteMeta, Actor) (AuthUserResult, error)
	Delete(context.Context, string, DomainWriteMeta, Actor) (AuthUserResult, error)
}

// authIdemRecord 记录 auth_users 域 idempotency_key 的绑定信息。Result 不得包含明文 key。
type authIdemRecord struct {
	Actor       string
	Fingerprint string
	Result      AuthUserResult
}

// AuthUserRepository 是 auth_keys.json 的读写仓库。并发写经 mu 串行；每次写先 reload
// 最新 raw，生成 candidate 后原子写 + read-back/checksum，成功后推进 gen。
// owner gate 由调用方（control.Manager.WithWrite）在 mu 外统一施加。若 reload/restore
// 发现不可恢复的数据损坏，仓库会持久 fail-closed，避免后续写以空列表覆盖既有 key。
type AuthUserRepository struct {
	path     string
	writer   storage.Writer
	reader   storage.Reader
	registry *channels.Registry
	adminKey func() string

	mu             sync.Mutex
	gen            uint64
	fence          *authFenceMarker
	idem           map[string]authIdemRecord
	idemOrder      []string
	unavailableErr error
}

// NewAuthUserRepository 构造 auth_users 仓库。authKeysPath 来自 storage.Writer.Paths()
// 的 auth keys 路径（与 reader 同源）；启动时恢复 durable generation/checksum 与
// credential-free idempotency。sidecar/journal 损坏或 data checksum 无法证明时 repository
// 保持可构造以便 HTTP 返回安全错误，但任何后续访问都 fail-closed。
func NewAuthUserRepository(writer storage.Writer, reader storage.Reader, authKeysPath string, registry *channels.Registry, adminKey func() string) *AuthUserRepository {
	repo := &AuthUserRepository{
		path:     authKeysPath,
		writer:   writer,
		reader:   reader,
		registry: registry,
		adminKey: adminKey,
		idem:     map[string]authIdemRecord{},
	}
	marker, err := loadAuthFence(authKeysPath)
	if err == nil {
		marker, err = recoverAuthFence(authKeysPath, marker)
	}
	if err != nil {
		repo.unavailableErr = err
		return repo
	}
	if marker == nil {
		return repo
	}
	checksum, err := authFenceChecksum(authKeysPath)
	if err != nil || checksum != marker.Checksum {
		repo.unavailableErr = errors.New("auth_users: generation checksum mismatch")
		return repo
	}
	repo.fence = marker
	repo.gen = marker.Generation
	for _, rec := range marker.Idempotency {
		result := rec.Result
		result.RawKey = ""
		repo.idem[rec.Key] = authIdemRecord{Actor: rec.Actor, Fingerprint: rec.Fingerprint, Result: result}
		repo.idemOrder = append(repo.idemOrder, rec.Key)
	}
	return repo
}

// Generation 返回当前 auth_users 域 generation（供错误响应与展示）。
func (r *AuthUserRepository) Generation() uint64 {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.gen
}

// List 返回全部 user key 的公开投影与当前 generation。
func (r *AuthUserRepository) List(ctx context.Context) ([]map[string]any, uint64, error) {
	if r == nil {
		return nil, 0, errors.New("auth: nil AuthUserRepository")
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

// Create 创建 role=user 密钥。raw key 仅在首次成功返回（idempotency replay 返回
// SecretReplayUnavailableError）。
func (r *AuthUserRepository) Create(ctx context.Context, input AuthUserCreate, meta DomainWriteMeta, actor Actor) (AuthUserResult, error) {
	if r == nil {
		return AuthUserResult{}, errors.New("auth: nil AuthUserRepository")
	}
	if err := ctx.Err(); err != nil {
		return AuthUserResult{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return AuthUserResult{}, err
	}
	items, err := r.reloadLocked()
	if err != nil {
		return AuthUserResult{}, err
	}
	prevGen := r.gen
	key := strings.TrimSpace(meta.IdempotencyKey)
	fp := fingerprint(actor.ID, "create_user", map[string]any{
		"name":  strings.TrimSpace(input.Name),
		"scope": scopeFingerprintValue(input.AllowedChannels),
	})
	if rec, err := r.checkIdemLocked(key, actor.ID, fp); err != nil {
		return AuthUserResult{}, err
	} else if rec != nil {
		// secret-bearing create 的 replay 不重放明文 key。
		return AuthUserResult{}, &SecretReplayUnavailableError{CurrentGeneration: r.gen}
	}
	if meta.ExpectedGeneration != nil && *meta.ExpectedGeneration != prevGen {
		return AuthUserResult{}, &GenerationConflictError{Domain: "auth_users", Expected: *meta.ExpectedGeneration, Current: prevGen}
	}
	name, err := r.buildNameLocked(items, input.Name, RoleUser, "")
	if err != nil {
		return AuthUserResult{}, err
	}
	scope, err := validateScope(r.registry, input.AllowedChannels)
	if err != nil {
		return AuthUserResult{}, err
	}
	rawKey, keyHash, err := r.generateKeyHashLocked(items)
	if err != nil {
		return AuthUserResult{}, err
	}
	item := map[string]any{
		"id":               generateKeyID(),
		"name":             name,
		"role":             RoleUser,
		"key_hash":         keyHash,
		"enabled":          true,
		"created_at":       nowISO(),
		"last_used_at":     nil,
		"allowed_channels": scope,
	}
	next := append(cloneAuthItems(items), item)
	result := AuthUserResult{
		Item:   PublicUserKey(r.registry, item),
		Items:  r.publicItemsFrom(next),
		RawKey: rawKey,
	}
	return r.commitLocked(ctx, next, prevGen, fp, key, actor.ID, result)
}

// Update 更新 role=user 密钥。patch 使用字段存在 bitmap，只覆盖显式提供的字段；
// 显式提供的 key 只保存 hash，响应不回显。
func (r *AuthUserRepository) Update(ctx context.Context, keyID string, patch AuthUserPatch, meta DomainWriteMeta, actor Actor) (AuthUserResult, error) {
	if r == nil {
		return AuthUserResult{}, errors.New("auth: nil AuthUserRepository")
	}
	keyID = strings.TrimSpace(keyID)
	if keyID == "" {
		return AuthUserResult{}, &NotFoundError{Message: "这条用户密钥不存在，可能已经被删除"}
	}
	if !patch.HasField("name") && !patch.HasField("enabled") && !patch.HasField("key") && !patch.HasField("allowed_channels") {
		return AuthUserResult{}, &ValidationError{Message: "还没有检测到改动，请修改后再保存"}
	}
	if err := ctx.Err(); err != nil {
		return AuthUserResult{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return AuthUserResult{}, err
	}
	items, err := r.reloadLocked()
	if err != nil {
		return AuthUserResult{}, err
	}
	prevGen := r.gen
	key := strings.TrimSpace(meta.IdempotencyKey)
	fp := fingerprint(actor.ID, "update_user", map[string]any{
		"id":    keyID,
		"patch": patchFingerprintValue(patch),
	})
	if rec, err := r.checkIdemLocked(key, actor.ID, fp); err != nil {
		return AuthUserResult{}, err
	} else if rec != nil {
		result := rec.Result
		result.Idempotent = true
		result.CurrentGeneration = r.gen
		return result, nil
	}
	if meta.ExpectedGeneration != nil && *meta.ExpectedGeneration != prevGen {
		return AuthUserResult{}, &GenerationConflictError{Domain: "auth_users", Expected: *meta.ExpectedGeneration, Current: prevGen}
	}
	idx := indexUserKey(items, keyID)
	if idx < 0 {
		return AuthUserResult{}, &NotFoundError{Message: "这条用户密钥不存在，可能已经被删除"}
	}
	next := cloneAuthItems(items)
	item := next[idx]
	if patch.HasField("name") && patch.Name != nil {
		name, err := r.buildNameLocked(items, *patch.Name, RoleUser, keyID)
		if err != nil {
			return AuthUserResult{}, err
		}
		item["name"] = name
	}
	if patch.HasField("enabled") && patch.Enabled != nil {
		item["enabled"] = *patch.Enabled
	}
	if patch.HasField("key") && patch.Key != nil {
		keyHash, err := r.buildKeyHashLocked(items, *patch.Key, keyID)
		if err != nil {
			return AuthUserResult{}, err
		}
		item["key_hash"] = keyHash
	}
	if patch.HasField("allowed_channels") {
		scope, err := validateScope(r.registry, patch.Scope)
		if err != nil {
			return AuthUserResult{}, err
		}
		item["allowed_channels"] = scope
	}
	next[idx] = item
	result := AuthUserResult{
		Item:  PublicUserKey(r.registry, item),
		Items: r.publicItemsFrom(next),
	}
	return r.commitLocked(ctx, next, prevGen, fp, key, actor.ID, result)
}

// Delete 删除 role=user 密钥。外部预置 stored admin（role != user）按 Python 返回
// NotFoundError；repository 保留 last-admin 防自锁不变量。
func (r *AuthUserRepository) Delete(ctx context.Context, keyID string, meta DomainWriteMeta, actor Actor) (AuthUserResult, error) {
	if r == nil {
		return AuthUserResult{}, errors.New("auth: nil AuthUserRepository")
	}
	keyID = strings.TrimSpace(keyID)
	if keyID == "" {
		return AuthUserResult{}, &NotFoundError{Message: "这条用户密钥不存在，可能已经被删除"}
	}
	if err := ctx.Err(); err != nil {
		return AuthUserResult{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return AuthUserResult{}, err
	}
	items, err := r.reloadLocked()
	if err != nil {
		return AuthUserResult{}, err
	}
	prevGen := r.gen
	key := strings.TrimSpace(meta.IdempotencyKey)
	fp := fingerprint(actor.ID, "delete_user", map[string]any{"id": keyID})
	if rec, err := r.checkIdemLocked(key, actor.ID, fp); err != nil {
		return AuthUserResult{}, err
	} else if rec != nil {
		result := rec.Result
		result.Idempotent = true
		result.CurrentGeneration = r.gen
		return result, nil
	}
	if meta.ExpectedGeneration != nil && *meta.ExpectedGeneration != prevGen {
		return AuthUserResult{}, &GenerationConflictError{Domain: "auth_users", Expected: *meta.ExpectedGeneration, Current: prevGen}
	}
	next := make([]map[string]any, 0, len(items))
	var removedItem map[string]any
	found := false
	for _, item := range items {
		if authString(item["id"]) == keyID && authRole(item["role"]) == RoleUser {
			found = true
			removedItem = item
			continue
		}
		next = append(next, item)
	}
	if !found {
		return AuthUserResult{}, &NotFoundError{Message: "这条用户密钥不存在，可能已经被删除"}
	}
	// last-admin 防自锁：仅当本次 mutation 实际移除了一个启用 admin 项时，剩余列表
	// 不得零启用 admin。C3 HTTP 只管理 role=user，不会触发；保留给未来受控 admin-key
	// 入口复用（checkLastAdminOnRemove 单独单测覆盖）。
	if isEnabledAdmin(removedItem) {
		if err := checkLastAdminOnRemove(next); err != nil {
			return AuthUserResult{}, err
		}
	}
	result := AuthUserResult{
		Items:   r.publicItemsFrom(next),
		Deleted: keyID,
	}
	return r.commitLocked(ctx, next, prevGen, fp, key, actor.ID, result)
}

// checkIdemLocked 检查幂等键：命中同 actor 同 fingerprint 返回命中记录，否则返回
// IdempotencyConflictError；key 为空返回 nil。
func (r *AuthUserRepository) checkIdemLocked(key, actorID, fp string) (*authIdemRecord, error) {
	if key == "" {
		return nil, nil
	}
	if rec, ok := r.idem[key]; ok {
		if rec.Actor == actorID && rec.Fingerprint == fp {
			copy := rec
			return &copy, nil
		}
		return nil, &IdempotencyConflictError{Key: key}
	}
	return nil, nil
}

// commitLocked 执行 auth_keys.json 的 durable fence 提交：写前 checksum fencing →
// prepared journal → 原子 data 写/read-back → generation sidecar → journal cleanup。主文件
// 替换成功但 `.bak` 失败时返回 degraded 结果；sidecar 或 journal 无法证明时 repository
// 永久 fail-closed。幂等记录永不包含 RawKey。
func (r *AuthUserRepository) commitLocked(ctx context.Context, next []map[string]any, prevGen uint64, fp, idemKey, actorID string, result AuthUserResult) (AuthUserResult, error) {
	if err := ctx.Err(); err != nil {
		return AuthUserResult{}, err
	}
	if r.writer == nil {
		return AuthUserResult{}, errors.New("auth: no auth_keys writer configured")
	}
	if strings.TrimSpace(r.path) == "" {
		return AuthUserResult{}, errors.New("auth: auth_keys path is empty")
	}
	prevRaw, prevExists, snapshotErr := readAuthKeysSnapshot(r.path)
	if snapshotErr != nil {
		return AuthUserResult{}, snapshotErr
	}
	prevChecksum := ""
	if prevExists {
		prevChecksum, snapshotErr = jsonio.Checksum(prevRaw)
		if snapshotErr != nil {
			return AuthUserResult{}, errors.New("auth_users: fencing checksum encode failed")
		}
	}
	if r.fence != nil && prevChecksum != r.fence.Checksum {
		return AuthUserResult{}, &StaleAuthKeysError{}
	}
	candidateChecksum, err := jsonio.Checksum(map[string]any{"items": next})
	if err != nil {
		return AuthUserResult{}, fmt.Errorf("auth_users: checksum encode: %w", err)
	}
	result.Generation = prevGen + 1
	result.CurrentGeneration = prevGen + 1
	result.PreviousGeneration = prevGen
	marker := r.nextFenceLocked(candidateChecksum, idemKey, actorID, fp, result)
	if err := persistAuthFenceJournal(ctx, r.path, prevChecksum, marker); err != nil {
		return AuthUserResult{}, err
	}
	journalPath := authFenceJournalPath(r.path)
	degraded := false
	if err := r.writer.SaveAuthKeys(ctx, next); err != nil {
		var backupErr *jsonio.BackupError
		if !errors.As(err, &backupErr) {
			if cleanupErr := removeAuthFenceJournal(journalPath); cleanupErr != nil {
				r.unavailableErr = errors.New("auth_users: generation journal cleanup failed")
			}
			return AuthUserResult{}, err
		}
		degraded = true
	}
	readback, readErr := readAuthKeysRaw(r.path)
	if readErr != nil {
		restoreErr := r.restoreSnapshotLocked(r.path, prevRaw, prevExists)
		if cleanupErr := removeAuthFenceJournal(journalPath); cleanupErr != nil {
			r.unavailableErr = errors.New("auth_users: generation journal cleanup failed")
		}
		return AuthUserResult{}, fmt.Errorf("auth_users: read-back failed after write: %w (restore: %v)", readErr, restoreErr)
	}
	readChecksum, err := jsonio.Checksum(readback)
	if err != nil {
		restoreErr := r.restoreSnapshotLocked(r.path, prevRaw, prevExists)
		if cleanupErr := removeAuthFenceJournal(journalPath); cleanupErr != nil {
			r.unavailableErr = errors.New("auth_users: generation journal cleanup failed")
		}
		return AuthUserResult{}, fmt.Errorf("auth_users: read-back checksum encode: %w (restore: %v)", err, restoreErr)
	}
	if candidateChecksum != readChecksum {
		restoreErr := r.restoreSnapshotLocked(r.path, prevRaw, prevExists)
		if cleanupErr := removeAuthFenceJournal(journalPath); cleanupErr != nil {
			r.unavailableErr = errors.New("auth_users: generation journal cleanup failed")
		}
		return AuthUserResult{}, fmt.Errorf("auth_users: read-back checksum mismatch: primary changed unexpectedly (restore: %v)", restoreErr)
	}
	if err := persistAuthFenceMarker(ctx, r.path, marker); err != nil {
		r.unavailableErr = errors.New("auth_users: generation marker persist failed")
		return AuthUserResult{}, &AuthFenceUnavailableError{Err: r.unavailableErr}
	}
	if err := removeAuthFenceJournal(journalPath); err != nil {
		r.unavailableErr = errors.New("auth_users: generation journal cleanup failed")
		return AuthUserResult{}, &AuthFenceUnavailableError{Err: r.unavailableErr}
	}
	r.gen = marker.Generation
	r.fence = &marker
	result.Degraded = degraded
	if idemKey != "" {
		stored := result
		stored.RawKey = ""
		if r.idem == nil {
			r.idem = map[string]authIdemRecord{}
		}
		r.idem[idemKey] = authIdemRecord{Actor: actorID, Fingerprint: fp, Result: stored}
		r.idemOrder = append(r.idemOrder, idemKey)
		r.trimIdem()
	}
	return result, nil
}

// nextFenceLocked 建立即将提交的 marker。调用方已持有 r.mu；记录按 FIFO 顺序裁剪，
// 并剥离 RawKey，防止 credential 进入 sidecar。
func (r *AuthUserRepository) nextFenceLocked(checksum, idemKey, actorID, fp string, result AuthUserResult) authFenceMarker {
	records := make([]authFenceIdemRecord, 0, len(r.idemOrder)+1)
	for _, key := range r.idemOrder {
		rec, ok := r.idem[key]
		if !ok {
			continue
		}
		stored := rec.Result
		stored.RawKey = ""
		records = append(records, authFenceIdemRecord{Key: key, Actor: rec.Actor, Fingerprint: rec.Fingerprint, Result: stored})
	}
	if idemKey != "" {
		stored := result
		stored.RawKey = ""
		records = append(records, authFenceIdemRecord{Key: idemKey, Actor: actorID, Fingerprint: fp, Result: stored})
	}
	if len(records) > authIdemMaxRecords {
		records = records[len(records)-authIdemMaxRecords:]
	}
	return authFenceMarker{
		SchemaVersion: authFenceSchema,
		Resource:      authFenceResource,
		Generation:    r.gen + 1,
		Checksum:      checksum,
		Idempotency:   records,
	}
}

func (r *AuthUserRepository) trimIdem() {
	if len(r.idem) <= authIdemMaxRecords {
		return
	}
	for len(r.idem) > authIdemMaxRecords && len(r.idemOrder) > 0 {
		oldest := r.idemOrder[0]
		r.idemOrder = r.idemOrder[1:]
		delete(r.idem, oldest)
	}
}

func (r *AuthUserRepository) unavailableLocked() error {
	if r == nil || r.unavailableErr == nil {
		return nil
	}
	return &AuthFenceUnavailableError{Err: r.unavailableErr}
}

// reloadLocked 每次写前严格读取最新 auth_keys.json（保留 unknown 字段）。主文件损坏时
// 可从 `.bak` 恢复读取；两者都不存在表示首次初始化，返回空列表；任一文件存在但两者
// 均不可解码时返回错误并 fail-closed，禁止把损坏数据静默当成空列表覆盖。
func (r *AuthUserRepository) reloadLocked() ([]map[string]any, error) {
	if err := r.unavailableLocked(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(r.path) == "" {
		return nil, errors.New("auth_users: auth_keys path is empty")
	}
	payload, exists, err := readAuthKeysSnapshot(r.path)
	if err != nil {
		return nil, fmt.Errorf("auth_users: reload failed: %w", err)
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
			return nil, errors.New("auth_users: auth_keys object must contain an items array")
		}
		rawItems = items
	default:
		return nil, errors.New("auth_users: auth_keys root must be an array or items object")
	}
	out := make([]map[string]any, 0, len(rawItems))
	for index, raw := range rawItems {
		item, ok := raw.(map[string]any)
		if !ok || item == nil {
			return nil, fmt.Errorf("auth_users: auth_keys item %d must be an object", index)
		}
		out = append(out, cloneAuthItem(item))
	}
	return out, nil
}

// publicItemsFrom 把全部 raw items 投影为公开 user items（跳过 role != user / 无 hash）。
func (r *AuthUserRepository) publicItemsFrom(items []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if item == nil {
			continue
		}
		if pub := PublicUserKey(r.registry, item); pub != nil {
			out = append(out, pub)
		}
	}
	return out
}

// buildNameLocked 对齐 Python _build_name_locked：空名生成默认名，重名按 role 拒绝。
func (r *AuthUserRepository) buildNameLocked(items []map[string]any, name, role, excludeID string) (string, error) {
	candidate := strings.TrimSpace(name)
	if candidate == "" {
		return r.buildDefaultNameLocked(items, role, excludeID), nil
	}
	if r.hasNameLocked(items, candidate, role, excludeID) {
		return "", &ValidationError{Message: "这个名称已经在使用中了，换一个更容易区分的名称吧"}
	}
	return candidate, nil
}

// buildDefaultNameLocked 对齐 Python _build_default_name_locked：base 名冲突时追加后缀。
func (r *AuthUserRepository) buildDefaultNameLocked(items []map[string]any, role, excludeID string) string {
	base := "普通用户"
	if authRole(role) == RoleAdmin {
		base = "管理员密钥"
	}
	if !r.hasNameLocked(items, base, role, excludeID) {
		return base
	}
	suffix := 2
	for {
		candidate := fmt.Sprintf("%s %d", base, suffix)
		if !r.hasNameLocked(items, candidate, role, excludeID) {
			return candidate
		}
		suffix++
	}
}

// hasNameLocked 检查 name 在指定 role 内是否已存在（排除 excludeID）。
func (r *AuthUserRepository) hasNameLocked(items []map[string]any, name, role, excludeID string) bool {
	candidate := strings.TrimSpace(name)
	if candidate == "" {
		return false
	}
	for _, item := range items {
		if item == nil {
			continue
		}
		if excludeID != "" && authString(item["id"]) == excludeID {
			continue
		}
		if role != "" && authRole(item["role"]) != authRole(role) {
			continue
		}
		if authString(item["name"]) == candidate {
			return true
		}
	}
	return false
}

// buildKeyHashLocked 校验管理员提供的新 key 并返回 SHA-256 hash：
// 非空、不与 legacy config auth-key 冲突、不与其它存储 key 冲突。
func (r *AuthUserRepository) buildKeyHashLocked(items []map[string]any, rawKey, excludeID string) (string, error) {
	candidate := strings.TrimSpace(rawKey)
	if candidate == "" {
		return "", &ValidationError{Message: "请输入新的专用密钥"}
	}
	adminKey := ""
	if r.adminKey != nil {
		adminKey = strings.TrimSpace(r.adminKey())
	}
	if adminKey != "" && equalText(candidate, adminKey) {
		return "", &ValidationError{Message: "这个密钥和管理员密钥冲突了，请换一个新的密钥"}
	}
	keyHash := HashKey(candidate)
	if r.hasKeyHashLocked(items, keyHash, excludeID) {
		return "", &ValidationError{Message: "这个专用密钥已经存在，请换一个新的密钥"}
	}
	return keyHash, nil
}

// hasKeyHashLocked 检查 key_hash 是否已被其它存储 key 使用（排除 excludeID）。
func (r *AuthUserRepository) hasKeyHashLocked(items []map[string]any, keyHash, excludeID string) bool {
	for _, item := range items {
		if item == nil {
			continue
		}
		if excludeID != "" && authString(item["id"]) == excludeID {
			continue
		}
		stored := strings.TrimSpace(asAuthString(item["key_hash"]))
		if stored != "" && equalText(stored, keyHash) {
			return true
		}
	}
	return false
}

// generateKeyHashLocked 生成一次性 raw key 与不冲突的 SHA-256 hash。
func (r *AuthUserRepository) generateKeyHashLocked(items []map[string]any) (string, string, error) {
	for {
		rawKey := generateRawKey()
		keyHash, err := r.buildKeyHashLocked(items, rawKey, "")
		if err == nil {
			return rawKey, keyHash, nil
		}
		// 极小概率 hash 冲突：重新生成。
		if _, ok := err.(*ValidationError); ok {
			continue
		}
		return "", "", err
	}
}

// validateScope 对齐 C3a 写入语义：nil/[] → nil（全部渠道）；非空 list 小写去重，
// 任何未知渠道整体拒绝（禁止静默丢弃后扩大为全部渠道）。
func validateScope(reg *channels.Registry, raw any) ([]string, error) {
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
		cid := strings.ToLower(strings.TrimSpace(asAuthString(item)))
		if cid == "" {
			return nil, &ValidationError{Message: "allowed_channels 包含空白渠道名"}
		}
		if reg != nil {
			if _, ok := reg.Get(cid); !ok {
				return nil, &ValidationError{Message: fmt.Sprintf("allowed_channels 包含未知渠道：%s", cid)}
			}
		}
		if _, exists := seen[cid]; exists {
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

// checkLastAdminOnRemove 是 last-admin 防自锁不变量：若本次 mutation 移除了一个
// 启用 admin 项，剩余列表不得零启用 admin。调用方只在 isEnabledAdmin(removedItem)
// 为真时调用；单独单测覆盖。
func checkLastAdminOnRemove(nextItems []map[string]any) error {
	enabledAdmins := 0
	for _, item := range nextItems {
		if isEnabledAdmin(item) {
			enabledAdmins++
		}
	}
	if enabledAdmins == 0 {
		return &ValidationError{Message: "不能删除最后一个管理员密钥"}
	}
	return nil
}

// isEnabledAdmin 报告 item 是否为启用 admin。
func isEnabledAdmin(item map[string]any) bool {
	return item != nil && authRole(item["role"]) == RoleAdmin && keyEnabled(item["enabled"])
}

// indexUserKey 返回 items 中 id 匹配且 role=user 的索引；不存在返回 -1。
func indexUserKey(items []map[string]any, keyID string) int {
	for i, item := range items {
		if item == nil {
			continue
		}
		if authString(item["id"]) == keyID && authRole(item["role"]) == RoleUser {
			return i
		}
	}
	return -1
}

// authRole 归一化 role 值（对齐 Python _clean(...).lower()）。
func authRole(value any) string {
	return strings.ToLower(strings.TrimSpace(asAuthString(value)))
}

// fingerprint 计算 auth_users 写 idempotency 的 canonical fingerprint。
func fingerprint(actor, op string, payload map[string]any) string {
	sum, err := jsonio.Checksum(map[string]any{"actor": actor, "op": op, "payload": payload})
	if err != nil {
		return fmt.Sprintf("%s:%s", actor, op)
	}
	return sum
}

// scopeFingerprintValue 把 allowed_channels 归一化为可序列化的 fingerprint 载荷，
// 保证 nil 与空 list 幂等指纹一致（两者都表示全部渠道）。
func scopeFingerprintValue(raw any) any {
	if raw == nil {
		return nil
	}
	var items []string
	switch typed := raw.(type) {
	case []any:
		for _, item := range typed {
			items = append(items, strings.ToLower(strings.TrimSpace(asAuthString(item))))
		}
	case []string:
		for _, item := range typed {
			items = append(items, strings.ToLower(strings.TrimSpace(item)))
		}
	default:
		return raw
	}
	if len(items) == 0 {
		return nil
	}
	return items
}

// patchFingerprintValue 把 update patch 归一化为可序列化的 fingerprint 载荷。
func patchFingerprintValue(patch AuthUserPatch) map[string]any {
	out := map[string]any{}
	if patch.HasField("name") && patch.Name != nil {
		out["name"] = strings.TrimSpace(*patch.Name)
	}
	if patch.HasField("enabled") && patch.Enabled != nil {
		out["enabled"] = *patch.Enabled
	}
	if patch.HasField("key") && patch.Key != nil {
		// 轮换 key 的 hash 进入 fingerprint；明文 key 本身不进入任何持久化记录。
		out["key_hash"] = HashKey(strings.TrimSpace(*patch.Key))
	}
	if patch.HasField("allowed_channels") {
		out["allowed_channels"] = scopeFingerprintValue(patch.Scope)
	}
	return out
}

// cloneAuthItem 深拷贝单条 raw item（保留 unknown 字段与 json.Number 精度）。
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

// cloneAuthItems 深拷贝整个 raw items 列表。
func cloneAuthItems(items []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		out = append(out, cloneAuthItem(item))
	}
	return out
}

// readAuthKeysRaw 只读 auth_keys.json 主文件（不做 `.bak` 兜底），用于写前快照与
// read-back/checksum 校验。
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

// readAuthKeysSnapshot 读取写前可恢复快照。主文件有效时使用主文件；主文件损坏或
// JSON 可解码但域形状非法、且 `.bak` 有效时使用备份；两者都不存在表示首次初始化
// （exists=false）。任何其它 ReadError 或「两者均坏」都必须 fail-closed，不能把
// 损坏数据当成空列表。
func readAuthKeysSnapshot(path string) (payload any, exists bool, err error) {
	status, readErr := jsonio.ReadJSON(path, &payload)
	if readErr == nil {
		if _, decodeErr := decodeAuthKeysItems(payload); decodeErr != nil {
			if status.Recovered {
				// 主文件与 `.bak` 都已尝试，形状仍非法 → fail-closed。
				return nil, false, decodeErr
			}
			// 主文件 JSON 可解码但域形状非法：按恢复契约回退 `.bak`。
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
	return nil, false, fmt.Errorf("auth_users: snapshot failed: %w", readErr)
}

// readBackupAuthKeysSnapshot 只读取 `.bak` 文件并做域形状校验。返回 ok=false 表示
// 备份缺失/不可解码/形状非法（调用方保留主文件形状错误并 fail-closed）。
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

// restoreSnapshotLocked 使用独立的有界 context 恢复写前快照，避免请求在主文件替换后
// 被取消时连带取消补偿。恢复失败会持久标记仓库 unavailable，后续写全部 fail-closed。
func (r *AuthUserRepository) restoreSnapshotLocked(path string, prevRaw any, prevExists bool) error {
	restoreCtx, cancel := context.WithTimeout(context.Background(), authRestoreTimeout)
	defer cancel()
	err := restoreAuthKeys(restoreCtx, path, prevRaw, prevExists)
	if err != nil {
		r.unavailableErr = fmt.Errorf("snapshot restore failed: %w", err)
	}
	return err
}

// restoreAuthKeys 用写前快照回写主文件；prevExists=false 表示写前文件与备份均不存在，
// 恢复为不存在（删除本次写产生的主文件与 .bak）。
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

// generateRawKey 对齐 Python secrets.token_urlsafe(24)：`sk-` + 32 位 base64url。
func generateRawKey() string {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "sk-" + strings.TrimRight(base64.URLEncoding.EncodeToString(
			[]byte(fmt.Sprintf("%d-%d", time.Now().UnixNano(), rawKeyFallback.Add(1)))), "=")
	}
	return "sk-" + base64.RawURLEncoding.EncodeToString(buf)
}

var rawKeyFallback atomic.Uint64

// generateKeyID 对齐 Python uuid.uuid4().hex[:12]：12 位十六进制。
func generateKeyID() string {
	buf := make([]byte, 6)
	if _, err := rand.Read(buf); err != nil {
		return hex.EncodeToString([]byte(fmt.Sprintf("%d", time.Now().UnixNano())))[:12]
	}
	return hex.EncodeToString(buf)
}

// nowISO 对齐 Python datetime.now(timezone.utc).isoformat()：UTC + `+00:00` 后缀，
// 微秒为 0 时省略小数部分。
func nowISO() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.999999-07:00")
}

var _ AuthUsersRepository = (*AuthUserRepository)(nil)
