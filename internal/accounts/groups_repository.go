package accounts

// 本文件实现 Phase C3b Account Groups 域写核心（共享 AccountsDomain 的 accounts
// transaction mutex + DomainAccounts generation/idempotency + 两文件事务）。
//
// AccountGroupsRepository embed 共享 AccountsDomain（mu/gen/idem/unavailableErr +
// raw JSON writer/accounts path/Proxy registry/AccountPool）。锁序固定为：
// accounts transaction mutex → config writeMu → storage read-back → pool reconcile 锁。
// delete 先写 accounts.json 解绑、再经 config.Store.DeleteAccountGroup 写 config.json
// 删除 group，第二步失败用独立有界 context 恢复 accounts 快照，恢复失败则整个
// Accounts 域 fail-closed（unavailableErr + pool.MarkUnavailable）。
//
// owner gate（active+go 且 flag 开启）由 internal/httpapi 在调用前通过
// control.Manager.WithWrite(control.DomainAccounts, ...) 统一施加；本包不依赖 control。
// 成功后一次推进共享 AccountsDomain generation，原地刷新唯一 Proxy registry，并按同
// generation 原地 reconcile AccountPool（不替换 pool pointer）。
//
// 安全约束：
//   - idempotency record 只保存 actor、canonical fingerprint 与脱敏/标量 public
//     result（Updated/Errors/Deleted/Generation/Degraded），不保存 access_token /
//     cookie / proxy 凭据；replay 时从当前严格 reload/readback 重建 admin items。
//   - bind 错误回显 token 前缀（Python 兼容 token[:6]），不回显完整 token。
//   - accounts 写失败/补偿失败均不得把旧（可能含已删除凭据的）快照继续用于选择。

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/storage"
)

// WriteMeta 是 accounts 域写请求的控制元信息（不写入任何文件）。
type WriteMeta struct {
	ExpectedGeneration *uint64
	IdempotencyKey     string
}

// Actor 标识发起写操作的调用方。
type Actor struct {
	ID string
}

// AccountGroupUpsert 是 account group upsert 的 DTO（HTTP 层解析 body 后传入）。
type AccountGroupUpsert struct {
	ID           string
	Name         string
	Proxy        string
	ProxyGroupID string
	Enabled      bool
	Notes        string
	CreateOnly   bool
}

// AccountGroupBind 是 bind/unbind 的 DTO。GroupID 为空表示解绑（__ungrouped__）。
// AccountIDs 为 ID 专用严格定位字段，与 AccessTokens 互斥且禁止空集合。
type AccountGroupBind struct {
	AccessTokens  []string
	AccountIDs    []string
	HasAccountIDs bool
	GroupID       string
}

// ValidateBindTargets 校验并归一化绑组目标：禁止 account_ids 与 access_tokens 同时非空或传入空 account_ids。
func (b AccountGroupBind) ValidateBindTargets() (targets []string, strictIDMode bool, err error) {
	tokens := uniqueTokens(b.AccessTokens)
	accountIDs := uniqueTokens(b.AccountIDs)
	hasStrict := b.HasAccountIDs || b.AccountIDs != nil
	if len(tokens) > 0 && len(accountIDs) > 0 {
		return nil, false, &ValidationError{Message: "account_ids 与 access_tokens 不能同时传入"}
	}
	if hasStrict {
		if len(accountIDs) == 0 {
			return nil, true, &ValidationError{Message: "account_ids 不能为空"}
		}
		return accountIDs, true, nil
	}
	if len(tokens) == 0 {
		return nil, false, &ValidationError{Message: "access_tokens is required"}
	}
	return tokens, false, nil
}

// AccountGroupResult 是一次 accounts 域写的结果投影。CommitMeta 被平铺为
// generation / current_generation / previous_generation / idempotent / degraded。
type AccountGroupResult struct {
	CommitMeta
	Group       map[string]any   `json:"group,omitempty"`
	Groups      []map[string]any `json:"groups"`
	ProxyGroups []map[string]any `json:"proxy_groups,omitempty"`
	Updated     int              `json:"updated,omitempty"`
	Errors      []string         `json:"errors,omitempty"`
	GroupID     string           `json:"group_id,omitempty"`
	Deleted     string           `json:"deleted,omitempty"`
	Items       []map[string]any `json:"items,omitempty"`
}

