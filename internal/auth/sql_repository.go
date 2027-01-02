package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/storage"
	"gorm.io/gorm"
)

// SQLKeyRepositoryOptions 配置基于 SQLStore 的无角色应用 API Key 仓库。
type SQLKeyRepositoryOptions struct {
	Store          *storage.SQLStore
	Registry       *channels.Registry
	IsAdminSecret  func(string) bool
	OnPolicyChange func()
}

type sqlKeyCacheSnapshot struct {
	generation uint64
	items      []map[string]any
	byHash     map[string]map[string]any
	byID       map[string]map[string]any
	loadErr    error
}

// SQLKeyRepository 是基于 *storage.SQLStore（jm_auth_keys + jm_domain_meta）的无角色独立应用 API Key 仓库：
//   - 高频鉴权路径（LookupAuthKeyByHash / LookupByRawKey / LoadAuthKeys）命中原子不可变内存快照，实现无锁 O(1) 查键；
//   - 所有管理写操作（Create / Update / Rotate / Delete）均在短事务内校验持久化 generation CAS 并原子推进版本；
//   - 写操作提交后同步更新原子快照并回调 onPolicyChange 刷新双层 IP 访问控制策略快照；
//   - 严禁在错误、日志、List 投影或内存幂等记录中缓存或泄露明文 API Key。
type SQLKeyRepository struct {
	store         *storage.SQLStore
	registry      *channels.Registry
	isAdminSecret func(string) bool

	callbackMu     sync.RWMutex
	onPolicyChange func()

	mu        sync.Mutex
	gen       atomic.Uint64
	idem      map[string]keyIdemRecord
	idemOrder []string

	cache atomic.Pointer[sqlKeyCacheSnapshot]
}

// NewSQLKeyRepository 构造 SQL 持久化应用 API Key 仓库并立即预热原子快照与持久化 generation。
func NewSQLKeyRepository(opts SQLKeyRepositoryOptions) *SQLKeyRepository {
	r := &SQLKeyRepository{
		store:          opts.Store,
		registry:       opts.Registry,
		isAdminSecret:  opts.IsAdminSecret,
		onPolicyChange: opts.OnPolicyChange,
		idem:           make(map[string]keyIdemRecord),
	}
	if opts.Store == nil {
		r.cache.Store(&sqlKeyCacheSnapshot{
			loadErr: errors.New("auth: nil sql store for key repository"),
		})
		return r
	}
	_ = r.Reload(context.Background())
	return r
}

// SetOnPolicyChange 动态注册或替换密钥变更后的策略刷新回调（供组合根解耦装配顺序）。
func (r *SQLKeyRepository) SetOnPolicyChange(fn func()) {
	if r == nil {
		return
	}
	r.callbackMu.Lock()
	r.onPolicyChange = fn
	r.callbackMu.Unlock()
}

func (r *SQLKeyRepository) getOnPolicyChange() func() {
	if r == nil {
		return nil
	}
	r.callbackMu.RLock()
	fn := r.onPolicyChange
	r.callbackMu.RUnlock()
	return fn
}

// LoadAuthKeys 实现 KeySource 只读接口，直接从原子内存快照返回只读副本（零数据库查询）。
func (r *SQLKeyRepository) LoadAuthKeys() []map[string]any {
	if r == nil {
		return nil
	}
	snap := r.cache.Load()
	if snap == nil {
		_ = r.Reload(context.Background())
		snap = r.cache.Load()
	}
	if snap == nil || snap.loadErr != nil {
		return nil
	}
	out := make([]map[string]any, 0, len(snap.items))
	for _, item := range snap.items {
		out = append(out, cloneAuthItemFast(item))
	}
	return out
}

// LookupAuthKeyByHash 实现 FastKeyLookup，以 O(1) 无锁方式按 key_hash 查找密钥记录。
// 若底层持久化缓存损坏或加载失败，严格 fail-closed 返回错误。
func (r *SQLKeyRepository) LookupAuthKeyByHash(ctx context.Context, keyHash string) (map[string]any, bool, error) {
	if r == nil || r.store == nil {
		return nil, false, errors.New("auth: nil sql key repository")
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
	}
	candidate := strings.TrimSpace(keyHash)
	if candidate == "" {
		return nil, false, nil
	}
	snap := r.cache.Load()
	if snap == nil {
		if err := r.Reload(ctx); err != nil {
			return nil, false, err
		}
		snap = r.cache.Load()
	}
	if snap == nil {
		return nil, false, errors.New("auth: sql key cache not initialized")
	}
	if snap.loadErr != nil {
		return nil, false, fmt.Errorf("auth: sql key repository unavailable: %w", snap.loadErr)
	}
	item, ok := snap.byHash[candidate]
	if !ok || item == nil {
		return nil, false, nil
	}
	storedHash := strings.TrimSpace(asAuthString(item["key_hash"]))
	if !equalText(storedHash, candidate) {
		return nil, false, nil
	}
	return cloneAuthItemFast(item), true, nil
}

// LookupByRawKey 按完整明文应用密钥执行 O(1) 哈希查找（绝不在任何错误或日志中泄露明文密钥）。
func (r *SQLKeyRepository) LookupByRawKey(ctx context.Context, rawKey string) (map[string]any, bool, error) {
	trimmed := strings.TrimSpace(rawKey)
	if trimmed == "" {
		return nil, false, nil
	}
	return r.LookupAuthKeyByHash(ctx, HashKey(trimmed))
}

