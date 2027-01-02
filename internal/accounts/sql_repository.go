package accounts

// 本文件实现 P3-2b SQL Accounts & Account Groups 事务域（SQLAccountsDomain）及两个薄仓储包装：
//   - SQLAccountsRepository（实现 AccountRepository、AccountRefreshStore、AccountProbeRepository）
//   - SQLAccountGroupsRepository（实现 AccountGroupRepository）
//
// 架构不变量：
//   - 共享唯一 *storage.SQLStore（操作 jm_accounts、jm_account_groups、jm_domain_meta），
//     遵循短事务边界：所有数据库写入在 store.WithTx 内完成，严禁在事务内执行任何网络 I/O；
//   - 与旧版 AccountsDomain 严格保持一致：Accounts 与 AccountGroups 共享 DomainAccounts 单调
//     generation（持久化于 jm_domain_meta），共享进程内串行互斥锁与有界幂等键空间，同时在
//     jm_domain_meta 记录 account_groups 域更新；
//   - 锁序固定且单向：SQLAccountsDomain.mu -> SQLStore.WithTx（释放连接后）-> proxy.GroupRegistry -> Pool.mu；
//   - 每条行更新均带行级乐观并发控制（WHERE seq_id = ? AND version = ?，version 递增）；
//   - 稳定不透明 AccountID 与自增主键 SeqID 分离，AccountIDHash/GroupIDHash/TokenHash 采用
//     storage.HashKeySHA256 保证 SQLite/MySQL/PostgreSQL 三库大小写敏感唯一与索引检索；
//   - 管理员投影严格复用 storage.AdminProjectAccounts（仅暴露顶层四类上游凭据原文，代理密码与其余字段递归脱敏），
//     错误消息与幂等记录严禁包含原始凭据或代理密码；
//   - 只读查询（LoadRawAccounts / LoadAccountGroups / SyncPoolFromDB）原样暴露真实数据库错误，
//     绝不以空切片遮蔽底层故障。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/storage"
)

// SQLAccountsDomain 是基于 *storage.SQLStore 的账号与账号组共享事务域。
// 组合根只创建一个实例，再分别传给 NewSQLAccountsRepository 与 NewSQLAccountGroupsRepository。
type SQLAccountsDomain struct {
	store       *storage.SQLStore
	configStore *config.Store
	channels    *channels.Registry
	registry    *proxy.GroupRegistry
	pool        *Pool

	mu             sync.Mutex
	gen            uint64
	idem           map[string]accountIdemRecord
	idemOrder      []string
	unavailableErr error
}

// SQLAccountsRepository 是基于 SQLAccountsDomain 的账号域仓储（实现 AccountRepository /
// AccountRefreshStore / AccountProbeRepository）。
type SQLAccountsRepository struct {
	*SQLAccountsDomain
}

// SQLAccountGroupsRepository 是基于 SQLAccountsDomain 的账号分组仓储（实现 AccountGroupRepository）。
type SQLAccountGroupsRepository struct {
	*SQLAccountsDomain
}

// NewSQLAccountsDomain 构造 SQL 账号与账号组共享事务域：
//   - 自动从 jm_domain_meta 预热当前持久化的 accounts 域 generation；
//   - 当 pool 与 store 均非空时自动绑定 VerificationPersister 回调，确保人工验证暂停状态落库。
func NewSQLAccountsDomain(store *storage.SQLStore, registry *proxy.GroupRegistry, pool *Pool) *SQLAccountsDomain {
	d := &SQLAccountsDomain{
		store:    store,
		channels: channels.Default(),
		registry: registry,
		pool:     pool,
		idem:     map[string]accountIdemRecord{},
	}
	if store != nil && store.DB() != nil {
		initCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		if gen, err := store.GetDomainGeneration(initCtx, storage.DomainAccounts); err == nil {
			d.gen = gen
		}
		cancel()
	}
	if pool != nil && store != nil {
		pool.SetVerificationPersister(func(identity string) {
			pctx, cancel := context.WithTimeout(context.Background(), accountRestoreTimeout)
			defer cancel()
			_ = d.PersistVerificationPaused(pctx, identity)
		})
	}
	return d
}

// NewSQLAccountsRepository 用共享 SQLAccountsDomain 构造账号仓储。
func NewSQLAccountsRepository(domain *SQLAccountsDomain) *SQLAccountsRepository {
	if domain == nil {
		domain = NewSQLAccountsDomain(nil, nil, nil)
	}
	return &SQLAccountsRepository{SQLAccountsDomain: domain}
}

// NewSQLAccountGroupsRepository 用共享 SQLAccountsDomain 构造账号组仓储。
func NewSQLAccountGroupsRepository(domain *SQLAccountsDomain) *SQLAccountGroupsRepository {
	if domain == nil {
		domain = NewSQLAccountsDomain(nil, nil, nil)
	}
	return &SQLAccountGroupsRepository{SQLAccountsDomain: domain}
}

// FromSQLAccountDomain 是 NewSQLAccountGroupsRepository 的语义别名（对齐 FromAccountDomain）。
func FromSQLAccountDomain(domain *SQLAccountsDomain) *SQLAccountGroupsRepository {
	return NewSQLAccountGroupsRepository(domain)
}

// SetChannelRegistry 注入组合根的唯一渠道注册表，用于严格校验 source_type/channel_id。
func (d *SQLAccountsDomain) SetChannelRegistry(registry *channels.Registry) {
	if d == nil || registry == nil {
		return
	}
	d.mu.Lock()
	d.channels = registry
	d.mu.Unlock()
}

// SetConfigStore 可选绑定 *config.Store，用于在刷新 *proxy.GroupRegistry 与返回 ProxyGroups 时复用配置基线。
func (d *SQLAccountsDomain) SetConfigStore(cfg *config.Store) {
	if d == nil {
		return
	}
	d.mu.Lock()
	d.configStore = cfg
	d.mu.Unlock()
}