// GenerationConflictError 表示 expected_generation 与当前 generation 不匹配。
type GenerationConflictError struct {
	Domain   string
	Expected uint64
	Current  uint64
}

func (e *GenerationConflictError) Error() string {
	return fmt.Sprintf("accounts generation conflict: expected %d, current %d", e.Expected, e.Current)
}

// IdempotencyConflictError 表示同一 idempotency_key 已用于不同的请求。
type IdempotencyConflictError struct {
	Key string
}

func (e *IdempotencyConflictError) Error() string {
	return fmt.Sprintf("accounts idempotency conflict: key %q was already used with a different request", e.Key)
}

// NotFoundError 表示要操作的 account group / account 不存在（对应 Python 404）。
type NotFoundError struct {
	Message string
}

func (e *NotFoundError) Error() string { return e.Message }

// ValidationError 表示业务校验失败（对应 Python ValueError → 400）。
type ValidationError struct {
	Message string
}

func (e *ValidationError) Error() string { return e.Message }

// UnavailableError 表示 Accounts 域仓库 fail-closed（恢复失败/数据损坏），
// 后续写与选择全部拒绝，直到恢复。
type UnavailableError struct {
	Err error
}

func (e *UnavailableError) Error() string {
	return fmt.Sprintf("accounts unavailable: %v", e.Err)
}

func (e *UnavailableError) Unwrap() error { return e.Err }

// AccountGroupRepository 是 C3b 组合根对 HTTP 暴露的写端口。
type AccountGroupRepository interface {
	Generation() uint64
	Upsert(context.Context, AccountGroupUpsert, WriteMeta, Actor) (AccountGroupResult, error)
	Delete(context.Context, string, WriteMeta, Actor) (AccountGroupResult, error)
	Bind(context.Context, AccountGroupBind, WriteMeta, Actor) (AccountGroupResult, error)
}

// AccountGroupsRepository 是 accounts.json + account_groups 的双文件写仓库。
// 并发写经共享 AccountsDomain.mu 串行；每次写先严格 reload 最新 accounts.json，
// candidate 原子写 + read-back/checksum，成功后推进共享 gen。owner gate 由调用方
// （control.Manager.WithWrite）在 mu 外统一施加。恢复失败或不可恢复的数据损坏时
// 共享域持久 fail-closed（C3b/C3c 同时阻断）。
type AccountGroupsRepository struct {
	*AccountsDomain
}

// NewAccountGroupRepository 构造 C3b accounts 域仓库（兼容旧 5 参数签名）：内部创建
// 唯一 AccountsDomain。组合根若同时装配 C3c Accounts，必须改用 NewAccountsDomain +
// FromDomain/NewAccountsRepository 共享同一域实例。
func NewAccountGroupRepository(configStore *config.Store, writer storage.Writer, accountsPath string, registry *proxy.GroupRegistry, pool *Pool) *AccountGroupsRepository {
	return &AccountGroupsRepository{AccountsDomain: NewAccountsDomain(configStore, writer, accountsPath, registry, pool)}
}

// FromAccountDomain 用共享 AccountsDomain 构造 C3b 仓库（与 C3c 共用同一实例）。
func FromAccountDomain(domain *AccountsDomain) *AccountGroupsRepository {
	if domain == nil {
		domain = NewAccountsDomain(nil, nil, "", nil, nil)
	}
	return &AccountGroupsRepository{AccountsDomain: domain}
}