// LookupByID 按稳定不透明 key_id 执行 O(1) 缓存查找。
func (r *SQLKeyRepository) LookupByID(ctx context.Context, keyID string) (map[string]any, bool, error) {
	if r == nil || r.store == nil {
		return nil, false, errors.New("auth: nil sql key repository")
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
	}
	id := strings.TrimSpace(keyID)
	if id == "" {
		return nil, false, nil
	}
	snap := r.cache.Load()
	if snap == nil {
		if err := r.Reload(ctx); err != nil {
			return nil, false, err
		}
		snap = r.cache.Load()
	}
	if snap == nil {
		return nil, false, errors.New("auth: sql key cache not initialized")
	}
	if snap.loadErr != nil {
		return nil, false, fmt.Errorf("auth: sql key repository unavailable: %w", snap.loadErr)
	}
	item, ok := snap.byID[id]
	if !ok || item == nil {
		return nil, false, nil
	}
	return cloneAuthItemFast(item), true, nil
}

// Generation 返回当前应用密钥域持久化单调 generation。
func (r *SQLKeyRepository) Generation() uint64 {
	if r == nil {
		return 0
	}
	return r.gen.Load()
}

// Reload 从 SQL 重新加载全部应用密钥与持久化 generation，清空过期内存幂等记录，
// 原子替换缓存并触发 onPolicyChange（常用于启动预热与备份覆盖恢复后同步刷新）。
func (r *SQLKeyRepository) Reload(ctx context.Context) error {
	if r == nil || r.store == nil {
		return errors.New("auth: nil sql key repository")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cb, err := func() (func(), error) {
		r.mu.Lock()
		defer r.mu.Unlock()

		// 覆盖恢复或显式全量重载后清空进程内幂等表，防止恢复前旧幂等记录污染新时间线。
		r.idem = make(map[string]keyIdemRecord)
		r.idemOrder = nil

		snap, loadErr := r.loadSnapshotFromDB(ctx)
		if loadErr != nil {
			r.cache.Store(&sqlKeyCacheSnapshot{loadErr: loadErr})
			return nil, loadErr
		}
		r.gen.Store(snap.generation)
		r.cache.Store(snap)
		return r.getOnPolicyChange(), nil
	}()
	if err != nil {
		return err
	}
	if cb != nil {
		cb()
	}
	return nil
}

// List 从 SQL 读取最新应用密钥列表并返回脱敏公开投影与持久化 generation。
func (r *SQLKeyRepository) List(ctx context.Context) ([]map[string]any, uint64, error) {
	if r == nil || r.store == nil {
		return nil, 0, errors.New("auth: nil sql key repository")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	snap, err := r.loadSnapshotFromDB(ctx)
	if err != nil {
		r.cache.Store(&sqlKeyCacheSnapshot{loadErr: err})
		return nil, r.gen.Load(), err
	}
	r.gen.Store(snap.generation)
	r.cache.Store(snap)
	return r.publicItemsFrom(snap.items), snap.generation, nil
}

// Create 创建一把新的无角色独立应用 API Key（可选附带 ip_allow / ip_deny）。
// 完整明文密钥仅在本次首次成功响应的 Result.RawKey 返回一次，绝不落库明文或写入日志/幂等缓存。
func (r *SQLKeyRepository) Create(ctx context.Context, input APIKeyCreate, meta DomainWriteMeta, actor Actor) (APIKeyResult, error) {
	if r == nil || r.store == nil {
		return APIKeyResult{}, errors.New("auth: nil sql key repository")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return APIKeyResult{}, err
	}

	result, cb, err := func() (APIKeyResult, func(), error) {
		r.mu.Lock()
		defer r.mu.Unlock()

		if err := ctx.Err(); err != nil {
			return APIKeyResult{}, nil, err
		}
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
			return APIKeyResult{}, nil, err
		} else if rec != nil {
			return APIKeyResult{}, nil, &SecretReplayUnavailableError{CurrentGeneration: r.gen.Load()}
		}

		var (
			nextSnap *sqlKeyCacheSnapshot
			res      APIKeyResult
			rawKey   string
			keyHash  string
		)
		txErr := r.store.WithTx(ctx, func(tx *gorm.DB) error {
			prevGen, err := readDomainGenerationTx(tx, storage.DomainAuthKeys)
			if err != nil {
				return err
			}
			if meta.ExpectedGeneration != nil && *meta.ExpectedGeneration != prevGen {
				return &GenerationConflictError{
					Domain:   "api_keys",
					Expected: *meta.ExpectedGeneration,
					Current:  prevGen,
				}
			}

			rows, items, err := loadAllAuthKeyRowsTx(tx)
			if err != nil {
				return err
			}
			name, err := buildSQLKeyName(items, input.Name, "")
			if err != nil {
				return err
			}
			scope, err := ValidateAllowedChannels(r.registry, input.AllowedChannels)
			if err != nil {
				return err
			}
			routes, err := NormalizeAllowedRoutes(input.AllowedRoutes)
			if err != nil {
				return err
			}
			ipRule, err := NormalizeIPListRule(IPListRule{Allow: input.IPAllow, Deny: input.IPDeny})
			if err != nil {
				return err
			}
			rawKey, keyHash, err = r.generateSQLKeyHash(items, "")
			if err != nil {
				return err
			}
			keyID := generateUniqueSQLKeyID(items)
			now := time.Now().UTC()
			nowMs := now.UnixMilli()
			createdAtStr := now.Format("2006-01-02T15:04:05.999999-07:00")

			scopeJSON, err := encodeOptionalStringSliceJSON(scope)
			if err != nil {
				return err
			}
			routesJSON, err := encodeOptionalStringSliceJSON(routes)
			if err != nil {
				return err
			}
			allowJSON, err := encodeJSONText(cloneNonNilStringSlice(ipRule.Allow))
			if err != nil {
				return err
			}
			denyJSON, err := encodeJSONText(cloneNonNilStringSlice(ipRule.Deny))
			if err != nil {
				return err
			}
			extraJSON, err := encodeJSONText(map[string]any{
				"created_at": createdAtStr,
			})
			if err != nil {
				return err
			}

			row := storage.AuthKeyRow{
				KeyID:               keyID,
				KeyHash:             keyHash,
				KeyPrefix:           MaskKeyPrefix(rawKey),
				Name:                name,
				Enabled:             enabled,
				AllowedChannelsJSON: scopeJSON,
				AllowedRoutesJSON:   routesJSON,
				IPAllowJSON:         allowJSON,
				IPDenyJSON:          denyJSON,
				ExtraJSON:           extraJSON,
				Version:             1,
				CreatedAtMs:         nowMs,
				UpdatedAtMs:         nowMs,
			}
			if err := tx.Create(&row).Error; err != nil {
				return err
			}
			genPrev, nextGen, err := r.store.NextDomainGeneration(tx, storage.DomainAuthKeys, nowMs)
			if err != nil {
				return err
			}
			if genPrev != prevGen {
				return &GenerationConflictError{Domain: "api_keys", Expected: prevGen, Current: genPrev}
			}

			newItem, err := authRowToItem(row)
			if err != nil {
				return err
			}
			nextItems := make([]map[string]any, 0, len(rows)+1)
			nextItems = append(nextItems, items...)
			nextItems = append(nextItems, newItem)
			nextSnap = buildSQLKeyCacheSnapshot(nextGen, nextItems)

			res = APIKeyResult{
				Item:               PublicAPIKey(r.registry, newItem),
				Items:              r.publicItemsFrom(nextItems),
				RawKey:             rawKey,
				Generation:         nextGen,
				CurrentGeneration:  nextGen,
				PreviousGeneration: prevGen,
			}
			// 同事务写入脱敏审计行：绝不落库 rawKey 与 keyHash。
			return storage.RunTxAudit(ctx, tx, storage.TxAuditDetail{
				TargetType:  "api_key",
				TargetID:    keyID,
				TargetLabel: name,
				ScopeKind:   "single",
				Diff: map[string]any{
					"name":             name,
					"enabled":          enabled,
					"key_prefix":       row.KeyPrefix,
					"allowed_channels": scope,
					"allowed_routes":   routes,
					"ip_allow":         cloneNonNilStringSlice(ipRule.Allow),
					"ip_deny":          cloneNonNilStringSlice(ipRule.Deny),
				},
				Summary: fmt.Sprintf("创建应用 API 密钥 %s", name),
			})
		})
		if txErr != nil {
			return APIKeyResult{}, nil, sanitizeKeyWriteError(txErr, rawKey, keyHash)
		}

		r.gen.Store(nextSnap.generation)
		r.cache.Store(nextSnap)
		r.recordIdemLocked(idemKey, actor.ID, fp, res)
		return res, r.getOnPolicyChange(), nil
	}()
	if err != nil {
		return APIKeyResult{}, err
	}
	if cb != nil {
		cb()
	}
	return result, nil
}

// Update 按需修改指定应用密钥的 name、enabled、allowed_channels、allowed_routes、ip_allow、ip_deny。
// 显式在 patch.Fields 传入 ip_allow / ip_deny 空切片可清空对应名单；未传入则保持不变。
func (r *SQLKeyRepository) Update(ctx context.Context, keyID string, patch APIKeyPatch, meta DomainWriteMeta, actor Actor) (APIKeyResult, error) {
	if r == nil || r.store == nil {
		return APIKeyResult{}, errors.New("auth: nil sql key repository")
	}
	keyID = strings.TrimSpace(keyID)
	if keyID == "" {
		return APIKeyResult{}, &NotFoundError{Message: "指定的 API 密钥不存在，可能已被删除"}
	}
	if !patch.HasField("name") &&
		!patch.HasField("enabled") &&
		!patch.HasField("allowed_channels") &&
		!patch.HasField("allowed_routes") &&
		!patch.HasField("ip_allow") &&
		!patch.HasField("ip_deny") {
		return APIKeyResult{}, &ValidationError{Message: "还没有检测到改动，请修改后再保存"}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return APIKeyResult{}, err
	}

	result, cb, err := func() (APIKeyResult, func(), error) {
		r.mu.Lock()
		defer r.mu.Unlock()

		if err := ctx.Err(); err != nil {
			return APIKeyResult{}, nil, err
		}
		idemKey := strings.TrimSpace(meta.IdempotencyKey)
		fp := fingerprint(actor.ID, "update_key", map[string]any{
			"id":    keyID,
			"patch": patchFingerprintValue(patch),
		})
		if rec, err := r.checkIdemLocked(idemKey, actor.ID, fp); err != nil {
			return APIKeyResult{}, nil, err
		} else if rec != nil {
			replayed := cloneAPIKeyResult(rec.Result)
			replayed.Idempotent = true
			replayed.CurrentGeneration = r.gen.Load()
			return replayed, nil, nil
		}

		var (
			nextSnap *sqlKeyCacheSnapshot
			res      APIKeyResult
		)
		txErr := r.store.WithTx(ctx, func(tx *gorm.DB) error {
			prevGen, err := readDomainGenerationTx(tx, storage.DomainAuthKeys)
			if err != nil {
				return err
			}
			if meta.ExpectedGeneration != nil && *meta.ExpectedGeneration != prevGen {
				return &GenerationConflictError{
					Domain:   "api_keys",
					Expected: *meta.ExpectedGeneration,
					Current:  prevGen,
				}
			}

			rows, items, err := loadAllAuthKeyRowsTx(tx)
			if err != nil {
				return err
			}
			idx := -1
			for i, row := range rows {
				if strings.TrimSpace(row.KeyID) == keyID {
					idx = i
					break
				}
			}
			if idx < 0 {
				return &NotFoundError{Message: "指定的 API 密钥不存在，可能已被删除"}
			}

			targetRow := rows[idx]
			targetItem := items[idx]
			beforeName := strings.TrimSpace(targetRow.Name)
			beforeEnabled := targetRow.Enabled
			auditDiff := map[string]any{}
			nowMs := time.Now().UTC().UnixMilli()
			updates := map[string]any{
				"version":       targetRow.Version + 1,
				"updated_at_ms": nowMs,
			}

			if patch.HasField("name") && patch.Name != nil {
				name, err := buildSQLKeyName(items, *patch.Name, keyID)
				if err != nil {
					return err
				}
				targetRow.Name = name
				updates["name"] = name
				auditDiff["name"] = map[string]any{"before": beforeName, "after": name}
			}
			if patch.HasField("enabled") && patch.Enabled != nil {
				targetRow.Enabled = *patch.Enabled
				updates["enabled"] = *patch.Enabled
				auditDiff["enabled"] = map[string]any{"before": beforeEnabled, "after": *patch.Enabled}
			}
			if patch.HasField("allowed_channels") {
				if isZeroEffectiveRestrictedScope(r.registry, targetItem["allowed_channels"]) && isExplicitEmptyScopeSlice(patch.Scope) {
					return &ValidationError{Message: "该密钥原授权渠道均已下线，请显式指定有效保留渠道，或传 null 放开全部保留渠道"}
				}
				scope, err := ValidateAllowedChannels(r.registry, patch.Scope)
				if err != nil {
					return err
				}
				scopeJSON, err := encodeOptionalStringSliceJSON(scope)
				if err != nil {
					return err
				}
				targetRow.AllowedChannelsJSON = scopeJSON
				updates["allowed_channels_json"] = scopeJSON
				auditDiff["allowed_channels"] = map[string]any{"before": targetItem["allowed_channels"], "after": scope}
			}
			if patch.HasField("allowed_routes") {
				routes, err := NormalizeAllowedRoutes(patch.AllowedRoutes)
				if err != nil {
					return err
				}
				routesJSON, err := encodeOptionalStringSliceJSON(routes)
				if err != nil {
					return err
				}
				targetRow.AllowedRoutesJSON = routesJSON
				updates["allowed_routes_json"] = routesJSON
				auditDiff["allowed_routes"] = map[string]any{"before": targetItem["allowed_routes"], "after": routes}
			}
			if patch.HasField("ip_allow") {
				allow, err := normalizeIPListEntriesWithField("ip_allow", patch.IPAllow)
				if err != nil {
					return err
				}
				allowJSON, err := encodeJSONText(allow)
				if err != nil {
					return err
				}
				targetRow.IPAllowJSON = allowJSON
				updates["ip_allow_json"] = allowJSON
				auditDiff["ip_allow"] = map[string]any{"before": targetItem["ip_allow"], "after": allow}
			}
			if patch.HasField("ip_deny") {
				deny, err := normalizeIPListEntriesWithField("ip_deny", patch.IPDeny)
				if err != nil {
					return err
				}
				denyJSON, err := encodeJSONText(deny)
				if err != nil {
					return err
				}
				targetRow.IPDenyJSON = denyJSON
				updates["ip_deny_json"] = denyJSON
				auditDiff["ip_deny"] = map[string]any{"before": targetItem["ip_deny"], "after": deny}
			}

			updateRes := tx.Model(&storage.AuthKeyRow{}).
				Where("key_id = ? AND version = ?", keyID, targetRow.Version).
				Updates(updates)
			if updateRes.Error != nil {
				return updateRes.Error
			}
			if updateRes.RowsAffected != 1 {
				return &GenerationConflictError{Domain: "api_keys", Expected: prevGen, Current: prevGen}
			}
			targetRow.Version++
			targetRow.UpdatedAtMs = nowMs

			genPrev, nextGen, err := r.store.NextDomainGeneration(tx, storage.DomainAuthKeys, nowMs)
			if err != nil {
				return err
			}
			if genPrev != prevGen {
				return &GenerationConflictError{Domain: "api_keys", Expected: prevGen, Current: genPrev}
			}

			updatedItem, err := authRowToItem(targetRow)
			if err != nil {
				return err
			}
			items[idx] = updatedItem
			nextSnap = buildSQLKeyCacheSnapshot(nextGen, items)

			res = APIKeyResult{
				Item:               PublicAPIKey(r.registry, updatedItem),
				Items:              r.publicItemsFrom(items),
				Generation:         nextGen,
				CurrentGeneration:  nextGen,
				PreviousGeneration: prevGen,
			}
			return storage.RunTxAudit(ctx, tx, storage.TxAuditDetail{
				TargetType:  "api_key",
				TargetID:    keyID,
				TargetLabel: strings.TrimSpace(targetRow.Name),
				ScopeKind:   "single",
				Diff:        auditDiff,
				Summary:     fmt.Sprintf("更新应用 API 密钥 %s", strings.TrimSpace(targetRow.Name)),
			})
		})
		if txErr != nil {
			return APIKeyResult{}, nil, txErr
		}

		r.gen.Store(nextSnap.generation)
		r.cache.Store(nextSnap)
		r.recordIdemLocked(idemKey, actor.ID, fp, res)
		return res, r.getOnPolicyChange(), nil
	}()
	if err != nil {
		return APIKeyResult{}, err
	}
	if cb != nil {
		cb()
	}
	return result, nil
}

// Rotate 原子轮换指定应用密钥：严格保留 key_id、ip_allow、ip_deny、allowed_channels、allowed_routes、enabled、name，
// 仅更新 key_hash、key_prefix 与 rotated_at；旧凭据立即失效，新密钥明文仅返回一次。
func (r *SQLKeyRepository) Rotate(ctx context.Context, keyID string, meta DomainWriteMeta, actor Actor) (APIKeyResult, error) {
	if r == nil || r.store == nil {
		return APIKeyResult{}, errors.New("auth: nil sql key repository")
	}
	keyID = strings.TrimSpace(keyID)
	if keyID == "" {
		return APIKeyResult{}, &NotFoundError{Message: "指定的 API 密钥不存在，可能已被删除"}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return APIKeyResult{}, err
	}

	result, cb, err := func() (APIKeyResult, func(), error) {
		r.mu.Lock()
		defer r.mu.Unlock()

		if err := ctx.Err(); err != nil {
			return APIKeyResult{}, nil, err
		}
		idemKey := strings.TrimSpace(meta.IdempotencyKey)
		fp := fingerprint(actor.ID, "rotate_key", map[string]any{"id": keyID})
		if rec, err := r.checkIdemLocked(idemKey, actor.ID, fp); err != nil {
			return APIKeyResult{}, nil, err
		} else if rec != nil {
			return APIKeyResult{}, nil, &SecretReplayUnavailableError{CurrentGeneration: r.gen.Load()}
		}

		var (
			nextSnap *sqlKeyCacheSnapshot
			res      APIKeyResult
			rawKey   string
			newHash  string
		)
		txErr := r.store.WithTx(ctx, func(tx *gorm.DB) error {
			prevGen, err := readDomainGenerationTx(tx, storage.DomainAuthKeys)
			if err != nil {
				return err
			}
			if meta.ExpectedGeneration != nil && *meta.ExpectedGeneration != prevGen {
				return &GenerationConflictError{
					Domain:   "api_keys",
					Expected: *meta.ExpectedGeneration,
					Current:  prevGen,
				}
			}

			rows, items, err := loadAllAuthKeyRowsTx(tx)
			if err != nil {
				return err
			}
			idx := -1
			for i, row := range rows {
				if strings.TrimSpace(row.KeyID) == keyID {
					idx = i
					break
				}
			}
			if idx < 0 {
				return &NotFoundError{Message: "指定的 API 密钥不存在，可能已被删除"}
			}

			targetRow := rows[idx]
			oldPrefix := strings.TrimSpace(targetRow.KeyPrefix)
			rawKey, newHash, err = r.generateSQLKeyHash(items, targetRow.KeyHash)
			if err != nil {
				return err
			}
			now := time.Now().UTC()
			nowMs := now.UnixMilli()
			rotatedAtStr := now.Format("2006-01-02T15:04:05.999999-07:00")

			extra, err := decodeAuthExtraJSON(string(targetRow.ExtraJSON))
			if err != nil {
				return err
			}
			delete(extra, "role")
			if authString(extra["created_at"]) == "" && targetRow.CreatedAtMs > 0 {
				extra["created_at"] = time.UnixMilli(targetRow.CreatedAtMs).UTC().Format("2006-01-02T15:04:05.999999-07:00")
			}
			extra["rotated_at"] = rotatedAtStr
			extraJSON, err := encodeJSONText(extra)
			if err != nil {
				return err
			}
			newPrefix := MaskKeyPrefix(rawKey)

			updateRes := tx.Model(&storage.AuthKeyRow{}).
				Where("key_id = ? AND version = ?", keyID, targetRow.Version).
				Updates(map[string]any{
					"key_hash":      newHash,
					"key_prefix":    newPrefix,
					"extra_json":    extraJSON,
					"version":       targetRow.Version + 1,
					"updated_at_ms": nowMs,
				})
			if updateRes.Error != nil {
				return updateRes.Error
			}
			if updateRes.RowsAffected != 1 {
				return &GenerationConflictError{Domain: "api_keys", Expected: prevGen, Current: prevGen}
			}
			targetRow.KeyHash = newHash
			targetRow.KeyPrefix = newPrefix
			targetRow.ExtraJSON = extraJSON
			targetRow.Version++
			targetRow.UpdatedAtMs = nowMs

			genPrev, nextGen, err := r.store.NextDomainGeneration(tx, storage.DomainAuthKeys, nowMs)
			if err != nil {
				return err
			}
			if genPrev != prevGen {
				return &GenerationConflictError{Domain: "api_keys", Expected: prevGen, Current: genPrev}
			}

			rotatedItem, err := authRowToItem(targetRow)
			if err != nil {
				return err
			}
			items[idx] = rotatedItem
			nextSnap = buildSQLKeyCacheSnapshot(nextGen, items)

			res = APIKeyResult{
				Item:               PublicAPIKey(r.registry, rotatedItem),
				Items:              r.publicItemsFrom(items),
				RawKey:             rawKey,
				Generation:         nextGen,
				CurrentGeneration:  nextGen,
				PreviousGeneration: prevGen,
			}
			// 同事务写入脱敏轮换审计：严禁落库 rawKey 与 newHash。
			return storage.RunTxAudit(ctx, tx, storage.TxAuditDetail{
				TargetType:  "api_key",
				TargetID:    keyID,
				TargetLabel: strings.TrimSpace(targetRow.Name),
				ScopeKind:   "single",
				Diff: map[string]any{
					"credential": map[string]any{"changed": true},
					"key_prefix": map[string]any{"before": oldPrefix, "after": newPrefix},
				},
				Summary: fmt.Sprintf("轮换应用 API 密钥 %s", strings.TrimSpace(targetRow.Name)),
			})
		})
		if txErr != nil {
			return APIKeyResult{}, nil, sanitizeKeyWriteError(txErr, rawKey, newHash)
		}

		r.gen.Store(nextSnap.generation)
		r.cache.Store(nextSnap)
		r.recordIdemLocked(idemKey, actor.ID, fp, res)
		return res, r.getOnPolicyChange(), nil
	}()
	if err != nil {
		return APIKeyResult{}, err
	}
	if cb != nil {
		cb()
	}
	return result, nil
}

// Delete 删除指定的独立应用 API Key，推进持久化 generation 并刷新原子缓存与 IP 策略快照。
func (r *SQLKeyRepository) Delete(ctx context.Context, keyID string, meta DomainWriteMeta, actor Actor) (APIKeyResult, error) {
	if r == nil || r.store == nil {
		return APIKeyResult{}, errors.New("auth: nil sql key repository")
	}
	keyID = strings.TrimSpace(keyID)
	if keyID == "" {
		return APIKeyResult{}, &NotFoundError{Message: "指定的 API 密钥不存在，可能已被删除"}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return APIKeyResult{}, err
	}

	result, cb, err := func() (APIKeyResult, func(), error) {
		r.mu.Lock()
		defer r.mu.Unlock()

		if err := ctx.Err(); err != nil {
			return APIKeyResult{}, nil, err
		}
		idemKey := strings.TrimSpace(meta.IdempotencyKey)
		fp := fingerprint(actor.ID, "delete_key", map[string]any{"id": keyID})
		if rec, err := r.checkIdemLocked(idemKey, actor.ID, fp); err != nil {
			return APIKeyResult{}, nil, err
		} else if rec != nil {
			replayed := cloneAPIKeyResult(rec.Result)
			replayed.Idempotent = true
			replayed.CurrentGeneration = r.gen.Load()
			return replayed, nil, nil
		}

		var (
			nextSnap *sqlKeyCacheSnapshot
			res      APIKeyResult
		)
		txErr := r.store.WithTx(ctx, func(tx *gorm.DB) error {
			prevGen, err := readDomainGenerationTx(tx, storage.DomainAuthKeys)
			if err != nil {
				return err
			}
			if meta.ExpectedGeneration != nil && *meta.ExpectedGeneration != prevGen {
				return &GenerationConflictError{
					Domain:   "api_keys",
					Expected: *meta.ExpectedGeneration,
					Current:  prevGen,
				}
			}

			rows, items, err := loadAllAuthKeyRowsTx(tx)
			if err != nil {
				return err
			}
			idx := -1
			for i, row := range rows {
				if strings.TrimSpace(row.KeyID) == keyID {
					idx = i
					break
				}
			}
			if idx < 0 {
				return &NotFoundError{Message: "指定的 API 密钥不存在，可能已被删除"}
			}

			targetRow := rows[idx]
			nowMs := time.Now().UTC().UnixMilli()
			delRes := tx.Where("key_id = ? AND version = ?", keyID, targetRow.Version).Delete(&storage.AuthKeyRow{})
			if delRes.Error != nil {
				return delRes.Error
			}
			if delRes.RowsAffected != 1 {
				return &GenerationConflictError{Domain: "api_keys", Expected: prevGen, Current: prevGen}
			}

			genPrev, nextGen, err := r.store.NextDomainGeneration(tx, storage.DomainAuthKeys, nowMs)
			if err != nil {
				return err
			}
			if genPrev != prevGen {
				return &GenerationConflictError{Domain: "api_keys", Expected: prevGen, Current: genPrev}
			}

			nextItems := make([]map[string]any, 0, len(items)-1)
			for i, item := range items {
				if i == idx {
					continue
				}
				nextItems = append(nextItems, item)
			}
			nextSnap = buildSQLKeyCacheSnapshot(nextGen, nextItems)

			res = APIKeyResult{
				Items:              r.publicItemsFrom(nextItems),
				Deleted:            keyID,
				Generation:         nextGen,
				CurrentGeneration:  nextGen,
				PreviousGeneration: prevGen,
			}
			keyLabel := strings.TrimSpace(targetRow.Name)
			if keyLabel == "" {
				keyLabel = keyID
			}
			return storage.RunTxAudit(ctx, tx, storage.TxAuditDetail{
				TargetType:  "api_key",
				TargetID:    keyID,
				TargetLabel: keyLabel,
				ScopeKind:   "single",
				Scope: map[string]any{
					"key_name":   keyLabel,
					"key_prefix": strings.TrimSpace(targetRow.KeyPrefix),
					"enabled":    targetRow.Enabled,
				},
				Diff: map[string]any{
					"deleted": true,
				},
				Summary: fmt.Sprintf("删除应用 API 密钥 %s", keyLabel),
			})
		})
		if txErr != nil {
			return APIKeyResult{}, nil, txErr
		}

		r.gen.Store(nextSnap.generation)
		r.cache.Store(nextSnap)
		r.recordIdemLocked(idemKey, actor.ID, fp, res)
		return res, r.getOnPolicyChange(), nil
	}()
	if err != nil {
		return APIKeyResult{}, err
	}
	if cb != nil {
		cb()
	}
	return result, nil
}

func (r *SQLKeyRepository) loadSnapshotFromDB(ctx context.Context) (*sqlKeyCacheSnapshot, error) {
	var snap *sqlKeyCacheSnapshot
	err := r.store.WithTx(ctx, func(tx *gorm.DB) error {
		gen, err := readDomainGenerationTx(tx, storage.DomainAuthKeys)
		if err != nil {
			return err
		}
		_, items, err := loadAllAuthKeyRowsTx(tx)
		if err != nil {
			return err
		}
		snap = buildSQLKeyCacheSnapshot(gen, items)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return snap, nil
}

func (r *SQLKeyRepository) checkIdemLocked(key, actorID, fp string) (*keyIdemRecord, error) {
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

func (r *SQLKeyRepository) recordIdemLocked(idemKey, actorID, fp string, result APIKeyResult) {
	if idemKey == "" {
		return
	}
	stored := cloneAPIKeyResult(result)
	stored.RawKey = ""
	if r.idem == nil {
		r.idem = make(map[string]keyIdemRecord)
	}
	r.idem[idemKey] = keyIdemRecord{
		Actor:       actorID,
		Fingerprint: fp,
		Result:      stored,
	}
	r.idemOrder = append(r.idemOrder, idemKey)
	for len(r.idem) > authIdemMaxRecords && len(r.idemOrder) > 0 {
		oldest := r.idemOrder[0]
		r.idemOrder = r.idemOrder[1:]
		delete(r.idem, oldest)
	}
}

func cloneAPIKeyResult(in APIKeyResult) APIKeyResult {
	out := in
	if in.Item != nil {
		out.Item = cloneAuthItemFast(in.Item)
	}
	if in.Items != nil {
		items := make([]map[string]any, 0, len(in.Items))
		for _, item := range in.Items {
			items = append(items, cloneAuthItemFast(item))
		}
		out.Items = items
	}
	return out
}

func (r *SQLKeyRepository) publicItemsFrom(items []map[string]any) []map[string]any {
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

func (r *SQLKeyRepository) generateSQLKeyHash(items []map[string]any, disallowHash string) (string, string, error) {
	for {
		rawKey := generateRawKey()
		if r.isAdminSecret != nil && r.isAdminSecret(rawKey) {
			continue
		}
		keyHash := HashKey(rawKey)
		if disallowHash != "" && equalText(keyHash, disallowHash) {
			continue
		}
		collision := false
		for _, item := range items {
			if item == nil {
				continue
			}
			stored := strings.TrimSpace(asAuthString(item["key_hash"]))
			if stored != "" && equalText(stored, keyHash) {
				collision = true
				break
			}
		}
		if collision {
			continue
		}
		return rawKey, keyHash, nil
	}
}

func readDomainGenerationTx(tx *gorm.DB, domain string) (uint64, error) {
	var row storage.DomainMetaRow
	err := tx.Where("domain = ?", strings.ToLower(strings.TrimSpace(domain))).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return row.Generation, nil
}

func loadAllAuthKeyRowsTx(tx *gorm.DB) ([]storage.AuthKeyRow, []map[string]any, error) {
	var rows []storage.AuthKeyRow
	if err := tx.Order("created_at_ms ASC, seq_id ASC").Find(&rows).Error; err != nil {
		return nil, nil, err
	}
	items := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		item, err := authRowToItem(row)
		if err != nil {
			return nil, nil, err
		}
		items = append(items, item)
	}
	return rows, items, nil
}

func buildSQLKeyCacheSnapshot(gen uint64, items []map[string]any) *sqlKeyCacheSnapshot {
	clonedItems := make([]map[string]any, 0, len(items))
	byHash := make(map[string]map[string]any, len(items))
	byID := make(map[string]map[string]any, len(items))
	for _, item := range items {
		if item == nil {
			continue
		}
		copied := cloneAuthItemFast(item)
		clonedItems = append(clonedItems, copied)
		if h := strings.TrimSpace(asAuthString(copied["key_hash"])); h != "" {
			byHash[h] = copied
		}
		if id := effectiveItemID(copied); id != "" {
			byID[id] = copied
		}
	}
	return &sqlKeyCacheSnapshot{
		generation: gen,
		items:      clonedItems,
		byHash:     byHash,
		byID:       byID,
	}
}

func authRowToItem(row storage.AuthKeyRow) (map[string]any, error) {
	allowedChannels, err := decodeOptionalStringSliceJSON(string(row.AllowedChannelsJSON), "allowed_channels")
	if err != nil {
		return nil, fmt.Errorf("auth key %s: %w", row.KeyID, err)
	}
	allowedRoutes, err := decodeOptionalStringSliceJSON(string(row.AllowedRoutesJSON), "allowed_routes")
	if err != nil {
		return nil, fmt.Errorf("auth key %s: %w", row.KeyID, err)
	}
	ipAllow, err := decodeStrictIPListJSON(string(row.IPAllowJSON), true, "ip_allow")
	if err != nil {
		return nil, fmt.Errorf("auth key %s: %w", row.KeyID, err)
	}
	ipDeny, err := decodeStrictIPListJSON(string(row.IPDenyJSON), true, "ip_deny")
	if err != nil {
		return nil, fmt.Errorf("auth key %s: %w", row.KeyID, err)
	}
	extra, err := decodeAuthExtraJSON(string(row.ExtraJSON))
	if err != nil {
		return nil, fmt.Errorf("auth key %s: %w", row.KeyID, err)
	}

	createdAt := authString(extra["created_at"])
	if createdAt == "" && row.CreatedAtMs > 0 {
		createdAt = time.UnixMilli(row.CreatedAtMs).UTC().Format("2006-01-02T15:04:05.999999-07:00")
	}
	var rotatedAt any
	if v := authString(extra["rotated_at"]); v != "" {
		rotatedAt = v
	}
	var lastUsedAt any
	if v := authString(extra["last_used_at"]); v != "" {
		lastUsedAt = v
	}

	item := map[string]any{
		"id":               strings.TrimSpace(row.KeyID),
		"name":             strings.TrimSpace(row.Name),
		"key_hash":         strings.TrimSpace(row.KeyHash),
		"key_prefix":       strings.TrimSpace(row.KeyPrefix),
		"enabled":          row.Enabled,
		"allowed_channels": allowedChannels,
		"ip_allow":         ipAllow,
		"ip_deny":          ipDeny,
		"created_at":       createdAt,
		"rotated_at":       rotatedAt,
		"last_used_at":     lastUsedAt,
	}
	if len(allowedRoutes) > 0 {
		item["allowed_routes"] = allowedRoutes
	}
	return item, nil
}

func encodeOptionalStringSliceJSON(items []string) (storage.JSONText, error) {
	if items == nil {
		return storage.JSONText("null"), nil
	}
	return encodeJSONText(items)
}

func decodeOptionalStringSliceJSON(raw, field string) ([]string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "null" {
		return nil, nil
	}
	items, err := decodeStrictJSONArray(trimmed, false)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", field, err)
	}
	return items, nil
}

func decodeAuthExtraJSON(raw string) (map[string]any, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "null" {
		return map[string]any{}, nil
	}
	if trimmed[0] != '{' {
		return nil, errors.New("extra_json must be a JSON object")
	}
	var out map[string]any
	dec := json.NewDecoder(strings.NewReader(trimmed))
	if err := dec.Decode(&out); err != nil {
		return nil, fmt.Errorf("extra_json: %w", err)
	}
	if err := ensureNoTrailingJSON(dec); err != nil {
		return nil, fmt.Errorf("extra_json: %w", err)
	}
	if out == nil {
		return map[string]any{}, nil
	}
	delete(out, "role")
	return out, nil
}

func buildSQLKeyName(items []map[string]any, name, excludeID string) (string, error) {
	candidate := strings.TrimSpace(name)
	if candidate == "" {
		base := "应用密钥"
		if !sqlHasKeyName(items, base, excludeID) {
			return base, nil
		}
		for suffix := 2; ; suffix++ {
			cand := fmt.Sprintf("%s %d", base, suffix)
			if !sqlHasKeyName(items, cand, excludeID) {
				return cand, nil
			}
		}
	}
	if sqlHasKeyName(items, candidate, excludeID) {
		return "", &ValidationError{Message: "这个密钥名称已经在使用中了，请换一个更容易区分的名称"}
	}
	return candidate, nil
}

func sqlHasKeyName(items []map[string]any, name, excludeID string) bool {
	candidate := strings.TrimSpace(name)
	if candidate == "" {
		return false
	}
	for _, item := range items {
		if item == nil {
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

func generateUniqueSQLKeyID(items []map[string]any) string {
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

func cloneAuthItemFast(item map[string]any) map[string]any {
	if item == nil {
		return nil
	}
	out := make(map[string]any, len(item))
	for k, v := range item {
		switch typed := v.(type) {
		case []string:
			if typed == nil {
				out[k] = ([]string)(nil)
			} else {
				cp := make([]string, len(typed))
				copy(cp, typed)
				out[k] = cp
			}
		case []any:
			cp := make([]any, len(typed))
			copy(cp, typed)
			out[k] = cp
		default:
			out[k] = v
		}
	}
	return out
}

func sanitizeKeyWriteError(err error, secrets ...string) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, storage.ErrAuditIdempotencyConflict) {
		return fmt.Errorf("%w: %s", storage.ErrAuditIdempotencyConflict, storage.SanitizeDBError(err, secrets...))
	}
	if errors.Is(err, storage.ErrAuditUnavailable) {
		return fmt.Errorf("%w: %s", storage.ErrAuditUnavailable, storage.SanitizeDBError(err, secrets...))
	}
	// 领域错误保持原类型便于调用方 errors.As 精准映射 HTTP 状态码。
	var (
		genErr   *GenerationConflictError
		idemErr  *IdempotencyConflictError
		repErr   *SecretReplayUnavailableError
		nfErr    *NotFoundError
		valErr   *ValidationError
		unavErr  *KeyUnavailableError
	)
	if errors.As(err, &genErr) ||
		errors.As(err, &idemErr) ||
		errors.As(err, &repErr) ||
		errors.As(err, &nfErr) ||
		errors.As(err, &valErr) ||
		errors.As(err, &unavErr) {
		return err
	}
	msg := err.Error()
	for _, secret := range secrets {
		if secret != "" && strings.Contains(msg, secret) {
			msg = strings.ReplaceAll(msg, secret, "[REDACTED]")
		}
	}
	if msg != err.Error() {
		return errors.New(msg)
	}
	return err
}

var (
	_ KeyRepository = (*SQLKeyRepository)(nil)
	_ KeySource     = (*SQLKeyRepository)(nil)
	_ FastKeyLookup = (*SQLKeyRepository)(nil)
)