// Generation 返回当前 accounts 共享事务域的持久化单调 generation。
func (d *SQLAccountsDomain) Generation() uint64 {
	if d == nil {
		return 0
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.gen
}

// GroupGeneration 返回 jm_domain_meta 中 account_groups 域当前的持久化 generation。
func (d *SQLAccountsDomain) GroupGeneration(ctx context.Context) (uint64, error) {
	if d == nil || d.store == nil || d.store.DB() == nil {
		return 0, fmt.Errorf("%w: accounts sql store is not initialized", storage.ErrDatabaseUnavailable)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return d.store.GetDomainGeneration(ctx, storage.DomainAccountGroups)
}

// LoadRawAccounts 从 jm_accounts 按 seq_id 升序读取全部原始账号记录（含未知字段与完整凭据）。
// 任何数据库错误或损坏记录均直接返回错误，绝不以空切片掩盖故障。
func (d *SQLAccountsDomain) LoadRawAccounts(ctx context.Context) ([]map[string]any, error) {
	if d == nil || d.store == nil || d.store.DB() == nil {
		return nil, fmt.Errorf("%w: accounts sql store is not initialized", storage.ErrDatabaseUnavailable)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	_, items, err := loadAllAccountRowsTx(d.store.DB().WithContext(ctx))
	if err != nil {
		return nil, sanitizeSQLAccountErr(err)
	}
	return items, nil
}

// LoadRawAccountsWithGeneration 在同一数据库只读事务快照中返回全部原始账号记录与 accounts 域 generation，
// 供 GET /api/accounts 提供与列表同快照的乐观并发版本号。
func (d *SQLAccountsDomain) LoadRawAccountsWithGeneration(ctx context.Context) ([]map[string]any, uint64, error) {
	if d == nil || d.store == nil || d.store.DB() == nil {
		return nil, 0, fmt.Errorf("%w: accounts sql store is not initialized", storage.ErrDatabaseUnavailable)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	var (
		items []map[string]any
		gen   uint64
	)
	err := d.store.DB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var txErr error
		_, items, txErr = loadAllAccountRowsTx(tx)
		if txErr != nil {
			return txErr
		}
		gen, txErr = readDomainGenerationTx(tx, storage.DomainAccounts)
		return txErr
	})
	if err != nil {
		return nil, 0, sanitizeSQLAccountErr(err)
	}
	return items, gen, nil
}

// LoadAccountGroups 从 jm_account_groups 按 seq_id 升序读取全部账号分组配置。
// 任何数据库错误或损坏记录均直接返回错误，绝不以空切片掩盖故障。
func (d *SQLAccountsDomain) LoadAccountGroups(ctx context.Context) ([]map[string]any, error) {
	if d == nil || d.store == nil || d.store.DB() == nil {
		return nil, fmt.Errorf("%w: accounts sql store is not initialized", storage.ErrDatabaseUnavailable)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	_, groups, err := loadAllGroupRowsTx(d.store.DB().WithContext(ctx))
	if err != nil {
		return nil, sanitizeSQLAccountErr(err)
	}
	return groups, nil
}

// SyncPoolFromDB 从数据库加载最新账号、账号组与 generation，并原地同步 *proxy.GroupRegistry 与 *Pool。
// 用于服务启动初始化以及备份恢复完成后的内存状态重建；重载时始终无条件清空进程内幂等缓存，
// 并在数据库 generation 回退时重置号池已应用 generation 基线后再执行 Reconcile。
func (d *SQLAccountsDomain) SyncPoolFromDB(ctx context.Context) error {
	if d == nil || d.store == nil || d.store.DB() == nil {
		return fmt.Errorf("%w: accounts sql store is not initialized", storage.ErrDatabaseUnavailable)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}

	_, items, err := loadAllAccountRowsTx(d.store.DB().WithContext(ctx))
	if err != nil {
		return sanitizeSQLAccountErr(err)
	}
	_, groups, err := loadAllGroupRowsTx(d.store.DB().WithContext(ctx))
	if err != nil {
		return sanitizeSQLAccountErr(err)
	}
	dbGen, err := d.store.GetDomainGeneration(ctx, storage.DomainAccounts)
	if err != nil {
		return sanitizeSQLAccountErr(err)
	}

	d.syncRegistryAccountGroupsLocked(groups)
	// 无论数据库 generation 增大、不变（跨实例同代恢复）还是回退，重载后均无条件清空进程内幂等缓存。
	d.idem = map[string]accountIdemRecord{}
	d.idemOrder = nil
	d.gen = dbGen

	if d.pool != nil {
		if dbGen < d.pool.AppliedGeneration() {
			// 原地覆盖恢复可能将数据库回退至更早的 generation，重置号池基线后再按新基线 Reconcile。
			d.pool.mu.Lock()
			d.pool.appliedGeneration = 0
			d.pool.mu.Unlock()
		}
		if err := d.pool.Reconcile(ctx, items, dbGen); err != nil {
			d.pool.MarkUnavailable(err)
			return err
		}
	}
	d.unavailableErr = nil
	return nil
}

// PersistVerificationPaused 将账号的人工验证暂停状态持久化写入 jm_accounts，
// 作为 PoolConfig.VerificationPersister 的 SQL 持久化实现，保证重启后不丢失 challenge pause。
// 锁序严格遵守 SQLAccountsDomain.mu -> SQLStore.WithTx -> Pool.mu。
func (d *SQLAccountsDomain) PersistVerificationPaused(ctx context.Context, identity string) error {
	if d == nil || d.store == nil || d.store.DB() == nil {
		return fmt.Errorf("%w: accounts sql store is not initialized", storage.ErrDatabaseUnavailable)
	}
	key := strings.TrimSpace(identity)
	if key == "" {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.checkWritableLocked(ctx); err != nil {
		return err
	}

	wantRequired := true
	wantReason := "human verification required"
	wantSetAt := time.Now().UTC().Format(time.RFC3339Nano)
	lookupKey := key
	if d.pool != nil {
		if snap, ok := d.pool.GetAccount(key); ok {
			if id := snap.Identity(); id != "" {
				lookupKey = id
			}
			wantRequired = snap.VerificationRequired
			if wantRequired {
				wantReason = SanitizeReason(firstNonEmptyTrim(snap.VerificationReason, "human verification required"))
				if !snap.VerificationSetAt.IsZero() {
					wantSetAt = snap.VerificationSetAt.UTC().Format(time.RFC3339Nano)
				}
			} else {
				wantReason = ""
				wantSetAt = ""
			}
		}
	}

	var (
		changed bool
		newGen  uint64
		nowMs   = time.Now().UTC().UnixMilli()
	)
	txErr := d.store.WithTx(ctx, func(tx *gorm.DB) error {
		row, current, found, err := findSingleAccountRowTx(tx, lookupKey)
		if err != nil {
			return err
		}
		if !found && lookupKey != key {
			row, current, found, err = findSingleAccountRowTx(tx, key)
			if err != nil {
				return err
			}
		}
		if !found {
			return nil
		}

		curRequired := asBool(current["verification_required"])
		curReason := cleanAccountString(current["verification_reason"])
		curSetAt := cleanAccountString(current["verification_set_at"])
		if curRequired == wantRequired && curReason == wantReason && curSetAt == wantSetAt {
			return nil
		}

		nextItem := cloneAccountItem(current)
		if wantRequired {
			nextItem["verification_required"] = true
			nextItem["verification_reason"] = wantReason
			if wantSetAt != "" {
				nextItem["verification_set_at"] = wantSetAt
			} else {
				delete(nextItem, "verification_set_at")
			}
		} else {
			delete(nextItem, "verification_required")
			delete(nextItem, "verification_reason")
			delete(nextItem, "verification_set_at")
		}
		nextItem["updated_at"] = time.Now().UTC().Format(time.RFC3339Nano)

		if _, err := updateAccountRowOptimisticTx(tx, row, nextItem, nowMs); err != nil {
			return err
		}
		_, nextGen, err := d.store.NextDomainGeneration(tx, storage.DomainAccounts, nowMs)
		if err != nil {
			return err
		}
		newGen = nextGen
		changed = true
		return nil
	})
	if txErr != nil {
		return unwrapSQLAccountErr(txErr)
	}
	if !changed {
		return nil
	}

	d.gen = newGen
	if d.pool != nil {
		rctx, cancel := context.WithTimeout(context.Background(), accountRestoreTimeout)
		defer cancel()
		_, items, err := loadAllAccountRowsTx(d.store.DB().WithContext(rctx))
		if err != nil {
			d.pool.MarkUnavailable(sanitizeSQLAccountErr(err))
			return sanitizeSQLAccountErr(err)
		}
		if err := d.pool.Reconcile(rctx, items, newGen); err != nil {
			d.pool.MarkUnavailable(err)
			return err
		}
	}
	return nil
}

// ======================== SQLAccountsRepository ========================

// Create 导入/创建已有账号：去重、校验、规范化后在短事务内写入 jm_accounts，推进共享 generation 并同步号池。
func (r *SQLAccountsRepository) Create(ctx context.Context, input AccountCreateInput, meta WriteMeta, actor Actor) (AccountResult, error) {
	if r == nil || r.SQLAccountsDomain == nil || r.store == nil {
		return AccountResult{}, errors.New("accounts: nil SQLAccountsRepository")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return AccountResult{}, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.checkWritableLocked(ctx); err != nil {
		return AccountResult{}, err
	}

	key := strings.TrimSpace(meta.IdempotencyKey)
	fp := domainFingerprint(actor.ID, "create_accounts", map[string]any{
		"tokens": input.Tokens, "accounts": input.Accounts,
		"refresh": input.Refresh, "return_items": input.ReturnItems,
	})
	if rec, err := r.checkIdemLocked(key, actor.ID, fp); err != nil {
		return AccountResult{}, err
	} else if rec != nil {
		return r.replayAccountIdemLocked(ctx, rec)
	}

	entries, normalizeErrors, normalizeErr := buildCreatePayloads(input.Tokens, input.Accounts)
	if normalizeErr != nil {
		return AccountResult{}, normalizeErr
	}
	if len(entries) == 0 {
		return AccountResult{}, &ValidationError{Message: "tokens is required"}
	}
	if err := r.validateCreateEntriesStaticLocked(entries); err != nil {
		return AccountResult{}, err
	}

	var (
		prevGen      uint64
		newGen       uint64
		added        int
		skipped      int
		addedEntries []createPayloadEntry
		allItems     []map[string]any
		nowMs        = time.Now().UTC().UnixMilli()
	)
	txErr := r.store.WithTx(ctx, func(tx *gorm.DB) error {
		var err error
		prevGen, err = readDomainGenerationTx(tx, storage.DomainAccounts)
		if err != nil {
			return err
		}
		if meta.ExpectedGeneration != nil && *meta.ExpectedGeneration != prevGen {
			return &GenerationConflictError{Domain: "accounts", Expected: *meta.ExpectedGeneration, Current: prevGen}
		}
		for _, entry := range entries {
			if err := r.validateGroupIDTx(tx, cleanAccountString(entry.payload["group_id"])); err != nil {
				return err
			}
		}

		existingRows, existingItems, err := loadAllAccountRowsTx(tx)
		if err != nil {
			return err
		}
		existingIDs := make(map[string]struct{}, len(existingRows))
		for _, row := range existingRows {
			existingIDs[row.AccountID] = struct{}{}
		}

		nextItems := make([]map[string]any, len(existingItems), len(existingItems)+len(entries))
		copy(nextItems, existingItems)
		addedEntries = make([]createPayloadEntry, 0, len(entries))
		addedIDs := make([]string, 0, min(len(entries), 50))
		addedLabels := make([]string, 0, min(len(entries), 50))

		for _, entry := range entries {
			if accountExistsInItems(nextItems, entry) {
				skipped++
				continue
			}
			itemCopy := cloneAccountItem(entry.payload)
			row, buildErr := buildAccountRowFromRaw(itemCopy, 0, 1, 0, nowMs)
			if buildErr != nil {
				return buildErr
			}
			if _, dup := existingIDs[row.AccountID]; dup {
				skipped++
				continue
			}
			if createErr := tx.Create(&row).Error; createErr != nil {
				return createErr
			}
			existingIDs[row.AccountID] = struct{}{}
			nextItems = append(nextItems, itemCopy)
			addedEntries = append(addedEntries, entry)
			if len(addedIDs) < 50 {
				addedIDs = append(addedIDs, row.AccountID)
				addedLabels = append(addedLabels, safeAccountAuditLabel(itemCopy, row.AccountID))
			}
			added++
		}
		allItems = nextItems
		if added > 0 {
			prevGen, newGen, err = r.store.NextDomainGeneration(tx, storage.DomainAccounts, nowMs)
			if err != nil {
				return err
			}
		}
		targetID := ""
		targetLabel := ""
		scopeKind := "ids"
		if added == 1 && len(addedIDs) == 1 {
			targetID = addedIDs[0]
			targetLabel = addedLabels[0]
			scopeKind = "single"
		} else {
			targetLabel = fmt.Sprintf("导入账号 %d 新增 / %d 跳过", added, skipped)
		}
		return storage.RunTxAudit(ctx, tx, storage.TxAuditDetail{
			TargetType:  "account",
			TargetID:    targetID,
			TargetLabel: targetLabel,
			ScopeKind:   scopeKind,
			Scope: map[string]any{
				"requested_count":   len(entries),
				"added_count":       added,
				"skipped_count":     skipped,
				"added_account_ids": addedIDs,
			},
			Diff: map[string]any{
				"added":   added,
				"skipped": skipped,
			},
			Summary:            fmt.Sprintf("导入账号：新增 %d，跳过 %d", added, skipped),
			SkipIdempotencyKey: added == 0,
		})
	})
	if txErr != nil {
		return AccountResult{}, unwrapSQLAccountErr(txErr)
	}

	if added == 0 {
		r.gen = prevGen
		result := AccountResult{
			Added:     0,
			Skipped:   skipped,
			Refreshed: 0,
			Errors:    normalizeErrors,
		}
		if input.ReturnItems {
			result.Items = storage.AdminProjectAccounts(allItems)
		} else {
			result.Items = []map[string]any{}
		}
		result.Generation = prevGen
		result.CurrentGeneration = prevGen
		result.PreviousGeneration = prevGen
		return result, nil
	}

	refreshDeferred := input.Refresh && hasNonBypassToken(addedEntries)
	rec := accountIdemRecord{
		Actor:           actor.ID,
		Fingerprint:     fp,
		Op:              "create_accounts",
		ReturnItems:     input.ReturnItems,
		Added:           added,
		Skipped:         skipped,
		Refreshed:       0,
		RefreshDeferred: refreshDeferred,
		Errors:          append([]string(nil), normalizeErrors...),
	}
	metaOut := r.finishPostCommitLocked(prevGen, newGen, key, rec, true, allItems, false, nil)
	result := AccountResult{
		CommitMeta:      metaOut,
		Added:           added,
		Skipped:         skipped,
		Refreshed:       0,
		RefreshDeferred: refreshDeferred,
		Errors:          normalizeErrors,
	}
	if input.ReturnItems {
		result.Items = storage.AdminProjectAccounts(allItems)
	} else {
		result.Items = []map[string]any{}
	}
	return result, nil
}

// Update 按 account_id（严格稳定 ID）或旧版 id / access_token 定位并覆盖显式字段，保持 masked round-trip 保护与乐观版本更新。
func (r *SQLAccountsRepository) Update(ctx context.Context, input AccountUpdateInput, meta WriteMeta, actor Actor) (AccountResult, error) {
	if r == nil || r.SQLAccountsDomain == nil || r.store == nil {
		return AccountResult{}, errors.New("accounts: nil SQLAccountsRepository")
	}
	strictIDMode := input.StrictIDMode()
	token := input.lookupKey()
	if token == "" {
		if strictIDMode {
			return AccountResult{}, &ValidationError{Message: "account_id is required"}
		}
		return AccountResult{}, &ValidationError{Message: "access_token is required"}
	}
	if !input.hasAnyField() {
		return AccountResult{}, &ValidationError{Message: "还没有检测到改动，请修改后再保存"}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return AccountResult{}, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.checkWritableLocked(ctx); err != nil {
		return AccountResult{}, err
	}

	key := strings.TrimSpace(meta.IdempotencyKey)
	fp := domainFingerprint(actor.ID, "update_account", updateFingerprintPayload(input))
	if rec, err := r.checkIdemLocked(key, actor.ID, fp); err != nil {
		return AccountResult{}, err
	} else if rec != nil {
		return r.replayAccountIdemLocked(ctx, rec)
	}

	var (
		prevGen  uint64
		newGen   uint64
		changed  bool
		current  map[string]any
		nextItem map[string]any
		now      = time.Now().UTC()
		nowMs    = now.UnixMilli()
	)
	txErr := r.store.WithTx(ctx, func(tx *gorm.DB) error {
		var err error
		prevGen, err = readDomainGenerationTx(tx, storage.DomainAccounts)
		if err != nil {
			return err
		}
		var (
			row       storage.AccountRow
			foundItem map[string]any
			found     bool
		)
		if strictIDMode {
			row, foundItem, found, err = findSingleAccountRowByStrictIDTx(tx, token)
		} else {
			row, foundItem, found, err = findSingleAccountRowTx(tx, token)
		}
		if err != nil {
			return err
		}
		if !found {
			return &NotFoundError{Message: "account not found"}
		}
		current = foundItem
		if err := r.validateAccountItemChannelLocked(cleanAccountString(current["source_type"]), cleanAccountString(current["channel_id"])); err != nil {
			return err
		}
		if meta.ExpectedGeneration != nil && *meta.ExpectedGeneration != prevGen {
			return &GenerationConflictError{Domain: "accounts", Expected: *meta.ExpectedGeneration, Current: prevGen}
		}

		candidate := cloneAccountItem(current)
		projected := storage.ProjectRecord(current)
		itemChanged, err := r.applyAccountUpdateTxLocked(tx, candidate, projected, input)
		if err != nil {
			return err
		}
		stableID := row.AccountID
		if sID := StableOpaqueAccountID(candidate, nil); sID != "" {
			stableID = sID
		}
		if !itemChanged {
			return storage.RunTxAudit(ctx, tx, storage.TxAuditDetail{
				TargetType:         "account",
				TargetID:           stableID,
				TargetLabel:        safeAccountAuditLabel(current, stableID),
				ScopeKind:          "single",
				Diff:               map[string]any{"unchanged": true},
				Summary:            fmt.Sprintf("更新账号 %s（无字段变化）", safeAccountAuditLabel(current, stableID)),
				SkipIdempotencyKey: true,
			})
		}
		candidate["updated_at"] = now.Format(time.RFC3339Nano)
		if _, err := updateAccountRowOptimisticTx(tx, row, candidate, nowMs); err != nil {
			return err
		}
		prevGen, newGen, err = r.store.NextDomainGeneration(tx, storage.DomainAccounts, nowMs)
		if err != nil {
			return err
		}
		nextItem = candidate
		changed = true
		label := safeAccountAuditLabel(candidate, stableID)
		return storage.RunTxAudit(ctx, tx, storage.TxAuditDetail{
			TargetType:  "account",
			TargetID:    stableID,
			TargetLabel: label,
			ScopeKind:   "single",
			Diff:        buildAccountUpdateAuditDiff(current, candidate, input),
			Summary:     fmt.Sprintf("更新账号 %s", label),
		})
	})
	if txErr != nil {
		return AccountResult{}, unwrapSQLAccountErr(txErr)
	}

	if !changed {
		r.gen = prevGen
		allItems, err := r.loadAllAccountsAfterCommit(ctx)
		if err != nil {
			return AccountResult{}, err
		}
		projectedCurrent := storage.AdminProjectAccounts([]map[string]any{current})
		result := AccountResult{
			Updated: 0,
			Item:    projectedCurrent[0],
			Items:   storage.AdminProjectAccounts(allItems),
		}
		result.Generation = prevGen
		result.CurrentGeneration = prevGen
		result.PreviousGeneration = prevGen
		return result, nil
	}

	rctx, cancel := context.WithTimeout(context.Background(), accountRestoreTimeout)
	defer cancel()
	allItems, readErr := r.loadAllAccountsAfterCommit(rctx)
	degraded := false
	if readErr != nil {
		degraded = true
		if r.pool != nil {
			r.pool.MarkUnavailable(readErr)
		}
		allItems = []map[string]any{nextItem}
	}

	rec := accountIdemRecord{
		Actor:       actor.ID,
		Fingerprint: fp,
		Op:          "update_account",
		AccountID:   accountReplayID(nextItem),
		Updated:     1,
		Degraded:    degraded,
	}
	metaOut := r.finishPostCommitLocked(prevGen, newGen, key, rec, readErr == nil, allItems, false, nil)
	if degraded {
		metaOut.Degraded = true
	}
	return AccountResult{
		CommitMeta: metaOut,
		Updated:    1,
		Item:       storage.AdminProjectAccounts([]map[string]any{nextItem})[0],
		Items:      storage.AdminProjectAccounts(allItems),
	}, nil
}

// Delete 按 account_ids（严格稳定 ID）或旧版 tokens（access_token/id/account_id/user_id/派生 Identity）批量删除账号。
func (r *SQLAccountsRepository) Delete(ctx context.Context, input AccountDeleteInput, meta WriteMeta, actor Actor) (AccountResult, error) {
	if r == nil || r.SQLAccountsDomain == nil || r.store == nil {
		return AccountResult{}, errors.New("accounts: nil SQLAccountsRepository")
	}
	targets, strictIDMode, valErr := input.ValidateDeleteTargets()
	if valErr != nil {
		return AccountResult{}, valErr
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return AccountResult{}, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.checkWritableLocked(ctx); err != nil {
		return AccountResult{}, err
	}

	key := strings.TrimSpace(meta.IdempotencyKey)
	fpPayload := map[string]any{"tokens": targets}
	if strictIDMode {
		fpPayload = map[string]any{"account_ids": targets}
	}
	fp := domainFingerprint(actor.ID, "delete_accounts", fpPayload)
	if rec, err := r.checkIdemLocked(key, actor.ID, fp); err != nil {
		return AccountResult{}, err
	} else if rec != nil {
		return r.replayAccountIdemLocked(ctx, rec)
	}

	removeSet := make(map[string]bool, len(targets))
	for _, tok := range targets {
		removeSet[tok] = true
	}

	var (
		prevGen        uint64
		newGen         uint64
		removed        int
		remainingItems []map[string]any
		nowMs          = time.Now().UTC().UnixMilli()
	)
	txErr := r.store.WithTx(ctx, func(tx *gorm.DB) error {
		var err error
		prevGen, err = readDomainGenerationTx(tx, storage.DomainAccounts)
		if err != nil {
			return err
		}
		if meta.ExpectedGeneration != nil && *meta.ExpectedGeneration != prevGen {
			return &GenerationConflictError{Domain: "accounts", Expected: *meta.ExpectedGeneration, Current: prevGen}
		}
		rows, items, err := loadAllAccountRowsTx(tx)
		if err != nil {
			return err
		}
		deleteIDs := make([]uint64, 0)
		deletedSnapshots := make([]map[string]any, 0, min(len(targets), 50))
		remainingItems = make([]map[string]any, 0, len(items))
		for i, item := range items {
			var matched bool
			if strictIDMode {
				matched = matchesStrictAccountIDSet(item, rows[i].AccountID, removeSet)
			} else {
				matched = removeSet[rows[i].AccountID] ||
					removeSet[cleanAccountString(item["access_token"])] ||
					removeSet[cleanAccountString(item["id"])] ||
					removeSet[cleanAccountString(item["account_id"])] ||
					removeSet[cleanAccountString(item["user_id"])]
				if !matched {
					if snap, ok := SnapshotFromRaw(item); ok && removeSet[snap.Identity()] {
						matched = true
					}
				}
			}
			if matched {
				deleteIDs = append(deleteIDs, rows[i].SeqID)
				if len(deletedSnapshots) < 50 {
					opaqueID := rows[i].AccountID
					if sID := StableOpaqueAccountID(item, nil); sID != "" {
						opaqueID = sID
					}
					deletedSnapshots = append(deletedSnapshots, map[string]any{
						"id":         opaqueID,
						"label":      safeAccountAuditLabel(item, opaqueID),
						"channel_id": rows[i].ChannelID,
						"group_id":   rows[i].GroupID,
					})
				}
				removed++
				continue
			}
			remainingItems = append(remainingItems, item)
		}
		if removed > 0 {
			if err := tx.Where("seq_id IN ?", deleteIDs).Delete(&storage.AccountRow{}).Error; err != nil {
				return err
			}
			prevGen, newGen, err = r.store.NextDomainGeneration(tx, storage.DomainAccounts, nowMs)
			if err != nil {
				return err
			}
		}
		targetID := ""
		targetLabel := fmt.Sprintf("删除账号 %d 个", removed)
		scopeKind := "ids"
		if removed == 1 && len(deletedSnapshots) == 1 {
			targetID = cleanAccountString(deletedSnapshots[0]["id"])
			targetLabel = cleanAccountString(deletedSnapshots[0]["label"])
			scopeKind = "single"
		}
		return storage.RunTxAudit(ctx, tx, storage.TxAuditDetail{
			TargetType:  "account",
			TargetID:    targetID,
			TargetLabel: targetLabel,
			ScopeKind:   scopeKind,
			Scope: map[string]any{
				"requested_count": len(targets),
				"removed_count":   removed,
				"deleted_targets": deletedSnapshots,
			},
			Diff: map[string]any{
				"removed": removed,
			},
			Summary:            fmt.Sprintf("删除账号：移除 %d 个", removed),
			SkipIdempotencyKey: removed == 0,
		})
	})
	if txErr != nil {
		return AccountResult{}, unwrapSQLAccountErr(txErr)
	}

	if removed == 0 {
		r.gen = prevGen
		result := AccountResult{
			Removed: 0,
			Items:   []map[string]any{},
		}
		result.Generation = prevGen
		result.CurrentGeneration = prevGen
		result.PreviousGeneration = prevGen
		return result, nil
	}

	rec := accountIdemRecord{
		Actor:       actor.ID,
		Fingerprint: fp,
		Op:          "delete_accounts",
		Removed:     removed,
	}
	metaOut := r.finishPostCommitLocked(prevGen, newGen, key, rec, true, remainingItems, false, nil)
	return AccountResult{
		CommitMeta: metaOut,
		Removed:    removed,
		Items:      []map[string]any{},
	}, nil
}

// BatchUpdate 批量更新账号 status（action 优先：enable/disable/reset，否则使用已知 status）。
// 支持 account_ids 严格稳定 ID 定位与旧版 access_tokens 兼容定位。
func (r *SQLAccountsRepository) BatchUpdate(ctx context.Context, input AccountBatchUpdateInput, meta WriteMeta, actor Actor) (AccountResult, error) {
	if r == nil || r.SQLAccountsDomain == nil || r.store == nil {
		return AccountResult{}, errors.New("accounts: nil SQLAccountsRepository")
	}
	targets, strictIDMode, valErr := input.ValidateBatchUpdateTargets()
	if valErr != nil {
		return AccountResult{}, valErr
	}
	status, err := resolveBatchStatus(input.Action, input.Status)
	if err != nil {
		return AccountResult{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return AccountResult{}, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.checkWritableLocked(ctx); err != nil {
		return AccountResult{}, err
	}

	key := strings.TrimSpace(meta.IdempotencyKey)
	fpPayload := map[string]any{"access_tokens": targets, "status": status}
	if strictIDMode {
		fpPayload = map[string]any{"account_ids": targets, "status": status}
	}
	fp := domainFingerprint(actor.ID, "batch_update_accounts", fpPayload)
	if rec, err := r.checkIdemLocked(key, actor.ID, fp); err != nil {
		return AccountResult{}, err
	} else if rec != nil {
		return r.replayAccountIdemLocked(ctx, rec)
	}

	var (
		prevGen  uint64
		newGen   uint64
		updated  int
		errs     = make([]string, 0, min(len(targets), 50))
		allItems []map[string]any
		now      = time.Now().UTC()
		nowMs    = now.UnixMilli()
		nowStr   = now.Format(time.RFC3339Nano)
	)
	txErr := r.store.WithTx(ctx, func(tx *gorm.DB) error {
		var err error
		prevGen, err = readDomainGenerationTx(tx, storage.DomainAccounts)
		if err != nil {
			return err
		}
		if meta.ExpectedGeneration != nil && *meta.ExpectedGeneration != prevGen {
			return &GenerationConflictError{Domain: "accounts", Expected: *meta.ExpectedGeneration, Current: prevGen}
		}
		rows, items, err := loadAllAccountRowsTx(tx)
		if err != nil {
			return err
		}
		updatedIDs := make([]string, 0, min(len(targets), 50))
		for _, tok := range targets {
			var idx int
			if strictIDMode {
				idx = indexSQLAccountByStrictID(rows, items, tok)
			} else {
				idx = indexAccountByToken(items, tok)
				if idx < 0 && strings.HasPrefix(tok, "token:") {
					idx = indexAccountByOpaqueCredentialHash(items, tok)
				}
			}
			if idx < 0 {
				if len(errs) < 50 {
					errID := tok
					if !strings.HasPrefix(errID, "token:") {
						errID = opaqueAccountID(tok)
					}
					errs = append(errs, errID+" not found")
				}
				continue
			}
			if cleanAccountString(items[idx]["status"]) == status {
				continue
			}
			nextItem := cloneAccountItem(items[idx])
			nextItem["status"] = status
			nextItem["updated_at"] = nowStr
			updatedRow, err := updateAccountRowOptimisticTx(tx, rows[idx], nextItem, nowMs)
			if err != nil {
				return err
			}
			rows[idx] = updatedRow
			items[idx] = nextItem
			if len(updatedIDs) < 50 {
				updatedIDs = append(updatedIDs, updatedRow.AccountID)
			}
			updated++
		}
		allItems = items
		if updated > 0 {
			prevGen, newGen, err = r.store.NextDomainGeneration(tx, storage.DomainAccounts, nowMs)
			if err != nil {
				return err
			}
		}
		auditStatus := "succeeded"
		reasonCode := ""
		if updated > 0 && len(errs) > 0 {
			auditStatus = "partial"
			reasonCode = "partial_not_found"
		} else if updated == 0 && len(errs) > 0 {
			auditStatus = "failed"
			reasonCode = "targets_not_found"
		}
		return storage.RunTxAudit(ctx, tx, storage.TxAuditDetail{
			TargetType:  "account",
			TargetLabel: fmt.Sprintf("批量更新账号状态 -> %s (%d)", status, updated),
			ScopeKind:   "ids",
			Scope: map[string]any{
				"requested_count":     len(targets),
				"updated_count":       updated,
				"error_count":         len(errs),
				"updated_account_ids": updatedIDs,
			},
			Diff: map[string]any{
				"status":  status,
				"updated": updated,
			},
			Status:             auditStatus,
			ReasonCode:         reasonCode,
			Summary:            fmt.Sprintf("批量更新账号状态为 %s：更新 %d，未命中 %d", status, updated, len(errs)),
			SkipIdempotencyKey: updated == 0,
		})
	})
	if txErr != nil {
		return AccountResult{}, unwrapSQLAccountErr(txErr)
	}

	if updated == 0 {
		r.gen = prevGen
		result := AccountResult{
			Updated: 0,
			Errors:  errs,
			Items:   storage.AdminProjectAccounts(allItems),
		}
		result.Generation = prevGen
		result.CurrentGeneration = prevGen
		result.PreviousGeneration = prevGen
		return result, nil
	}

	rec := accountIdemRecord{
		Actor:       actor.ID,
		Fingerprint: fp,
		Op:          "batch_update_accounts",
		Updated:     updated,
		Errors:      append([]string(nil), errs...),
	}
	metaOut := r.finishPostCommitLocked(prevGen, newGen, key, rec, true, allItems, false, nil)
	return AccountResult{
		CommitMeta: metaOut,
		Updated:    updated,
		Errors:     errs,
		Items:      storage.AdminProjectAccounts(allItems),
	}, nil
}

// ClearCooldown 原子清除指定账号在数据库与内存号池中的生图冷却、上传冷却、人工验证暂停、
// 限流态与已知零余额拦截窗口，严格遵守单向锁序（d.mu -> SQLStore.WithTx -> pool.mu）。
func (r *SQLAccountsRepository) ClearCooldown(ctx context.Context, accountID string, actor Actor) (AccountClearCooldownResult, error) {
	var zero AccountClearCooldownResult
	if r == nil || r.SQLAccountsDomain == nil || r.store == nil {
		return zero, errors.New("accounts: nil SQLAccountsRepository")
	}
	target := strings.TrimSpace(accountID)
	if target == "" {
		return zero, &ValidationError{Message: "account_id is required"}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.checkWritableLocked(ctx); err != nil {
		return zero, err
	}

	var (
		prevGen     uint64
		newGen      uint64
		canonicalID = target
		channelID   string
		isCodex     bool
		clearedDisk bool
		latestItem  map[string]any
		now         = time.Now().UTC()
		nowMs       = now.UnixMilli()
	)
	txErr := r.store.WithTx(ctx, func(tx *gorm.DB) error {
		var err error
		prevGen, err = readDomainGenerationTx(tx, storage.DomainAccounts)
		if err != nil {
			return err
		}
		row, current, found, err := findSingleAccountRowByStrictIDTx(tx, target)
		if err != nil {
			return err
		}
		if !found {
			return ErrAccountNotFound
		}
		snap, snapOK := SnapshotFromRaw(current)
		if stable := StableOpaqueAccountID(current, nil); stable != "" {
			canonicalID = stable
		}
		if snapOK {
			if canonicalID == "" && snap.Identity() != "" {
				canonicalID = snap.Identity()
			}
			channelID = snap.ChannelID
			isCodex = snap.IsCodex
		} else if row.AccountID != "" {
			if canonicalID == "" {
				canonicalID = row.AccountID
			}
			channelID = row.ChannelID
			isCodex = row.IsCodex
		}

		nextItem := cloneAccountItem(current)
		wasLimited := IsLimitedStatus(cleanAccountString(nextItem["status"])) || IsLimitedStatus(row.Status)
		if wasLimited {
			nextItem["status"] = StatusNormal
			clearedDisk = true
		}
		wasKnownZero := !asBool(nextItem["image_quota_unknown"]) && asInt(nextItem["quota"]) <= 0 &&
			(cleanAccountString(nextItem["last_remote_checked_at"]) != "" || row.LastRemoteCheckedMs > 0)
		if wasLimited || wasKnownZero {
			if _, exists := nextItem["last_remote_checked_at"]; exists || row.LastRemoteCheckedMs > 0 {
				delete(nextItem, "last_remote_checked_at")
				if wasKnownZero {
					clearedDisk = true
				}
			}
		}
		for _, field := range []string{
			"verification_required",
			"verification_reason",
			"verification_set_at",
			"restore_at",
			"quota_reset_at",
			"rate_limited_until",
			"cooldown_until",
			"upload_cooldown_until",
			"last_image_cooldown_reason",
			"last_upload_cooldown_reason",
		} {
			if _, exists := nextItem[field]; exists {
				delete(nextItem, field)
				clearedDisk = true
			}
		}
		if row.CooldownUntilMs > 0 || row.UploadCooldownUntil > 0 {
			clearedDisk = true
		}

		latestItem = current
		if clearedDisk {
			nextItem["updated_at"] = now.Format(time.RFC3339Nano)
			if _, err := updateAccountRowOptimisticTx(tx, row, nextItem, nowMs); err != nil {
				return err
			}
			prevGen, newGen, err = r.store.NextDomainGeneration(tx, storage.DomainAccounts, nowMs)
			if err != nil {
				return err
			}
			latestItem = nextItem
		}
		label := safeAccountAuditLabel(latestItem, canonicalID)
		return storage.RunTxAudit(ctx, tx, storage.TxAuditDetail{
			TargetType:  "account",
			TargetID:    canonicalID,
			TargetLabel: label,
			ScopeKind:   "single",
			Diff: map[string]any{
				"cleared_disk": clearedDisk,
				"channel_id":   channelID,
			},
			Summary: fmt.Sprintf("解除账号 %s 冷却/限流状态", label),
		})
	})
	if txErr != nil {
		return zero, unwrapSQLAccountErr(txErr)
	}

	metaOut := CommitMeta{
		Generation:         prevGen,
		CurrentGeneration:  prevGen,
		PreviousGeneration: prevGen,
	}
	if clearedDisk {
		rctx, cancel := context.WithTimeout(context.Background(), accountRestoreTimeout)
		defer cancel()
		allItems, readErr := r.loadAllAccountsAfterCommit(rctx)
		degraded := false
		if readErr != nil {
			degraded = true
			if r.pool != nil {
				r.pool.MarkUnavailable(readErr)
			}
		}
		rec := accountIdemRecord{
			Actor:       actor.ID,
			Fingerprint: domainFingerprint(actor.ID, "clear_cooldown", map[string]any{"account_id": canonicalID}),
			Op:          "clear_cooldown",
			AccountID:   canonicalID,
			Updated:     1,
			Degraded:    degraded,
		}
		metaOut = r.finishPostCommitLocked(prevGen, newGen, "", rec, readErr == nil, allItems, false, nil)
		if degraded {
			metaOut.Degraded = true
		}
	} else {
		r.gen = prevGen
	}

	clearedPool := false
	if r.pool != nil {
		clearedPool = r.pool.ClearAccountCooldownNoPersist(canonicalID)
		if latestSnap, ok := r.pool.GetAccount(canonicalID); ok {
			canonicalID = latestSnap.Identity()
			channelID = latestSnap.ChannelID
			isCodex = latestSnap.IsCodex
		}
	}

	projected := storage.AdminProjectAccounts([]map[string]any{latestItem})
	var itemOut map[string]any
	if len(projected) > 0 {
		itemOut = projected[0]
		if canonicalID != "" {
			itemOut["id"] = canonicalID
		}
	}
	return AccountClearCooldownResult{
		CommitMeta:  metaOut,
		AccountID:   canonicalID,
		ChannelID:   channelID,
		IsCodex:     isCodex,
		ClearedDisk: clearedDisk,
		ClearedPool: clearedPool,
		Item:        itemOut,
	}, nil
}

// ApplyRefreshResult 在短事务内核对账号当前凭据摘要（乐观 CAS，防旧续期覆盖新导入凭据）并写回续期结果，
// 事务提交后原地 reconcile 号池。
func (r *SQLAccountsRepository) ApplyRefreshResult(ctx context.Context, apply RefreshApply, now time.Time) (RefreshCommitResult, error) {
	var zero RefreshCommitResult
	if r == nil || r.SQLAccountsDomain == nil || r.store == nil {
		return zero, errors.New("accounts: nil SQLAccountsRepository")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.checkWritableLocked(ctx); err != nil {
		return zero, err
	}

	var (
		prevGen         uint64
		newGen          uint64
		updated         bool
		conflict        bool
		skippedDisabled bool
		reason          string
		resolvedID      string
		nowMs           = now.UnixMilli()
	)
	txErr := r.store.WithTx(ctx, func(tx *gorm.DB) error {
		var err error
		prevGen, err = readDomainGenerationTx(tx, storage.DomainAccounts)
		if err != nil {
			return err
		}
		row, rawItem, found, err := findSingleAccountRowTx(tx, apply.Identity)
		if err != nil {
			return err
		}
		if !found {
			conflict = true
			reason = "account was deleted before refresh write-back"
			return nil
		}
		current, ok := SnapshotFromRaw(rawItem)
		if !ok {
			conflict = true
			reason = "account snapshot is no longer valid"
			return nil
		}
		if IsDisabledAccount(current) {
			conflict = true
			skippedDisabled = true
			reason = "account was disabled during refresh"
			return nil
		}
		if apply.ExpectedCredDigest != "" && AccountCredentialDigest(current) != apply.ExpectedCredDigest {
			conflict = true
			reason = "account credentials changed concurrently"
			return nil
		}
		// 临时网络故障/超时/5xx：绝不删除或改坏健康账号。
		if apply.Kind == RefreshOutcomeTemporaryError {
			return nil
		}

		nextItem := cloneAccountItem(rawItem)
		switch apply.Kind {
		case RefreshOutcomeUpdated:
			if cleanAccountString(nextItem["id"]) == "" {
				nextItem["id"] = current.Identity()
			}
			if tok := strings.TrimSpace(apply.NewAccessToken); tok != "" {
				nextItem["access_token"] = tok
			}
			if rt := strings.TrimSpace(apply.NewRefreshToken); rt != "" {
				nextItem["refresh_token"] = rt
			}
			sessTok := strings.TrimSpace(apply.NewSessionToken)
			if sessTok == "" && ChannelIDOf(current.SourceType, current.ChannelID) == "vivify" {
				sessTok = strings.TrimSpace(apply.NewAccessToken)
			}
			if sessTok != "" {
				applySessionTokenToFields(nextItem, sessTok)
			}
			if idTok := strings.TrimSpace(apply.NewIDToken); idTok != "" {
				nextItem["id_token"] = idTok
			}
			if accID := strings.TrimSpace(apply.NewAccountID); accID != "" && !looksLikeCredentialID(accID) {
				nextItem["account_id"] = accID
			}
			tokenReplaced := strings.TrimSpace(apply.NewAccessToken) != ""
			syncChatGPTAccountMetadata(nextItem, tokenReplaced, tokenReplaced)
			if apply.NewImageQuotaUnknown != nil {
				nextItem["image_quota_unknown"] = *apply.NewImageQuotaUnknown
			}
			curStatus := cleanAccountString(nextItem["status"])
			if apply.NewQuota != nil {
				q := *apply.NewQuota
				if q < 0 {
					q = 0
				}
				nextItem["quota"] = q
				nextItem["last_remote_checked_at"] = now.Format(time.RFC3339Nano)
				unknown := asBool(nextItem["image_quota_unknown"])
				if !unknown && q == 0 {
					if !IsDeadStatus(curStatus) {
						nextItem["status"] = StatusLimited
					}
				} else if IsLimitedStatus(curStatus) || curStatus == StatusAbnormal || curStatus == StatusInvalid {
					nextItem["status"] = StatusNormal
				}
			} else if curStatus == StatusAbnormal || curStatus == StatusInvalid {
				nextItem["status"] = StatusNormal
			}
			nextItem["last_refresh_at"] = now.Format(time.RFC3339Nano)
			delete(nextItem, "last_refresh_error")

		case RefreshOutcomeInvalidated:
			nextItem["status"] = StatusAbnormal
			nextItem["last_refresh_attempt_at"] = now.Format(time.RFC3339Nano)
			nextItem["last_refresh_error"] = SanitizeReason(firstNonEmptyTrim(apply.DiagnosticError, "credential permanently invalidated"))

		default:
			return nil
		}

		if _, err := updateAccountRowOptimisticTx(tx, row, nextItem, nowMs); err != nil {
			return err
		}
		prevGen, newGen, err = r.store.NextDomainGeneration(tx, storage.DomainAccounts, nowMs)
		if err != nil {
			return err
		}
		resolvedID = current.Identity()
		updated = true
		return nil
	})
	if txErr != nil {
		return zero, unwrapSQLAccountErr(txErr)
	}

	if !updated {
		r.gen = prevGen
		return RefreshCommitResult{
			CommitMeta:      CommitMeta{Generation: prevGen, CurrentGeneration: prevGen, PreviousGeneration: prevGen},
			Conflict:        conflict,
			SkippedDisabled: skippedDisabled,
			Reason:          reason,
		}, nil
	}

	rctx, cancel := context.WithTimeout(context.Background(), accountRestoreTimeout)
	defer cancel()
	allItems, readErr := r.loadAllAccountsAfterCommit(rctx)
	degraded := false
	if readErr != nil {
		degraded = true
		if r.pool != nil {
			r.pool.MarkUnavailable(readErr)
		}
	}
	rec := accountIdemRecord{
		Actor:       "system:refresher",
		Fingerprint: domainFingerprint("system:refresher", "apply_refresh_result", map[string]any{"identity": resolvedID, "kind": string(apply.Kind)}),
		Op:          "apply_refresh_result",
		AccountID:   resolvedID,
		Updated:     1,
		Degraded:    degraded,
	}
	metaOut := r.finishPostCommitLocked(prevGen, newGen, "", rec, readErr == nil, allItems, false, nil)
	if degraded {
		metaOut.Degraded = true
	}
	return RefreshCommitResult{
		CommitMeta: metaOut,
		Updated:    true,
	}, nil
}

// ApplyProbeResults 批量在短事务内落库探活结果（含凭据指纹防陈旧覆盖校验与行级乐观版本更新），
// 提交后推进共享 generation 并原地 reconcile 号池。
func (r *SQLAccountsRepository) ApplyProbeResults(ctx context.Context, updates []ProbeApply, meta WriteMeta, actor Actor, now time.Time) (ProbeCommitResult, error) {
	var zero ProbeCommitResult
	if r == nil || r.SQLAccountsDomain == nil || r.store == nil {
		return zero, errors.New("accounts: nil SQLAccountsRepository")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	if len(updates) == 0 {
		gen := r.Generation()
		return ProbeCommitResult{
			CommitMeta: CommitMeta{Generation: gen, CurrentGeneration: gen, PreviousGeneration: gen},
		}, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.checkWritableLocked(ctx); err != nil {
		return zero, err
	}

	var (
		prevGen           uint64
		newGen            uint64
		updated           int
		appliedIdentities = make([]string, 0, len(updates))
		skippedStale      = make([]string, 0)
		notFound          = make([]string, 0, min(len(updates), 50))
		errs              = make([]string, 0, min(len(updates), 50))
		allItems          []map[string]any
		nowMs             = now.UnixMilli()
	)
	txErr := r.store.WithTx(ctx, func(tx *gorm.DB) error {
		var err error
		prevGen, err = readDomainGenerationTx(tx, storage.DomainAccounts)
		if err != nil {
			return err
		}
		if meta.ExpectedGeneration != nil && *meta.ExpectedGeneration != prevGen {
			return &GenerationConflictError{Domain: "accounts", Expected: *meta.ExpectedGeneration, Current: prevGen}
		}
		rows, items, err := loadAllAccountRowsTx(tx)
		if err != nil {
			return err
		}
		for _, update := range updates {
			idx := indexAccountByProbeIdentity(items, update.Identity)
			if idx < 0 {
				if len(errs) < 50 {
					notFound = append(notFound, update.Identity)
					errs = append(errs, update.Identity+" not found")
				}
				continue
			}
			current, ok := SnapshotFromRaw(items[idx])
			if !ok {
				if len(errs) < 50 {
					errs = append(errs, update.Identity+" not found")
				}
				continue
			}
			if update.ExpectedCredDigest != "" && AccountProbeCredentialFingerprint(current) != update.ExpectedCredDigest {
				skippedStale = append(skippedStale, update.Identity)
				continue
			}
			transition := update.Transition
			if transition.RestoreAt == "" && strings.TrimSpace(update.RestoreAt) != "" {
				transition.RestoreAt = strings.TrimSpace(update.RestoreAt)
			}
			nextItem := snapshotToRaw(ApplyTransition(current, transition, now))
			if strings.TrimSpace(update.RestoreAt) != "" {
				nextItem["restore_at"] = strings.TrimSpace(update.RestoreAt)
			}
			updatedRow, err := updateAccountRowOptimisticTx(tx, rows[idx], nextItem, nowMs)
			if err != nil {
				return err
			}
			rows[idx] = updatedRow
			items[idx] = nextItem
			appliedIdentities = append(appliedIdentities, update.Identity)
			updated++
		}
		allItems = items
		if updated == 0 {
			return nil
		}
		prevGen, newGen, err = r.store.NextDomainGeneration(tx, storage.DomainAccounts, nowMs)
		return err
	})
	if txErr != nil {
		return zero, unwrapSQLAccountErr(txErr)
	}

	if updated == 0 {
		r.gen = prevGen
		return ProbeCommitResult{
			CommitMeta:        CommitMeta{Generation: prevGen, CurrentGeneration: prevGen, PreviousGeneration: prevGen},
			Updated:           0,
			AppliedIdentities: appliedIdentities,
			SkippedStale:      skippedStale,
			NotFound:          notFound,
			Errors:            errs,
		}, nil
	}

	rec := accountIdemRecord{
		Actor:       actor.ID,
		Fingerprint: domainFingerprint(actor.ID, "apply_probe_results", map[string]any{"updates": probeFingerprint(updates)}),
		Op:          "apply_probe_results",
		Updated:     updated,
		Errors:      append([]string(nil), errs...),
	}
	metaOut := r.finishPostCommitLocked(prevGen, newGen, "", rec, true, allItems, false, nil)
	return ProbeCommitResult{
		CommitMeta:        metaOut,
		Updated:           updated,
		AppliedIdentities: appliedIdentities,
		SkippedStale:      skippedStale,
		NotFound:          notFound,
		Errors:            errs,
	}, nil
}

// ======================== SQLAccountGroupsRepository ========================

// Upsert 创建或更新 jm_account_groups 记录，推进共享 generation 与 account_groups generation，
// 并原地刷新唯一 *proxy.GroupRegistry。
func (r *SQLAccountGroupsRepository) Upsert(ctx context.Context, input AccountGroupUpsert, meta WriteMeta, actor Actor) (AccountGroupResult, error) {
	if r == nil || r.SQLAccountsDomain == nil || r.store == nil {
		return AccountGroupResult{}, errors.New("accounts groups: nil SQLAccountGroupsRepository")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return AccountGroupResult{}, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.checkWritableLocked(ctx); err != nil {
		return AccountGroupResult{}, err
	}

	key := strings.TrimSpace(meta.IdempotencyKey)
	fp := domainFingerprint(actor.ID, "upsert_group", map[string]any{
		"id": input.ID, "name": input.Name, "proxy": input.Proxy,
		"proxy_group_id": input.ProxyGroupID, "enabled": input.Enabled,
		"notes": input.Notes, "create_only": input.CreateOnly,
	})
	if rec, err := r.checkIdemLocked(key, actor.ID, fp); err != nil {
		return AccountGroupResult{}, err
	} else if rec != nil {
		return r.replayGroupIdemLocked(ctx, rec)
	}

	id := proxy.SlugID(proxy.StripPrefix(input.ID, "group:"))
	if id == "" {
		id = proxy.SlugID(input.Name)
	}
	if id == "" {
		return AccountGroupResult{}, &ValidationError{Message: "account group id is required"}
	}
	idHash := storage.HashKeySHA256(id)
	name := strings.TrimSpace(input.Name)
	if name == "" {
		name = id
	}
	notes := strings.TrimSpace(input.Notes)

	var (
		prevGen      uint64
		newGen       uint64
		groups       []map[string]any
		upsertedItem map[string]any
		nowMs        = time.Now().UTC().UnixMilli()
	)
	txErr := r.store.WithTx(ctx, func(tx *gorm.DB) error {
		var err error
		prevGen, err = readDomainGenerationTx(tx, storage.DomainAccounts)
		if err != nil {
			return err
		}
		if meta.ExpectedGeneration != nil && *meta.ExpectedGeneration != prevGen {
			return &GenerationConflictError{Domain: "accounts", Expected: *meta.ExpectedGeneration, Current: prevGen}
		}

		var existing storage.AccountGroupRow
		findErr := tx.Where("group_id_hash = ?", idHash).First(&existing).Error
		var existingPtr *storage.AccountGroupRow
		if findErr == nil {
			existingPtr = &existing
		} else if !errors.Is(findErr, gorm.ErrRecordNotFound) {
			return findErr
		}

		if input.CreateOnly && existingPtr != nil {
			return &ValidationError{Message: "account group already exists"}
		}

		proxyRef, err := r.normalizeSQLAccountGroupProxyLocked(input.Proxy, input.ProxyGroupID, existingPtr)
		if err != nil {
			return err
		}
		proxyGroupID := sqlProxyGroupIDFromRef(proxyRef)

		if existingPtr == nil {
			row := storage.AccountGroupRow{
				GroupID:      id,
				GroupIDHash:  idHash,
				Name:         name,
				Proxy:        proxyRef,
				ProxyGroupID: proxyGroupID,
				Enabled:      input.Enabled,
				Notes:        storage.JSONText(notes),
				ExtraJSON:    storage.JSONText("{}"),
				Version:      1,
				CreatedAtMs:  nowMs,
				UpdatedAtMs:  nowMs,
			}
			if err := tx.Create(&row).Error; err != nil {
				return err
			}
		} else {
			res := tx.Model(&storage.AccountGroupRow{}).
				Where("seq_id = ? AND version = ?", existingPtr.SeqID, existingPtr.Version).
				Updates(map[string]any{
					"name":           name,
					"proxy":          proxyRef,
					"proxy_group_id": proxyGroupID,
					"enabled":        input.Enabled,
					"notes":          storage.JSONText(notes),
					"version":        existingPtr.Version + 1,
					"updated_at_ms":  nowMs,
				})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected != 1 {
				return &UnavailableError{Err: fmt.Errorf("optimistic concurrency conflict on account group %q", id)}
			}
		}

		prevGen, newGen, err = r.store.NextDomainGeneration(tx, storage.DomainAccounts, nowMs)
		if err != nil {
			return err
		}
		if _, _, err := r.store.NextDomainGeneration(tx, storage.DomainAccountGroups, nowMs); err != nil {
			return err
		}

		_, groups, err = loadAllGroupRowsTx(tx)
		if err != nil {
			return err
		}
		for _, g := range groups {
			if proxy.SlugID(cleanAccountString(g["id"])) == id {
				upsertedItem = g
				break
			}
		}
		diffMap := map[string]any{
			"name":    name,
			"enabled": input.Enabled,
			"proxy":   proxy.MaskProxyCredentials(proxyRef),
		}
		summaryPrefix := "创建账号分组"
		if existingPtr != nil {
			summaryPrefix = "更新账号分组"
			diffMap = map[string]any{
				"name":    map[string]any{"before": existingPtr.Name, "after": name},
				"enabled": map[string]any{"before": existingPtr.Enabled, "after": input.Enabled},
				"proxy":   map[string]any{"before": proxy.MaskProxyCredentials(existingPtr.Proxy), "after": proxy.MaskProxyCredentials(proxyRef)},
			}
		}
		return storage.RunTxAudit(ctx, tx, storage.TxAuditDetail{
			TargetType:  "account_group",
			TargetID:    id,
			TargetLabel: name,
			ScopeKind:   "single",
			Diff:        diffMap,
			Summary:     fmt.Sprintf("%s %s", summaryPrefix, name),
		})
	})
	if txErr != nil {
		return AccountGroupResult{}, unwrapSQLAccountErr(txErr)
	}

	rec := accountIdemRecord{
		Actor:       actor.ID,
		Fingerprint: fp,
		Op:          "upsert_group",
		GroupID:     id,
	}
	metaOut := r.finishPostCommitLocked(prevGen, newGen, key, rec, false, nil, true, groups)
	return AccountGroupResult{
		CommitMeta:  metaOut,
		Group:       upsertedItem,
		Groups:      groups,
		ProxyGroups: r.currentProxyGroupsLocked(),
	}, nil
}

// Delete 在单一短事务内原子解绑 jm_accounts 中引用该分组的账号并删除 jm_account_groups 记录，
// 提交后同步刷新 *proxy.GroupRegistry 并 reconcile *Pool。
func (r *SQLAccountGroupsRepository) Delete(ctx context.Context, groupID string, meta WriteMeta, actor Actor) (AccountGroupResult, error) {
	if r == nil || r.SQLAccountsDomain == nil || r.store == nil {
		return AccountGroupResult{}, errors.New("accounts groups: nil SQLAccountGroupsRepository")
	}
	groupID = proxy.SlugID(proxy.StripPrefix(groupID, "group:"))
	if groupID == "" {
		return AccountGroupResult{}, &ValidationError{Message: "account group id is required"}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return AccountGroupResult{}, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.checkWritableLocked(ctx); err != nil {
		return AccountGroupResult{}, err
	}

	key := strings.TrimSpace(meta.IdempotencyKey)
	fp := domainFingerprint(actor.ID, "delete_group", map[string]any{"id": groupID})
	if rec, err := r.checkIdemLocked(key, actor.ID, fp); err != nil {
		return AccountGroupResult{}, err
	} else if rec != nil {
		return r.replayGroupIdemLocked(ctx, rec)
	}

	idHash := storage.HashKeySHA256(groupID)
	var (
		prevGen  uint64
		newGen   uint64
		groups   []map[string]any
		allItems []map[string]any
		now      = time.Now().UTC()
		nowMs    = now.UnixMilli()
		nowStr   = now.Format(time.RFC3339Nano)
	)
	txErr := r.store.WithTx(ctx, func(tx *gorm.DB) error {
		var err error
		prevGen, err = readDomainGenerationTx(tx, storage.DomainAccounts)
		if err != nil {
			return err
		}
		if meta.ExpectedGeneration != nil && *meta.ExpectedGeneration != prevGen {
			return &GenerationConflictError{Domain: "accounts", Expected: *meta.ExpectedGeneration, Current: prevGen}
		}

		var groupRow storage.AccountGroupRow
		if err := tx.Where("group_id_hash = ?", idHash).First(&groupRow).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return &NotFoundError{Message: "account group not found"}
			}
			return err
		}

		// 在同一短事务内解绑所有属于该分组的账号（同步更新列与 payload_json）。
		var boundRows []storage.AccountRow
		if err := tx.Where("group_id = ?", groupID).Order("seq_id ASC").Find(&boundRows).Error; err != nil {
			return err
		}
		for _, accRow := range boundRows {
			item, decErr := accountRowToRaw(accRow)
			if decErr != nil {
				return decErr
			}
			item["group_id"] = ""
			item["updated_at"] = nowStr
			if _, err := updateAccountRowOptimisticTx(tx, accRow, item, nowMs); err != nil {
				return err
			}
		}

		delRes := tx.Where("seq_id = ? AND version = ?", groupRow.SeqID, groupRow.Version).Delete(&storage.AccountGroupRow{})
		if delRes.Error != nil {
			return delRes.Error
		}
		if delRes.RowsAffected != 1 {
			return &UnavailableError{Err: fmt.Errorf("optimistic concurrency conflict deleting account group %q", groupID)}
		}

		prevGen, newGen, err = r.store.NextDomainGeneration(tx, storage.DomainAccounts, nowMs)
		if err != nil {
			return err
		}
		if _, _, err := r.store.NextDomainGeneration(tx, storage.DomainAccountGroups, nowMs); err != nil {
			return err
		}

		_, groups, err = loadAllGroupRowsTx(tx)
		if err != nil {
			return err
		}
		_, allItems, err = loadAllAccountRowsTx(tx)
		if err != nil {
			return err
		}
		groupLabel := firstNonEmptyTrim(groupRow.Name, groupID)
		return storage.RunTxAudit(ctx, tx, storage.TxAuditDetail{
			TargetType:  "account_group",
			TargetID:    groupID,
			TargetLabel: groupLabel,
			ScopeKind:   "single",
			Scope: map[string]any{
				"group_name":       groupLabel,
				"unbound_accounts": len(boundRows),
			},
			Diff: map[string]any{
				"deleted":          true,
				"unbound_accounts": len(boundRows),
			},
			Summary: fmt.Sprintf("删除账号分组 %s（解绑 %d 个账号）", groupLabel, len(boundRows)),
		})
	})
	if txErr != nil {
		return AccountGroupResult{}, unwrapSQLAccountErr(txErr)
	}

	rec := accountIdemRecord{
		Actor:       actor.ID,
		Fingerprint: fp,
		Op:          "delete_group",
		GroupID:     groupID,
		Deleted:     groupID,
	}
	metaOut := r.finishPostCommitLocked(prevGen, newGen, key, rec, true, allItems, true, groups)
	return AccountGroupResult{
		CommitMeta:  metaOut,
		Deleted:     groupID,
		Groups:      groups,
		ProxyGroups: r.currentProxyGroupsLocked(),
		Items:       storage.AdminProjectAccounts(allItems),
	}, nil
}

// Bind 在单一短事务内批量将账号绑定到指定分组或解绑（GroupID 为空或 "__ungrouped__" 表示解绑），
// 支持 account_ids 严格稳定 ID 定位与旧版 access_tokens 兼容定位；
// 提交后推进共享 generation、刷新 *proxy.GroupRegistry 并 reconcile *Pool。
func (r *SQLAccountGroupsRepository) Bind(ctx context.Context, input AccountGroupBind, meta WriteMeta, actor Actor) (AccountGroupResult, error) {
	if r == nil || r.SQLAccountsDomain == nil || r.store == nil {
		return AccountGroupResult{}, errors.New("accounts groups: nil SQLAccountGroupsRepository")
	}
	targets, strictIDMode, valErr := input.ValidateBindTargets()
	if valErr != nil {
		return AccountGroupResult{}, valErr
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return AccountGroupResult{}, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.checkWritableLocked(ctx); err != nil {
		return AccountGroupResult{}, err
	}

	targetGroupID := strings.TrimSpace(input.GroupID)
	if targetGroupID == "__ungrouped__" {
		targetGroupID = ""
	} else if targetGroupID != "" {
		targetGroupID = proxy.SlugID(proxy.StripPrefix(targetGroupID, "group:"))
	}

	key := strings.TrimSpace(meta.IdempotencyKey)
	fpPayload := map[string]any{"tokens": targets, "group_id": targetGroupID}
	if strictIDMode {
		fpPayload = map[string]any{"account_ids": targets, "group_id": targetGroupID}
	}
	fp := domainFingerprint(actor.ID, "bind_accounts", fpPayload)
	if rec, err := r.checkIdemLocked(key, actor.ID, fp); err != nil {
		return AccountGroupResult{}, err
	} else if rec != nil {
		return r.replayGroupIdemLocked(ctx, rec)
	}

	var (
		prevGen  uint64
		newGen   uint64
		updated  int
		errs     = make([]string, 0, min(len(targets), 50))
		groups   []map[string]any
		allItems []map[string]any
		now      = time.Now().UTC()
		nowMs    = now.UnixMilli()
		nowStr   = now.Format(time.RFC3339Nano)
	)
	txErr := r.store.WithTx(ctx, func(tx *gorm.DB) error {
		var err error
		prevGen, err = readDomainGenerationTx(tx, storage.DomainAccounts)
		if err != nil {
			return err
		}
		if meta.ExpectedGeneration != nil && *meta.ExpectedGeneration != prevGen {
			return &GenerationConflictError{Domain: "accounts", Expected: *meta.ExpectedGeneration, Current: prevGen}
		}

		if targetGroupID != "" {
			exists, err := sqlAccountGroupExistsTx(tx, targetGroupID)
			if err != nil {
				return err
			}
			if !exists {
				return &NotFoundError{Message: "account group not found"}
			}
		}

		_, groups, err = loadAllGroupRowsTx(tx)
		if err != nil {
			return err
		}
		rows, items, err := loadAllAccountRowsTx(tx)
		if err != nil {
			return err
		}
		updatedIDs := make([]string, 0, min(len(targets), 50))
		for _, tok := range targets {
			var idx int
			if strictIDMode {
				idx = indexSQLAccountByStrictID(rows, items, tok)
			} else {
				idx = indexAccountByToken(items, tok)
				if idx < 0 && strings.HasPrefix(tok, "token:") {
					idx = indexAccountByOpaqueCredentialHash(items, tok)
				}
			}
			if idx < 0 {
				if len(errs) < 50 {
					errID := tok
					if !strings.HasPrefix(errID, "token:") {
						errID = opaqueAccountID(tok)
					}
					errs = append(errs, errID+" not found")
				}
				continue
			}
			if cleanAccountString(items[idx]["group_id"]) == targetGroupID {
				continue
			}
			nextItem := cloneAccountItem(items[idx])
			nextItem["group_id"] = targetGroupID
			nextItem["updated_at"] = nowStr
			updatedRow, err := updateAccountRowOptimisticTx(tx, rows[idx], nextItem, nowMs)
			if err != nil {
				return err
			}
			rows[idx] = updatedRow
			items[idx] = nextItem
			if len(updatedIDs) < 50 {
				updatedIDs = append(updatedIDs, updatedRow.AccountID)
			}
			updated++
		}
		allItems = items
		if updated > 0 {
			prevGen, newGen, err = r.store.NextDomainGeneration(tx, storage.DomainAccounts, nowMs)
			if err != nil {
				return err
			}
		}
		auditStatus := "succeeded"
		reasonCode := ""
		if updated > 0 && len(errs) > 0 {
			auditStatus = "partial"
			reasonCode = "partial_not_found"
		} else if updated == 0 && len(errs) > 0 {
			auditStatus = "failed"
			reasonCode = "targets_not_found"
		}
		groupLabel := targetGroupID
		if groupLabel == "" {
			groupLabel = "__ungrouped__"
		}
		return storage.RunTxAudit(ctx, tx, storage.TxAuditDetail{
			TargetType:  "account",
			TargetID:    targetGroupID,
			TargetLabel: groupLabel,
			ScopeKind:   "ids",
			Scope: map[string]any{
				"group_id":            targetGroupID,
				"requested_count":     len(targets),
				"updated_count":       updated,
				"error_count":         len(errs),
				"updated_account_ids": updatedIDs,
			},
			Diff: map[string]any{
				"group_id": targetGroupID,
				"updated":  updated,
			},
			Status:             auditStatus,
			ReasonCode:         reasonCode,
			Summary:            fmt.Sprintf("绑定账号至分组 %s：更新 %d，未命中 %d", groupLabel, updated, len(errs)),
			SkipIdempotencyKey: updated == 0,
		})
	})
	if txErr != nil {
		return AccountGroupResult{}, unwrapSQLAccountErr(txErr)
	}

	if updated == 0 {
		r.gen = prevGen
		return AccountGroupResult{
			CommitMeta:  CommitMeta{Generation: prevGen, CurrentGeneration: prevGen, PreviousGeneration: prevGen},
			Updated:     0,
			Errors:      errs,
			GroupID:     targetGroupID,
			Groups:      groups,
			ProxyGroups: r.currentProxyGroupsLocked(),
			Items:       storage.AdminProjectAccounts(allItems),
		}, nil
	}

	rec := accountIdemRecord{
		Actor:       actor.ID,
		Fingerprint: fp,
		Op:          "bind_accounts",
		GroupID:     targetGroupID,
		Updated:     updated,
		Errors:      append([]string(nil), errs...),
	}
	metaOut := r.finishPostCommitLocked(prevGen, newGen, key, rec, true, allItems, true, groups)
	return AccountGroupResult{
		CommitMeta:  metaOut,
		Updated:     updated,
		Errors:      errs,
		GroupID:     targetGroupID,
		Groups:      groups,
		ProxyGroups: r.currentProxyGroupsLocked(),
		Items:       storage.AdminProjectAccounts(allItems),
	}, nil
}

// ======================== 域内共享辅助方法 ========================

func (d *SQLAccountsDomain) checkWritableLocked(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if d.unavailableErr != nil {
		return &UnavailableError{Err: fmt.Errorf("repository unavailable: %w", d.unavailableErr)}
	}
	if d.store == nil || d.store.DB() == nil {
		return &UnavailableError{Err: fmt.Errorf("%w: accounts sql store is not initialized", storage.ErrDatabaseUnavailable)}
	}
	if d.store.IsMaintenance() {
		return &UnavailableError{Err: fmt.Errorf("storage in maintenance mode: %s", firstNonEmptyTrim(d.store.MaintenanceReason(), "restore_in_progress"))}
	}
	return nil
}

func (d *SQLAccountsDomain) checkIdemLocked(key, actorID, fp string) (*accountIdemRecord, error) {
	if key == "" {
		return nil, nil
	}
	if rec, ok := d.idem[key]; ok {
		if rec.Actor == actorID && rec.Fingerprint == fp {
			cp := rec
			return &cp, nil
		}
		return nil, &IdempotencyConflictError{Key: key}
	}
	return nil, nil
}

func (d *SQLAccountsDomain) trimIdemLocked() {
	if len(d.idem) <= accountsIdemMaxRecords {
		return
	}
	for len(d.idem) > accountsIdemMaxRecords && len(d.idemOrder) > 0 {
		oldest := d.idemOrder[0]
		d.idemOrder = d.idemOrder[1:]
		delete(d.idem, oldest)
	}
}

// finishPostCommitLocked 在 SQL 写事务已提交后执行不可取消的内存侧收敛：
// 更新共享 generation、原地刷新 *proxy.GroupRegistry、按同 generation 原地 reconcile *Pool、
// 并在提供 idempotency_key 时记录纯脱敏标量幂等结果。调用方必须已持有 d.mu。
func (d *SQLAccountsDomain) finishPostCommitLocked(prevGen, newGen uint64, idemKey string, rec accountIdemRecord, reconcilePool bool, items []map[string]any, syncRegistry bool, groups []map[string]any) CommitMeta {
	d.gen = newGen
	meta := CommitMeta{
		Generation:         newGen,
		CurrentGeneration:  newGen,
		PreviousGeneration: prevGen,
		Degraded:           rec.Degraded,
	}
	if syncRegistry {
		d.syncRegistryAccountGroupsLocked(groups)
	}
	if reconcilePool && d.pool != nil {
		rctx, cancel := context.WithTimeout(context.Background(), accountRestoreTimeout)
		err := d.pool.Reconcile(rctx, items, newGen)
		cancel()
		if err != nil {
			d.pool.MarkUnavailable(err)
			meta.Degraded = true
			rec.Degraded = true
		}
	}
	if idemKey != "" {
		if d.idem == nil {
			d.idem = map[string]accountIdemRecord{}
		}
		rec.Generation = meta.Generation
		rec.PreviousGeneration = meta.PreviousGeneration
		rec.Degraded = meta.Degraded
		d.idem[idemKey] = rec
		d.idemOrder = append(d.idemOrder, idemKey)
		d.trimIdemLocked()
	}
	return meta
}

func (d *SQLAccountsDomain) loadAllAccountsAfterCommit(ctx context.Context) ([]map[string]any, error) {
	_, items, err := loadAllAccountRowsTx(d.store.DB().WithContext(ctx))
	if err != nil {
		return nil, sanitizeSQLAccountErr(err)
	}
	return items, nil
}

func (d *SQLAccountsDomain) replayAccountIdemLocked(ctx context.Context, rec *accountIdemRecord) (AccountResult, error) {
	if rec == nil {
		return AccountResult{}, errors.New("accounts: nil idempotency record")
	}
	_, items, err := loadAllAccountRowsTx(d.store.DB().WithContext(ctx))
	if err != nil {
		return AccountResult{}, sanitizeSQLAccountErr(err)
	}
	curGen, genErr := d.store.GetDomainGeneration(ctx, storage.DomainAccounts)
	if genErr == nil {
		d.gen = curGen
	} else {
		curGen = d.gen
	}
	result := AccountResult{
		Added:           rec.Added,
		Skipped:         rec.Skipped,
		Refreshed:       rec.Refreshed,
		RefreshDeferred: rec.RefreshDeferred,
		Updated:         rec.Updated,
		Removed:         rec.Removed,
		Errors:          append([]string(nil), rec.Errors...),
		CommitMeta: CommitMeta{
			Generation:         rec.Generation,
			CurrentGeneration:  curGen,
			PreviousGeneration: rec.PreviousGeneration,
			Idempotent:         true,
			Degraded:           rec.Degraded,
		},
	}
	projected := storage.AdminProjectAccounts(items)
	switch rec.Op {
	case "create_accounts":
		if rec.ReturnItems {
			result.Items = projected
		} else {
			result.Items = []map[string]any{}
		}
	case "update_account":
		result.Items = projected
		for i, item := range items {
			if accountReplayID(item) == rec.AccountID && i < len(projected) {
				result.Item = projected[i]
				break
			}
		}
	case "batch_update_accounts":
		result.Items = projected
	case "delete_accounts":
		result.Items = []map[string]any{}
	default:
		return AccountResult{}, fmt.Errorf("accounts: unknown idempotency op %q", rec.Op)
	}
	return result, nil
}

func (d *SQLAccountsDomain) replayGroupIdemLocked(ctx context.Context, rec *accountIdemRecord) (AccountGroupResult, error) {
	if rec == nil {
		return AccountGroupResult{}, errors.New("accounts groups: nil idempotency record")
	}
	_, groups, err := loadAllGroupRowsTx(d.store.DB().WithContext(ctx))
	if err != nil {
		return AccountGroupResult{}, sanitizeSQLAccountErr(err)
	}
	curGen, genErr := d.store.GetDomainGeneration(ctx, storage.DomainAccounts)
	if genErr == nil {
		d.gen = curGen
	} else {
		curGen = d.gen
	}
	result := AccountGroupResult{
		Groups:      groups,
		ProxyGroups: d.currentProxyGroupsLocked(),
		Updated:     rec.Updated,
		Errors:      append([]string(nil), rec.Errors...),
		GroupID:     rec.GroupID,
		Deleted:     rec.Deleted,
		CommitMeta: CommitMeta{
			Generation:         rec.Generation,
			CurrentGeneration:  curGen,
			PreviousGeneration: rec.PreviousGeneration,
			Idempotent:         true,
			Degraded:           rec.Degraded,
		},
	}
	switch rec.Op {
	case "upsert_group":
		for _, g := range groups {
			if proxy.SlugID(cleanAccountString(g["id"])) == rec.GroupID {
				result.Group = g
				break
			}
		}
	case "delete_group", "bind_accounts":
		_, items, err := loadAllAccountRowsTx(d.store.DB().WithContext(ctx))
		if err != nil {
			return AccountGroupResult{}, sanitizeSQLAccountErr(err)
		}
		result.Items = storage.AdminProjectAccounts(items)
	default:
		return AccountGroupResult{}, fmt.Errorf("accounts groups: unknown idempotency op %q", rec.Op)
	}
	return result, nil
}

func (d *SQLAccountsDomain) validateCreateEntriesStaticLocked(entries []createPayloadEntry) error {
	for _, entry := range entries {
		item := entry.payload
		if err := d.validateAccountItemChannelLocked(cleanAccountString(item["source_type"]), cleanAccountString(item["channel_id"])); err != nil {
			return err
		}
		if status := cleanAccountString(item["status"]); status != "" && !IsKnownStatus(status) {
			return &ValidationError{Message: "unknown status"}
		}
		if err := d.validateProxyReferenceLocked(cleanAccountString(item["proxy"])); err != nil {
			return err
		}
	}
	return nil
}

func (d *SQLAccountsDomain) validateAccountItemChannelLocked(rawSource, rawChannel string) error {
	_, channelID, ok := ResolveAccountSourceAndChannel(rawSource, rawChannel)
	if !ok || !IsRetainedChannelID(channelID) || IsDeletedChannelID(channelID) {
		if rawChannel != "" && (!IsRetainedChannelID(rawChannel) || IsDeletedChannelID(rawChannel)) {
			return &ValidationError{Message: "unknown channel_id"}
		}
		return &ValidationError{Message: "unknown source_type"}
	}
	if d.channels != nil {
		if _, exists := d.channels.Get(channelID); !exists {
			return &ValidationError{Message: "unknown source_type"}
		}
	}
	return nil
}

func (d *SQLAccountsDomain) validateGroupIDTx(tx *gorm.DB, groupID string) error {
	groupID = strings.TrimSpace(groupID)
	if groupID == "" {
		return nil
	}
	normalized := proxy.SlugID(proxy.StripPrefix(groupID, "group:"))
	if normalized == "" {
		return &ValidationError{Message: "account group not found"}
	}
	exists, err := sqlAccountGroupExistsTx(tx, normalized)
	if err != nil {
		return err
	}
	if !exists {
		return &ValidationError{Message: "account group not found"}
	}
	return nil
}

func (d *SQLAccountsDomain) validateProxyReferenceLocked(value string) error {
	value = strings.TrimSpace(value)
	if value == "" || strings.EqualFold(value, "global") || strings.EqualFold(value, proxy.SourceDirect) {
		return nil
	}
	lower := strings.ToLower(value)
	if strings.HasPrefix(lower, "profile:") {
		id := proxy.SlugID(proxy.StripPrefix(value, "profile:"))
		if id == "" || !d.proxyProfileExistsLocked(id) {
			return &ValidationError{Message: "proxy profile not found"}
		}
		return nil
	}
	if strings.HasPrefix(lower, "group:") {
		id := proxy.SlugID(proxy.StripPrefix(value, "group:"))
		if id == "" || !d.proxyGroupExistsLocked(id) {
			return &ValidationError{Message: "proxy group not found"}
		}
	}
	return nil
}

func (d *SQLAccountsDomain) proxyProfileExistsLocked(id string) bool {
	if d.registry != nil {
		if _, ok := d.registry.NamedProfile(id); ok {
			return true
		}
	}
	if d.configStore != nil {
		for _, item := range d.configStore.ProxyProfiles() {
			if proxy.SlugID(cleanAccountString(item["id"])) == id {
				return true
			}
		}
	}
	return false
}

func (d *SQLAccountsDomain) proxyGroupExistsLocked(id string) bool {
	if d.registry != nil {
		if _, ok := d.registry.Group(id); ok {
			return true
		}
	}
	if d.configStore != nil {
		for _, item := range d.configStore.ProxyGroups() {
			if proxy.SlugID(cleanAccountString(item["id"])) == id {
				return true
			}
		}
	}
	return false
}

func (d *SQLAccountsDomain) normalizeSQLAccountGroupProxyLocked(proxyValue, proxyGroupID string, existing *storage.AccountGroupRow) (string, error) {
	ref := strings.TrimSpace(proxyValue)
	if strings.EqualFold(ref, "global") {
		return "", nil
	}
	if strings.EqualFold(ref, proxy.SourceDirect) {
		return proxy.SourceDirect, nil
	}
	if ref == "" {
		if legacy := strings.TrimSpace(proxyGroupID); legacy != "" {
			ref = "group:" + legacy
		}
	}
	if ref == "" {
		return "", nil
	}
	// 未变更的既有引用保留原值，兼容历史悬空引用。
	if existing != nil {
		prev := strings.TrimSpace(existing.Proxy)
		if prev != "" && (strings.EqualFold(ref, prev) || sqlAccountGroupDerivedProxy(existing) == ref) {
			return prev, nil
		}
	}
	// masked round-trip：与既有值掩码一致时保留原值，被篡改的掩码值拒绝写入。
	if looksMaskedCredential(ref) {
		if existing != nil {
			prev := strings.TrimSpace(existing.Proxy)
			if prev != "" && proxy.MaskProxyCredentials(prev) == ref {
				return prev, nil
			}
		}
		return "", &ValidationError{Message: "masked_value_requires_full_replacement"}
	}
	lower := strings.ToLower(ref)
	if strings.HasPrefix(lower, "profile:") {
		id := proxy.SlugID(proxy.StripPrefix(ref, "profile:"))
		if id == "" {
			return "", &ValidationError{Message: "proxy profile reference 缺少 id"}
		}
		if !d.proxyProfileExistsLocked(id) {
			return "", &ValidationError{Message: fmt.Sprintf("proxy profile %q 不存在", id)}
		}
		return "profile:" + id, nil
	}
	if strings.HasPrefix(lower, "group:") {
		id := proxy.SlugID(proxy.StripPrefix(ref, "group:"))
		if id == "" {
			return "", &ValidationError{Message: "proxy group reference 缺少 id"}
		}
		if !d.proxyGroupExistsLocked(id) {
			return "", &ValidationError{Message: fmt.Sprintf("proxy group %q 不存在", id)}
		}
		return "group:" + id, nil
	}
	normalized, err := normalizeAccountProxyValue(ref)
	if err != nil {
		return "", err
	}
	return normalized, nil
}

func (d *SQLAccountsDomain) applyAccountUpdateTxLocked(tx *gorm.DB, next, projected map[string]any, input AccountUpdateInput) (bool, error) {
	changed := false
	if input.Type != nil {
		value := strings.TrimSpace(*input.Type)
		if cleanAccountString(next["type"]) != value {
			next["type"] = value
			changed = true
		}
	}

	if input.SourceType != nil || input.ChannelID != nil {
		targetSource := cleanAccountString(next["source_type"])
		targetChannel := cleanAccountString(next["channel_id"])
		if input.SourceType != nil {
			targetSource = strings.TrimSpace(*input.SourceType)
			if targetSource == "" {
				return false, &ValidationError{Message: "unknown source_type"}
			}
			if input.ChannelID == nil {
				targetChannel = ""
			}
		}
		if input.ChannelID != nil {
			targetChannel = strings.TrimSpace(*input.ChannelID)
			if targetChannel == "" {
				return false, &ValidationError{Message: "unknown channel_id"}
			}
			if input.SourceType == nil && ChannelIDOf(targetSource, "") != strings.ToLower(targetChannel) {
				targetSource = ""
			}
		}
		resolvedSource, resolvedChannel, ok := ResolveAccountSourceAndChannel(targetSource, targetChannel)
		if !ok {
			if input.ChannelID != nil {
				return false, &ValidationError{Message: "unknown channel_id"}
			}
			return false, &ValidationError{Message: "unknown source_type"}
		}
		if err := d.validateAccountItemChannelLocked(resolvedSource, resolvedChannel); err != nil {
			return false, err
		}
		if cleanAccountString(next["source_type"]) != resolvedSource {
			next["source_type"] = resolvedSource
			changed = true
		}
		if input.ChannelID != nil {
			if cleanAccountString(next["channel_id"]) != resolvedChannel {
				next["channel_id"] = resolvedChannel
				changed = true
			}
		} else if _, had := next["channel_id"]; had && cleanAccountString(next["channel_id"]) != resolvedChannel {
			next["channel_id"] = resolvedChannel
			changed = true
		}
	}

	if input.Status != nil {
		value := NormalizeStatus(*input.Status)
		if !IsKnownStatus(value) {
			return false, &ValidationError{Message: "unknown status"}
		}
		if cleanAccountString(next["status"]) != value {
			next["status"] = value
			changed = true
		}
	}
	if input.Quota != nil {
		quota := *input.Quota
		if quota < 0 {
			return false, &ValidationError{Message: "quota must be a non-negative integer"}
		}
		prevQuota, hasPrev := parseSignedInt(next["quota"])
		if !hasPrev || prevQuota != quota {
			next["quota"] = quota
			changed = true
		}
	}
	if input.Proxy != nil {
		req := strings.TrimSpace(*input.Proxy)
		projectedProxy := strings.TrimSpace(cleanAccountString(projected["proxy"]))
		if req != "" && req == projectedProxy {
			// masked round-trip：与当前 raw 投影精确相等，保留 raw 值。
		} else if looksMaskedCredential(req) {
			return false, &ValidationError{Message: "masked_value_requires_full_replacement"}
		} else {
			normalized, err := normalizeAccountProxyValue(req)
			if err != nil {
				return false, err
			}
			if err := d.validateProxyReferenceLocked(normalized); err != nil {
				return false, err
			}
			if cleanAccountString(next["proxy"]) != normalized {
				next["proxy"] = normalized
				changed = true
			}
		}
	}
	if input.GroupID != nil {
		value := strings.TrimSpace(*input.GroupID)
		if err := d.validateGroupIDTx(tx, value); err != nil {
			return false, err
		}
		if value != "" {
			value = proxy.SlugID(proxy.StripPrefix(value, "group:"))
		}
		if cleanAccountString(next["group_id"]) != value {
			next["group_id"] = value
			changed = true
		}
	}
	if input.Notes != nil {
		value := strings.TrimSpace(*input.Notes)
		if cleanAccountString(next["notes"]) != value {
			next["notes"] = value
			changed = true
		}
	}
	freezeIDBeforeCredentialChange := func() {
		if cleanAccountString(next["id"]) == "" {
			if snap, ok := SnapshotFromRaw(next); ok && snap.Identity() != "" {
				next["id"] = snap.Identity()
			}
		}
	}
	if input.NewAccessToken != nil {
		req := strings.TrimSpace(*input.NewAccessToken)
		projectedAccess := strings.TrimSpace(cleanAccountString(projected["access_token"]))
		if req != "" && req == projectedAccess {
			// masked round-trip
		} else if looksMaskedCredential(req) {
			return false, &ValidationError{Message: "masked_value_requires_full_replacement"}
		} else if cleanAccountString(next["access_token"]) != req {
			freezeIDBeforeCredentialChange()
			next["access_token"] = req
			changed = true
		}
	}
	if input.RefreshToken != nil {
		req := strings.TrimSpace(*input.RefreshToken)
		projectedRefresh := strings.TrimSpace(cleanAccountString(projected["refresh_token"]))
		if req != "" && req == projectedRefresh {
			// masked round-trip
		} else if looksMaskedCredential(req) {
			return false, &ValidationError{Message: "masked_value_requires_full_replacement"}
		} else if cleanAccountString(next["refresh_token"]) != req {
			next["refresh_token"] = req
			changed = true
		}
	}
	if input.Cookie != nil {
		req := strings.TrimSpace(*input.Cookie)
		projectedCookie := strings.TrimSpace(cleanAccountString(projected["cookie"]))
		if req != "" && req == projectedCookie {
			// masked round-trip
		} else if looksMaskedCredential(req) {
			return false, &ValidationError{Message: "masked_value_requires_full_replacement"}
		} else if cleanAccountString(next["cookie"]) != req {
			freezeIDBeforeCredentialChange()
			next["cookie"] = req
			changed = true
		}
	}
	if input.SessionToken != nil {
		req := strings.TrimSpace(*input.SessionToken)
		projectedSession := strings.TrimSpace(cleanAccountString(projected["session_token"]))
		if req != "" && req == projectedSession {
			// masked round-trip
		} else if looksMaskedCredential(req) {
			return false, &ValidationError{Message: "masked_value_requires_full_replacement"}
		} else if cleanAccountString(next["session_token"]) != req {
			freezeIDBeforeCredentialChange()
			next["session_token"] = req
			delete(next, "sessionToken")
			changed = true
		}
	}
	if err := validateUpdatedAccountCredentials(next); err != nil {
		return false, err
	}
	if changed && (input.NewAccessToken != nil || input.SourceType != nil || input.ChannelID != nil) {
		tokenReplaced := input.NewAccessToken != nil
		resetIfUnclaimed := tokenReplaced || input.SourceType != nil
		syncChatGPTAccountMetadata(next, tokenReplaced, resetIfUnclaimed)
	}
	return changed, nil
}

// syncRegistryAccountGroupsLocked 在不替换 *proxy.GroupRegistry 指针的前提下，
// 将最新 jm_account_groups 列表原地同步至注册表，同时完整保留既有的 proxy_profiles、
// proxy_groups、默认/回退代理与 runtime 设置。
func (d *SQLAccountsDomain) syncRegistryAccountGroupsLocked(groups []map[string]any) {
	if d.registry == nil {
		return
	}
	var raw map[string]any
	if d.configStore != nil {
		raw = cloneMap(d.configStore.Raw())
		if raw == nil {
			raw = map[string]any{}
		}
		raw["account_groups"] = mapsToAnySlice(groups)
	} else {
		raw = registrySnapshotToConfigRaw(d.registry.Snapshot(), groups)
	}
	d.registry.ReloadFromConfig(raw)
}

func (d *SQLAccountsDomain) currentProxyGroupsLocked() []map[string]any {
	if d.configStore != nil {
		if list := d.configStore.ProxyGroups(); list != nil {
			return list
		}
	}
	if d.registry != nil {
		groups := d.registry.Groups()
		out := make([]map[string]any, 0, len(groups))
		for _, g := range groups {
			out = append(out, proxyGroupToMap(g))
		}
		return out
	}
	return []map[string]any{}
}

// ======================== 行映射与 SQL 辅助函数 ========================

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

func sqlAccountGroupExistsTx(tx *gorm.DB, groupID string) (bool, error) {
	id := proxy.SlugID(proxy.StripPrefix(groupID, "group:"))
	if id == "" {
		return false, nil
	}
	var count int64
	if err := tx.Model(&storage.AccountGroupRow{}).Where("group_id_hash = ?", storage.HashKeySHA256(id)).Count(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}

func loadAllAccountRowsTx(tx *gorm.DB) ([]storage.AccountRow, []map[string]any, error) {
	var rows []storage.AccountRow
	if err := tx.Order("seq_id ASC").Find(&rows).Error; err != nil {
		return nil, nil, err
	}
	items := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		raw, err := accountRowToRaw(row)
		if err != nil {
			return nil, nil, err
		}
		items = append(items, raw)
	}
	return rows, items, nil
}

func loadAllGroupRowsTx(tx *gorm.DB) ([]storage.AccountGroupRow, []map[string]any, error) {
	var rows []storage.AccountGroupRow
	if err := tx.Order("seq_id ASC").Find(&rows).Error; err != nil {
		return nil, nil, err
	}
	groups := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		m, err := accountGroupRowToMap(row)
		if err != nil {
			return nil, nil, err
		}
		groups = append(groups, m)
	}
	return rows, groups, nil
}

// findSingleAccountRowByStrictIDTx 仅按稳定不透明 ID 精确查找账号，绝不查询 token_hash 或回落至明文凭据匹配。
func findSingleAccountRowByStrictIDTx(tx *gorm.DB, targetID string) (storage.AccountRow, map[string]any, bool, error) {
	want := strings.TrimSpace(targetID)
	if want == "" {
		return storage.AccountRow{}, nil, false, nil
	}
	keyHash := storage.HashKeySHA256(want)
	var candidates []storage.AccountRow
	if err := tx.Where("account_id_hash = ?", keyHash).Order("seq_id ASC").Find(&candidates).Error; err != nil {
		return storage.AccountRow{}, nil, false, err
	}
	for _, row := range candidates {
		raw, err := accountRowToRaw(row)
		if err != nil {
			return storage.AccountRow{}, nil, false, err
		}
		if matchesStrictAccountID(raw, row.AccountID, want) {
			return row, raw, true, nil
		}
	}
	rows, items, err := loadAllAccountRowsTx(tx)
	if err != nil {
		return storage.AccountRow{}, nil, false, err
	}
	idx := indexSQLAccountByStrictID(rows, items, want)
	if idx < 0 {
		return storage.AccountRow{}, nil, false, nil
	}
	return rows[idx], items[idx], true, nil
}

func indexSQLAccountByStrictID(rows []storage.AccountRow, items []map[string]any, targetID string) int {
	want := strings.TrimSpace(targetID)
	if want == "" {
		return -1
	}
	for i, item := range items {
		rowID := ""
		if i < len(rows) {
			rowID = rows[i].AccountID
		}
		if matchesStrictAccountID(item, rowID, want) {
			return i
		}
	}
	return -1
}

// findSingleAccountRowTx 优先通过 account_id_hash / token_hash 索引 O(1) 定位账号，
// 未命中时回退全表扫描以兼容 account_id/user_id 别名与带显式 id 账号的派生 token:<10hex> 定位。
func findSingleAccountRowTx(tx *gorm.DB, key string) (storage.AccountRow, map[string]any, bool, error) {
	target := strings.TrimSpace(key)
	if target == "" {
		return storage.AccountRow{}, nil, false, nil
	}
	keyHash := storage.HashKeySHA256(target)
	var candidates []storage.AccountRow
	if err := tx.Where("account_id_hash = ? OR token_hash = ?", keyHash, keyHash).Order("seq_id ASC").Find(&candidates).Error; err != nil {
		return storage.AccountRow{}, nil, false, err
	}
	for _, row := range candidates {
		raw, err := accountRowToRaw(row)
		if err != nil {
			return storage.AccountRow{}, nil, false, err
		}
		if row.AccountID == target || accountItemMatchesKey(raw, target) {
			return row, raw, true, nil
		}
	}

	// 兜底：兼容 user_id / account_id 别名或 token:<10hex> 凭据哈希定位。
	rows, items, err := loadAllAccountRowsTx(tx)
	if err != nil {
		return storage.AccountRow{}, nil, false, err
	}
	idx := indexAccountByProbeIdentity(items, target)
	if idx < 0 {
		idx = indexAccountByToken(items, target)
	}
	if idx < 0 && strings.HasPrefix(target, "token:") {
		idx = indexAccountByOpaqueCredentialHash(items, target)
	}
	if idx < 0 {
		return storage.AccountRow{}, nil, false, nil
	}
	return rows[idx], items[idx], true, nil
}

func accountItemMatchesKey(item map[string]any, key string) bool {
	if item == nil {
		return false
	}
	if cleanAccountString(item["access_token"]) == key ||
		cleanAccountString(item["id"]) == key ||
		cleanAccountString(item["account_id"]) == key ||
		cleanAccountString(item["user_id"]) == key ||
		rawSessionToken(item) == key {
		return true
	}
	if snap, ok := SnapshotFromRaw(item); ok && snap.Identity() == key {
		return true
	}
	return false
}

func buildAccountRowFromRaw(item map[string]any, seqID uint64, version uint64, createdAtMs, nowMs int64) (storage.AccountRow, error) {
	if item == nil {
		return storage.AccountRow{}, &ValidationError{Message: "account item must be an object"}
	}
	snap, ok := SnapshotFromRaw(item)
	if !ok || snap.Identity() == "" {
		return storage.AccountRow{}, &ValidationError{Message: "invalid account record"}
	}
	accountID := snap.Identity()
	if len(accountID) > 128 {
		accountID = opaqueAccountID(accountID)
	}

	tokenSecret := cleanAccountString(item["access_token"])
	if tokenSecret == "" {
		tokenSecret = rawSessionToken(item)
	}
	if tokenSecret == "" {
		tokenSecret = canonicalCookie(rawCookie(item))
	}
	tokenHash := ""
	if tokenSecret != "" {
		tokenHash = storage.HashKeySHA256(tokenSecret)
	}

	payloadBytes, err := json.Marshal(item)
	if err != nil {
		return storage.AccountRow{}, fmt.Errorf("accounts: encode payload: %w", err)
	}

	if nowMs <= 0 {
		nowMs = time.Now().UTC().UnixMilli()
	}
	if createdAtMs <= 0 {
		if ts, ok := ParseTime(item["created_at"]); ok {
			createdAtMs = ts.UnixMilli()
		} else {
			createdAtMs = nowMs
		}
	}
	updatedAtMs := nowMs
	if ts, ok := ParseTime(item["updated_at"]); ok {
		updatedAtMs = ts.UnixMilli()
	}
	var cooldownMs int64
	if ts, ok := ParseTime(item["cooldown_until"]); ok {
		cooldownMs = ts.UnixMilli()
	} else if ts, ok := ParseTime(item["rate_limited_until"]); ok {
		cooldownMs = ts.UnixMilli()
	}
	var uploadCooldownMs int64
	if ts, ok := ParseTime(item["upload_cooldown_until"]); ok {
		uploadCooldownMs = ts.UnixMilli()
	}
	var lastCheckedMs int64
	if !snap.LastRemoteChecked.IsZero() {
		lastCheckedMs = snap.LastRemoteChecked.UnixMilli()
	}
	if version == 0 {
		version = 1
	}

	return storage.AccountRow{
		SeqID:               seqID,
		AccountID:           accountID,
		AccountIDHash:       storage.HashKeySHA256(accountID),
		TokenHash:           tokenHash,
		ChannelID:           snap.ChannelID,
		SourceType:          snap.SourceType,
		IsCodex:             snap.IsCodex,
		Status:              snap.Status,
		GroupID:             cleanAccountString(item["group_id"]),
		Quota:               snap.Quota,
		ImageQuotaUnknown:   snap.ImageQuotaUnknown,
		RemainingCredits:    parseOptionalFloat(item["remaining_credits"]),
		CooldownUntilMs:     cooldownMs,
		UploadCooldownUntil: uploadCooldownMs,
		LastRemoteCheckedMs: lastCheckedMs,
		PayloadJSON:         storage.JSONText(payloadBytes),
		Version:             version,
		CreatedAtMs:         createdAtMs,
		UpdatedAtMs:         updatedAtMs,
	}, nil
}

func updateAccountRowOptimisticTx(tx *gorm.DB, existing storage.AccountRow, nextItem map[string]any, nowMs int64) (storage.AccountRow, error) {
	nextVersion := existing.Version + 1
	if nextVersion == 0 {
		nextVersion = 1
	}
	nextRow, err := buildAccountRowFromRaw(nextItem, existing.SeqID, nextVersion, existing.CreatedAtMs, nowMs)
	if err != nil {
		return storage.AccountRow{}, err
	}
	if nowMs > nextRow.UpdatedAtMs {
		nextRow.UpdatedAtMs = nowMs
	}
	// 使用 map[string]any 更新，保证零值（false / 0 / "" / nil）均准确写入 SQLite/MySQL/PostgreSQL。
	res := tx.Model(&storage.AccountRow{}).
		Where("seq_id = ? AND version = ?", existing.SeqID, existing.Version).
		Updates(map[string]any{
			"account_id":               nextRow.AccountID,
			"account_id_hash":          nextRow.AccountIDHash,
			"token_hash":               nextRow.TokenHash,
			"channel_id":               nextRow.ChannelID,
			"source_type":              nextRow.SourceType,
			"is_codex":                 nextRow.IsCodex,
			"status":                   nextRow.Status,
			"group_id":                 nextRow.GroupID,
			"quota":                    nextRow.Quota,
			"image_quota_unknown":      nextRow.ImageQuotaUnknown,
			"remaining_credits":        nextRow.RemainingCredits,
			"cooldown_until_ms":        nextRow.CooldownUntilMs,
			"upload_cooldown_until_ms": nextRow.UploadCooldownUntil,
			"last_remote_checked_ms":   nextRow.LastRemoteCheckedMs,
			"payload_json":             nextRow.PayloadJSON,
			"version":                  nextRow.Version,
			"updated_at_ms":            nextRow.UpdatedAtMs,
		})
	if res.Error != nil {
		return storage.AccountRow{}, res.Error
	}
	if res.RowsAffected != 1 {
		return storage.AccountRow{}, &UnavailableError{Err: fmt.Errorf("optimistic concurrency conflict on account %s (version %d)", existing.AccountID, existing.Version)}
	}
	return nextRow, nil
}

func accountRowToRaw(row storage.AccountRow) (map[string]any, error) {
	text := strings.TrimSpace(string(row.PayloadJSON))
	if text == "" {
		return nil, fmt.Errorf("accounts: corrupt row seq_id=%d has empty payload_json", row.SeqID)
	}
	var raw map[string]any
	if err := jsonio.Unmarshal([]byte(text), &raw); err != nil || raw == nil {
		return nil, fmt.Errorf("accounts: corrupt row seq_id=%d payload_json invalid", row.SeqID)
	}
	if row.GroupID != "" {
		raw["group_id"] = row.GroupID
	} else if _, exists := raw["group_id"]; exists {
		raw["group_id"] = ""
	}
	return raw, nil
}

func accountGroupRowToMap(row storage.AccountGroupRow) (map[string]any, error) {
	out := map[string]any{}
	if extraText := strings.TrimSpace(string(row.ExtraJSON)); extraText != "" && extraText != "{}" {
		var extra map[string]any
		if err := jsonio.Unmarshal([]byte(extraText), &extra); err != nil {
			return nil, fmt.Errorf("accounts groups: corrupt row seq_id=%d extra_json invalid", row.SeqID)
		}
		for k, v := range extra {
			out[k] = v
		}
	}
	out["id"] = row.GroupID
	out["name"] = row.Name
	out["proxy"] = row.Proxy
	out["enabled"] = row.Enabled
	out["notes"] = string(row.Notes)
	if row.ProxyGroupID != "" {
		out["proxy_group_id"] = row.ProxyGroupID
	} else {
		delete(out, "proxy_group_id")
	}
	return out, nil
}

func sqlAccountGroupDerivedProxy(row *storage.AccountGroupRow) string {
	if row == nil {
		return ""
	}
	if p := strings.TrimSpace(row.Proxy); p != "" {
		if strings.EqualFold(p, "global") {
			return ""
		}
		return p
	}
	if legacy := strings.TrimSpace(row.ProxyGroupID); legacy != "" {
		return "group:" + legacy
	}
	return ""
}

func sqlProxyGroupIDFromRef(ref string) string {
	lower := strings.ToLower(strings.TrimSpace(ref))
	if !strings.HasPrefix(lower, "group:") {
		return ""
	}
	return proxy.SlugID(strings.TrimSpace(strings.SplitN(ref, ":", 2)[1]))
}

func parseOptionalFloat(value any) *float64 {
	var parsed float64
	switch typed := value.(type) {
	case nil:
		return nil
	case float64:
		parsed = typed
	case float32:
		parsed = float64(typed)
	case int:
		parsed = float64(typed)
	case int64:
		parsed = float64(typed)
	case json.Number:
		v, err := typed.Float64()
		if err != nil {
			return nil
		}
		parsed = v
	case string:
		text := strings.TrimSpace(typed)
		if text == "" {
			return nil
		}
		v, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return nil
		}
		parsed = v
	default:
		return nil
	}
	if math.IsNaN(parsed) || math.IsInf(parsed, 0) {
		return nil
	}
	return &parsed
}

func mapsToAnySlice(items []map[string]any) []any {
	out := make([]any, 0, len(items))
	for _, item := range items {
		if item == nil {
			continue
		}
		out = append(out, item)
	}
	return out
}

func intSliceToAnySlice(values []int) []any {
	out := make([]any, 0, len(values))
	for _, v := range values {
		out = append(out, v)
	}
	return out
}

func proxyGroupToMap(g proxy.Group) map[string]any {
	nodes := make([]any, 0, len(g.Nodes))
	for _, n := range g.Nodes {
		nm := map[string]any{
			"id":      n.ID,
			"name":    n.Name,
			"url":     n.URL,
			"enabled": n.IsEnabled(),
			"notes":   n.Notes,
		}
		if n.ImageConcurrencySet {
			nm["image_concurrency_limit"] = n.ImageConcurrencyLimit
		}
		nodes = append(nodes, nm)
	}
	return map[string]any{
		"id":                        g.ID,
		"name":                      g.Name,
		"enabled":                   g.IsEnabled(),
		"strategy":                  g.Strategy,
		"rotation_interval_minutes": g.RotationIntervalMinutes,
		"notes":                     g.Notes,
		"nodes":                     nodes,
	}
}

func registrySnapshotToConfigRaw(snap proxy.RegistrySnapshot, accountGroups []map[string]any) map[string]any {
	profiles := make([]any, 0, len(snap.NamedProfiles))
	for _, p := range snap.NamedProfiles {
		profiles = append(profiles, map[string]any{
			"id":       p.ID,
			"name":     p.Name,
			"proxy":    p.Proxy,
			"no_proxy": p.NoProxy,
			"enabled":  p.IsEnabled(),
			"notes":    p.Notes,
		})
	}
	groups := make([]any, 0, len(snap.Groups))
	for _, g := range snap.Groups {
		groups = append(groups, proxyGroupToMap(g))
	}
	raw := map[string]any{
		"proxy_profiles": profiles,
		"proxy_groups":   groups,
		"account_groups": mapsToAnySlice(accountGroups),
		"proxy":          snap.DefaultRef,
		"fallback_proxy": snap.FallbackRef,
		"proxy_runtime": map[string]any{
			"enabled":                    snap.Runtime.Enabled,
			"egress_mode":                snap.Runtime.EgressMode,
			"proxy_url":                  snap.Runtime.ProxyURL,
			"resource_proxy_url":         snap.Runtime.ResourceProxyURL,
			"skip_ssl_verify":            snap.Runtime.SkipSSLVerify,
			"reset_session_status_codes": intSliceToAnySlice(snap.Runtime.ResetSessionStatusCodes),
			"clearance": map[string]any{
				"enabled":          snap.Runtime.Clearance.Enabled,
				"mode":             snap.Runtime.Clearance.Mode,
				"cf_cookies":       snap.Runtime.Clearance.CFCookies,
				"cf_clearance":     snap.Runtime.Clearance.CFClearance,
				"user_agent":       snap.Runtime.Clearance.UserAgent,
				"flaresolverr_url": snap.Runtime.Clearance.FlareSolverrURL,
				"refresh_interval": snap.Runtime.Clearance.RefreshInterval,
				"timeout_sec":      snap.Runtime.Clearance.TimeoutSec,
			},
		},
	}
	return raw
}

// unwrapSQLAccountErr 将 SQLStore.WithTx 包装的领域错误还原为原始强类型错误，
// 其余底层数据库错误统一脱敏后返回，避免泄露凭据或连接串。
func unwrapSQLAccountErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if errors.Is(err, storage.ErrAuditIdempotencyConflict) {
		safe := observability.RedactAuth(proxy.MaskProxyCredentials(storage.SanitizeDBError(err)), 300)
		return fmt.Errorf("%w: %s", storage.ErrAuditIdempotencyConflict, safe)
	}
	if errors.Is(err, storage.ErrAuditUnavailable) {
		safe := observability.RedactAuth(proxy.MaskProxyCredentials(storage.SanitizeDBError(err)), 300)
		return fmt.Errorf("%w: %s", storage.ErrAuditUnavailable, safe)
	}
	var genErr *GenerationConflictError
	if errors.As(err, &genErr) {
		return genErr
	}
	var idemErr *IdempotencyConflictError
	if errors.As(err, &idemErr) {
		return idemErr
	}
	var notFoundErr *NotFoundError
	if errors.As(err, &notFoundErr) {
		return notFoundErr
	}
	var valErr *ValidationError
	if errors.As(err, &valErr) {
		return valErr
	}
	var unavailErr *UnavailableError
	if errors.As(err, &unavailErr) {
		return unavailErr
	}
	return sanitizeSQLAccountErr(err)
}

func safeAccountAuditLabel(item map[string]any, fallbackID string) string {
	if item != nil {
		if email := cleanAccountString(item["email"]); email != "" {
			return observability.RedactAuth(email, 200)
		}
		if uid := cleanAccountString(item["user_id"]); uid != "" && !looksLikeCredentialID(uid) {
			return observability.RedactAuth(uid, 200)
		}
	}
	return fallbackID
}

func buildAccountUpdateAuditDiff(before, after map[string]any, input AccountUpdateInput) map[string]any {
	diff := make(map[string]any)
	compareStr := func(field string, maskProxy bool) {
		b := cleanAccountString(before[field])
		a := cleanAccountString(after[field])
		if b == a {
			return
		}
		if maskProxy {
			b = proxy.MaskProxyCredentials(b)
			a = proxy.MaskProxyCredentials(a)
		}
		diff[field] = map[string]any{"before": b, "after": a}
	}
	compareStr("type", false)
	compareStr("source_type", false)
	compareStr("channel_id", false)
	compareStr("status", false)
	compareStr("group_id", false)
	compareStr("email", false)
	compareStr("notes", false)
	compareStr("proxy", true)
	if asInt(before["quota"]) != asInt(after["quota"]) {
		diff["quota"] = map[string]any{"before": asInt(before["quota"]), "after": asInt(after["quota"])}
	}
	// 凭据类字段一律只记 {"changed": true}，严禁保留前后原值。
	for _, secretField := range []string{"access_token", "refresh_token", "cookie", "session_token", "id_token"} {
		if cleanAccountString(before[secretField]) != cleanAccountString(after[secretField]) {
			diff[secretField] = map[string]any{"changed": true}
		}
	}
	if len(diff) == 0 && input.hasAnyField() {
		diff["updated"] = true
	}
	return diff
}

func sanitizeSQLAccountErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	safe := observability.RedactAuth(proxy.MaskProxyCredentials(storage.SanitizeDBError(err)), 400)
	return fmt.Errorf("%w: %s", storage.ErrDatabaseUnavailable, safe)
}

var (
	_ AccountRepository      = (*SQLAccountsRepository)(nil)
	_ AccountProbeRepository = (*SQLAccountsRepository)(nil)
	_ AccountRefreshStore    = (*SQLAccountsRepository)(nil)
	_ AccountGroupRepository = (*SQLAccountGroupsRepository)(nil)
)