// Upsert 创建或更新 account group（只写 config.json 的 account_groups，经 config
// Store 的 writeMu 原子写）。成功后一次推进 accounts generation 并原地刷新 Proxy
// registry；accounts.json 未变化，不 reconcile AccountPool。
func (r *AccountGroupsRepository) Upsert(ctx context.Context, input AccountGroupUpsert, meta WriteMeta, actor Actor) (AccountGroupResult, error) {
	if r == nil || r.AccountsDomain == nil {
		return AccountGroupResult{}, errors.New("accounts groups: nil AccountGroupsRepository")
	}
	if err := ctx.Err(); err != nil {
		return AccountGroupResult{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return AccountGroupResult{}, err
	}
	if r.unavailableErr != nil {
		return AccountGroupResult{}, &UnavailableError{Err: fmt.Errorf("repository unavailable: %w", r.unavailableErr)}
	}
	proxyValue := strings.TrimSpace(input.Proxy)
	proxyGroupID := strings.TrimSpace(input.ProxyGroupID)
	if strings.EqualFold(proxyValue, proxy.SourceDirect) {
		proxyValue = proxy.SourceDirect
		proxyGroupID = ""
	}
	prevGen := r.gen
	key := strings.TrimSpace(meta.IdempotencyKey)
	fp := domainFingerprint(actor.ID, "upsert_group", map[string]any{
		"id": input.ID, "name": input.Name, "proxy": proxyValue,
		"proxy_group_id": proxyGroupID, "enabled": input.Enabled,
		"notes": input.Notes, "create_only": input.CreateOnly,
	})
	if rec, err := r.checkIdemLocked(key, actor.ID, fp); err != nil {
		return AccountGroupResult{}, err
	} else if rec != nil {
		return r.replayIdemLocked(rec)
	}
	if meta.ExpectedGeneration != nil && *meta.ExpectedGeneration != prevGen {
		return AccountGroupResult{}, &GenerationConflictError{Domain: "accounts", Expected: *meta.ExpectedGeneration, Current: prevGen}
	}
	cfgResult, err := r.configStore.UpsertAccountGroup(ctx, config.AccountGroupInput{
		ID:           input.ID,
		Name:         input.Name,
		Proxy:        proxyValue,
		ProxyGroupID: proxyGroupID,
		Enabled:      input.Enabled,
		Notes:        input.Notes,
		CreateOnly:   input.CreateOnly,
	})
	if err != nil {
		var restoreErr *config.AccountGroupRestoreError
		if errors.As(err, &restoreErr) {
			// config.json 写失败且恢复失败：Accounts 域整体 fail-closed。
			r.failClosedLocked(fmt.Errorf("config upsert restore failed: %w", err))
			return AccountGroupResult{}, &UnavailableError{Err: fmt.Errorf("config upsert failed and config restore failed: %w", err)}
		}
		return AccountGroupResult{}, err
	}
	result := AccountGroupResult{
		Group:  cfgResult.Group,
		Groups: cfgResult.Groups,
		CommitMeta: CommitMeta{
			Degraded: cfgResult.Degraded,
		},
	}
	groupID := proxy.SlugID(cleanAccountString(cfgResult.Group["id"]))
	return r.finishLocked(ctx, prevGen, "upsert_group", groupID, fp, key, actor.ID, result, cfgResult.Degraded, false, nil)
}

// Delete 删除 account group，并在同一事务内清空所有绑定账号的 group_id：
//  1. 先写 accounts.json 解绑（read-back/checksum）。
//  2. 再经 config.Store.DeleteAccountGroup 写 config.json 删除 group。
//  3. 第二步失败 → 用独立有界 context 恢复 accounts 快照；恢复失败 → Accounts 域
//     fail-closed（unavailableErr + pool.MarkUnavailable）。
//
// 成功后一次推进 accounts generation，原地刷新 Proxy registry，并按同 generation
// reconcile AccountPool。
func (r *AccountGroupsRepository) Delete(ctx context.Context, groupID string, meta WriteMeta, actor Actor) (AccountGroupResult, error) {
	if r == nil || r.AccountsDomain == nil {
		return AccountGroupResult{}, errors.New("accounts groups: nil AccountGroupsRepository")
	}
	groupID = proxy.SlugID(proxy.StripPrefix(groupID, "group:"))
	if groupID == "" {
		return AccountGroupResult{}, &ValidationError{Message: "account group id is required"}
	}
	if err := ctx.Err(); err != nil {
		return AccountGroupResult{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return AccountGroupResult{}, err
	}
	items, prevExists, err := r.reloadAccountsLocked()
	if err != nil {
		return AccountGroupResult{}, err
	}
	prevItems := cloneAccountItems(items)
	prevGen := r.gen
	key := strings.TrimSpace(meta.IdempotencyKey)
	fp := domainFingerprint(actor.ID, "delete_group", map[string]any{"id": groupID})
	if rec, err := r.checkIdemLocked(key, actor.ID, fp); err != nil {
		return AccountGroupResult{}, err
	} else if rec != nil {
		return r.replayIdemLocked(rec)
	}
	if meta.ExpectedGeneration != nil && *meta.ExpectedGeneration != prevGen {
		return AccountGroupResult{}, &GenerationConflictError{Domain: "accounts", Expected: *meta.ExpectedGeneration, Current: prevGen}
	}
	// 先校验 group 存在，避免无谓地先写 accounts。
	if !r.accountGroupExistsLocked(groupID) {
		return AccountGroupResult{}, &NotFoundError{Message: "account group not found"}
	}
	// 1. 先写 accounts.json 解绑；先落 durable intent marker，使进程在两文件提交
	// 中途崩溃时，重启能够 fail-closed，而不是把半提交状态当作一致状态。
	if err := writeAccountGroupsTxnMarker(r.accountsPath, groupID); err != nil {
		return AccountGroupResult{}, fmt.Errorf("accounts groups: transaction marker failed: %w", err)
	}
	next := cloneAccountItems(items)
	for i, item := range next {
		if item == nil {
			continue
		}
		if cleanAccountString(item["group_id"]) == groupID {
			next[i]["group_id"] = ""
		}
	}
	readback, degraded, err := r.commitAccountsLocked(ctx, next, prevItems, prevExists)
	if err != nil {
		return AccountGroupResult{}, err
	}
	// 2. 再写 config.json 删除 group。第二步失败 → 补偿恢复 accounts。
	cfgResult, cfgErr := r.configStore.DeleteAccountGroup(ctx, groupID)
	if cfgErr != nil {
		var cfgRestoreErr *config.AccountGroupRestoreError
		configRestoreFailed := errors.As(cfgErr, &cfgRestoreErr)
		restoreErr := r.restoreAccountsLocked(r.accountsPath, prevItems, prevExists)
		if restoreErr != nil {
			return AccountGroupResult{}, &UnavailableError{Err: fmt.Errorf("config delete failed and accounts restore failed: %v (config: %w)", restoreErr, cfgErr)}
		}
		if configRestoreFailed {
			// accounts 恢复成功但 config.json 恢复失败：磁盘仍不一致，域整体 fail-closed。
			r.failClosedLocked(fmt.Errorf("config delete restore failed: %w", cfgErr))
			return AccountGroupResult{}, &UnavailableError{Err: fmt.Errorf("config delete failed and config restore failed: %w", cfgErr)}
		}
		clearAccountGroupsTxnMarker(r.accountsPath)
		return AccountGroupResult{}, fmt.Errorf("accounts groups: config delete failed after accounts unbind, accounts restored: %w", cfgErr)
	}
	clearAccountGroupsTxnMarker(r.accountsPath)
	result := AccountGroupResult{
		Deleted: groupID,
		Groups:  cfgResult.Groups,
		Items:   storage.AdminProjectAccounts(readback),
		CommitMeta: CommitMeta{
			Degraded: degraded || cfgResult.Degraded,
		},
	}
	return r.finishLocked(ctx, prevGen, "delete_group", groupID, fp, key, actor.ID, result, degraded || cfgResult.Degraded, true, readback)
}

// Bind 给一批账号（严格稳定 ID account_ids 或旧版 access_tokens）绑定/解绑 account group（只写 accounts.json）。
// 非空 group_id 必须是已存在的 account group。成功后一次推进 accounts generation、
// 原地刷新 Proxy registry，并按同 generation reconcile AccountPool。
func (r *AccountGroupsRepository) Bind(ctx context.Context, input AccountGroupBind, meta WriteMeta, actor Actor) (AccountGroupResult, error) {
	if r == nil || r.AccountsDomain == nil {
		return AccountGroupResult{}, errors.New("accounts groups: nil AccountGroupsRepository")
	}
	targets, strictIDMode, valErr := input.ValidateBindTargets()
	if valErr != nil {
		return AccountGroupResult{}, valErr
	}
	if err := ctx.Err(); err != nil {
		return AccountGroupResult{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return AccountGroupResult{}, err
	}
	items, prevExists, err := r.reloadAccountsLocked()
	if err != nil {
		return AccountGroupResult{}, err
	}
	prevItems := cloneAccountItems(items)
	prevGen := r.gen
	key := strings.TrimSpace(meta.IdempotencyKey)
	fpPayload := map[string]any{"tokens": targets, "group_id": input.GroupID}
	if strictIDMode {
		fpPayload = map[string]any{"account_ids": targets, "group_id": input.GroupID}
	}
	fp := domainFingerprint(actor.ID, "bind_accounts", fpPayload)
	if rec, err := r.checkIdemLocked(key, actor.ID, fp); err != nil {
		return AccountGroupResult{}, err
	} else if rec != nil {
		return r.replayIdemLocked(rec)
	}
	if meta.ExpectedGeneration != nil && *meta.ExpectedGeneration != prevGen {
		return AccountGroupResult{}, &GenerationConflictError{Domain: "accounts", Expected: *meta.ExpectedGeneration, Current: prevGen}
	}
	// 非空 group_id 必须存在（读取 config 最新 account_groups）。
	if input.GroupID != "" && !r.accountGroupExistsLocked(input.GroupID) {
		return AccountGroupResult{}, &NotFoundError{Message: "account group not found"}
	}
	next := cloneAccountItems(items)
	updated := 0
	errs := make([]string, 0, min(len(targets), 50))
	for _, target := range targets {
		var idx int
		if strictIDMode {
			idx = indexAccountByStrictID(items, target)
		} else {
			idx = indexAccountByToken(items, target)
		}
		if idx < 0 {
			if len(errs) < 50 {
				errID := target
				if !strings.HasPrefix(errID, "token:") {
					errID = opaqueAccountID(target)
				}
				errs = append(errs, errID+" not found")
			}
			continue
		}
		if cleanAccountString(items[idx]["group_id"]) == input.GroupID {
			continue
		}
		next[idx]["group_id"] = input.GroupID
		updated++
	}
	if updated == 0 {
		groups, proxyGroups := r.currentGroupsLocked()
		result := AccountGroupResult{
			Updated:     0,
			Errors:      errs,
			GroupID:     input.GroupID,
			Groups:      groups,
			ProxyGroups: proxyGroups,
			Items:       storage.AdminProjectAccounts(items),
		}
		result.Generation = prevGen
		result.CurrentGeneration = prevGen
		result.PreviousGeneration = prevGen
		return result, nil
	}
	readback, degraded, err := r.commitAccountsLocked(ctx, next, prevItems, prevExists)
	if err != nil {
		return AccountGroupResult{}, err
	}
	result := AccountGroupResult{
		Updated: updated,
		Errors:  errs,
		GroupID: input.GroupID,
		Items:   storage.AdminProjectAccounts(readback),
		CommitMeta: CommitMeta{
			Degraded: degraded,
		},
	}
	return r.finishLocked(ctx, prevGen, "bind_accounts", input.GroupID, fp, key, actor.ID, result, degraded, true, readback)
}

// finishLocked 在 C3b 成功提交后推进共享 generation、写 idempotency 记录、原地刷新
// Proxy registry、按需 reconcile AccountPool。结果投影使用 C3b 的 AccountGroupResult。
func (r *AccountGroupsRepository) finishLocked(ctx context.Context, prevGen uint64, op, groupID, fp, idemKey, actorID string, result AccountGroupResult, degraded, reconcile bool, readback []map[string]any) (AccountGroupResult, error) {
	rec := accountIdemRecord{
		Actor:       actorID,
		Fingerprint: fp,
		Op:          op,
		GroupID:     groupID,
		Deleted:     result.Deleted,
		Updated:     result.Updated,
		Errors:      result.Errors,
		Degraded:    degraded,
	}
	meta, err := r.AccountsDomain.commitSideEffectsLocked(ctx, prevGen, op, fp, idemKey, actorID, rec, reconcile, readback)
	if err != nil {
		return result, err
	}
	result.CommitMeta = meta
	return result, nil
}

// replayIdemLocked 重建一次幂等重放的完整 public result：从当前严格 reload/readback
// 重建 admin items / group 投影，保留原 commit generation，并附加 current generation
// 与 idempotent 标记。调用方必须已持有 d.mu。
func (r *AccountGroupsRepository) replayIdemLocked(rec *accountIdemRecord) (AccountGroupResult, error) {
	if rec == nil {
		return AccountGroupResult{}, errors.New("accounts groups: nil idempotency record")
	}
	result, err := r.replayResultLocked(*rec)
	if err != nil {
		return AccountGroupResult{}, err
	}
	result.Idempotent = true
	result.CurrentGeneration = r.gen
	return result, nil
}

// replayResultLocked 根据幂等记录的操作类型与当前严格状态重建 public result。
// bind/delete 的 admin items 从当前 accounts.json 严格 reload/readback 重建（绝不
// 使用缓存的历史 Items，避免把 raw access_token 保存进 idempotency 记录）。
func (r *AccountGroupsRepository) replayResultLocked(rec accountIdemRecord) (AccountGroupResult, error) {
	groups, proxyGroups := r.currentGroupsLocked()
	result := AccountGroupResult{
		Groups:      groups,
		ProxyGroups: proxyGroups,
		Updated:     rec.Updated,
		Errors:      rec.Errors,
		GroupID:     rec.GroupID,
		Deleted:     rec.Deleted,
		CommitMeta: CommitMeta{
			Generation:         rec.Generation,
			PreviousGeneration: rec.PreviousGeneration,
			Degraded:           rec.Degraded,
		},
	}
	switch rec.Op {
	case "upsert_group":
		for _, group := range groups {
			if proxy.SlugID(cleanAccountString(group["id"])) == rec.GroupID {
				result.Group = group
				break
			}
		}
	case "delete_group", "bind_accounts":
		items, _, err := r.reloadAccountsLocked()
		if err != nil {
			return AccountGroupResult{}, err
		}
		result.Items = storage.AdminProjectAccounts(items)
	default:
		return AccountGroupResult{}, fmt.Errorf("accounts groups: unknown idempotency op %q", rec.Op)
	}
	return result, nil
}

// currentGroupsLocked 返回当前 config 的 account_groups / proxy_groups 投影。
// 调用方必须已持有 d.mu。
func (r *AccountGroupsRepository) currentGroupsLocked() ([]map[string]any, []map[string]any) {
	if r.configStore == nil {
		return []map[string]any{}, []map[string]any{}
	}
	groups := r.configStore.AccountGroups()
	if groups == nil {
		groups = []map[string]any{}
	}
	proxyGroups := r.configStore.ProxyGroups()
	if proxyGroups == nil {
		proxyGroups = []map[string]any{}
	}
	return groups, proxyGroups
}

// accountGroupExistsLocked 检查 account group 是否存在（读取 config 最新列表）。
func (r *AccountGroupsRepository) accountGroupExistsLocked(id string) bool {
	for _, group := range r.configStore.AccountGroups() {
		if proxy.SlugID(cleanAccountString(group["id"])) == id {
			return true
		}
	}
	return false
}

var _ AccountGroupRepository = (*AccountGroupsRepository)(nil)
