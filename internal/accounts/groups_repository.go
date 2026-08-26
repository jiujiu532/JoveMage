package accounts

// 本文件实现 Phase C3b Account Groups 域写核心（accounts transaction mutex +
// DomainAccounts generation/idempotency + 两文件事务）。
//
// 锁序固定为：accounts transaction mutex → config writeMu → storage read-back →
// pool reconcile 锁。AccountGroupRepository 持有唯一 mutex，串行化 upsert/delete/
// bind；delete 先写 accounts.json 解绑、再经 config.Store.DeleteAccountGroup 写
// config.json 删除 group，第二步失败用独立有界 context 恢复 accounts 快照，恢复
// 失败则整个 Accounts 域 fail-closed（unavailableErr + pool.MarkUnavailable）。
//
// owner gate（active+go 且 flag 开启）由 internal/httpapi 在调用前通过
// control.Manager.WithWrite(control.DomainAccounts, ...) 统一施加；本包不依赖
// control。成功后一次推进 DomainAccounts generation，原地刷新唯一 Proxy registry，
// 并按同 generation 原地 reconcile AccountPool（不替换 pool pointer）。
//
// 安全约束：
//   - idempotency record 只保存 actor、canonical fingerprint 与脱敏/标量 public
//     result（Updated/Errors/Deleted/Generation/Degraded），不保存 access_token /
//     cookie / proxy 凭据；replay 时从当前严格 reload/readback 重建 admin items。
//   - bind 错误回显 token 前缀（Python 兼容 token[:6]），不回显完整 token。
//   - accounts 写失败/补偿失败均不得把旧（可能含已删除凭据的）快照继续用于选择。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/storage"
)

const (
	// accountGroupIdemMaxRecords 是 accounts 域 idempotency 记录的 FIFO 上界。
	accountGroupIdemMaxRecords = 256
	// accountRestoreTimeout 保证请求取消后仍有一个有界窗口恢复/应用提交后的 side effect。
	accountRestoreTimeout = 5 * time.Second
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
type AccountGroupBind struct {
	AccessTokens []string
	GroupID      string
}

// AccountGroupResult 是一次 accounts 域写的结果投影。Generation 是本次/原提交的
// 域 generation，CurrentGeneration 是响应时域的当前 generation。
type AccountGroupResult struct {
	Group              map[string]any   `json:"group,omitempty"`
	Groups             []map[string]any `json:"groups"`
	ProxyGroups        []map[string]any `json:"proxy_groups,omitempty"`
	Updated            int              `json:"updated,omitempty"`
	Errors             []string         `json:"errors,omitempty"`
	GroupID            string           `json:"group_id,omitempty"`
	Deleted            string           `json:"deleted,omitempty"`
	Items              []map[string]any `json:"items,omitempty"`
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
	return fmt.Sprintf("accounts generation conflict: expected %d, current %d", e.Expected, e.Current)
}

// IdempotencyConflictError 表示同一 idempotency_key 已用于不同的请求。
type IdempotencyConflictError struct {
	Key string
}

func (e *IdempotencyConflictError) Error() string {
	return fmt.Sprintf("accounts idempotency conflict: key %q was already used with a different request", e.Key)
}

// NotFoundError 表示要操作的 account group 不存在（对应 Python 404）。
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
	return fmt.Sprintf("accounts groups unavailable: %v", e.Err)
}

func (e *UnavailableError) Unwrap() error { return e.Err }

// accountGroupIdemRecord 记录 accounts 域 idempotency_key 的绑定信息。
// 只保存脱敏/标量 public result（Updated/Errors/Groups 相关 id、generation、
// degraded）；绝不保存 Items / Group / Groups / ProxyGroups 等可能含 raw
// access_token 或明文代理 userinfo 的字段。replay 时从当前严格 reload/readback
// 重建 admin items（见 replayResultLocked），并保留原 commit generation。
type accountGroupIdemRecord struct {
	Actor              string
	Fingerprint        string
	Op                 string // "upsert_group" | "delete_group" | "bind_accounts"
	GroupID            string // upsert/delete 目标 group id；bind 的 group_id（空=解绑）
	Deleted            string
	Updated            int
	Errors             []string
	Generation         uint64 // 原 commit generation
	PreviousGeneration uint64
	Degraded           bool
}

// AccountGroupRepository 是 C3b 组合根对 HTTP 暴露的写端口。
type AccountGroupRepository interface {
	Generation() uint64
	Upsert(context.Context, AccountGroupUpsert, WriteMeta, Actor) (AccountGroupResult, error)
	Delete(context.Context, string, WriteMeta, Actor) (AccountGroupResult, error)
	Bind(context.Context, AccountGroupBind, WriteMeta, Actor) (AccountGroupResult, error)
}

// AccountGroupsRepository 是 accounts.json + account_groups 的双文件写仓库。
// 并发写经 mu 串行（accounts transaction mutex）；每次写先严格 reload 最新
// accounts.json，candidate 原子写 + read-back/checksum，成功后推进 gen。
// owner gate 由调用方（control.Manager.WithWrite）在 mu 外统一施加。恢复失败或
// 不可恢复的数据损坏时仓库持久 fail-closed。
type AccountGroupsRepository struct {
	configStore  *config.Store
	writer       storage.Writer
	registry     *proxy.GroupRegistry
	pool         *Pool
	accountsPath string

	mu             sync.Mutex
	gen            uint64
	idem           map[string]accountGroupIdemRecord
	idemOrder      []string
	unavailableErr error
}

// NewAccountGroupRepository 构造 C3b accounts 域仓库。accountsPath 来自
// storage.Writer.Paths() 的 accounts 路径（与 reader 同源）；configStore 复用唯一
// Config Store 的 writeMu/atomic 边界；registry/pool 为共享 pointer，写后原地刷新。
func NewAccountGroupRepository(configStore *config.Store, writer storage.Writer, accountsPath string, registry *proxy.GroupRegistry, pool *Pool) *AccountGroupsRepository {
	return &AccountGroupsRepository{
		configStore:  configStore,
		writer:       writer,
		registry:     registry,
		pool:         pool,
		accountsPath: accountsPath,
		idem:         map[string]accountGroupIdemRecord{},
	}
}

// Generation 返回当前 accounts 域 generation（供错误响应与展示）。
func (r *AccountGroupsRepository) Generation() uint64 {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.gen
}

// Upsert 创建或更新 account group（只写 config.json 的 account_groups，经 config
// Store 的 writeMu 原子写）。成功后一次推进 accounts generation 并原地刷新 Proxy
// registry；accounts.json 未变化，不 reconcile AccountPool。
func (r *AccountGroupsRepository) Upsert(ctx context.Context, input AccountGroupUpsert, meta WriteMeta, actor Actor) (AccountGroupResult, error) {
	if r == nil {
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
	prevGen := r.gen
	key := strings.TrimSpace(meta.IdempotencyKey)
	fp := groupFingerprint(actor.ID, "upsert_group", map[string]any{
		"id": input.ID, "name": input.Name, "proxy": input.Proxy,
		"proxy_group_id": input.ProxyGroupID, "enabled": input.Enabled,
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
		Proxy:        input.Proxy,
		ProxyGroupID: input.ProxyGroupID,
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
		Group:    cfgResult.Group,
		Groups:   cfgResult.Groups,
		Degraded: cfgResult.Degraded,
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
	if r == nil {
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
	fp := groupFingerprint(actor.ID, "delete_group", map[string]any{"id": groupID})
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
	// 1. 先写 accounts.json 解绑。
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
		return AccountGroupResult{}, fmt.Errorf("accounts groups: config delete failed after accounts unbind, accounts restored: %w", cfgErr)
	}
	result := AccountGroupResult{
		Deleted:  groupID,
		Groups:   cfgResult.Groups,
		Items:    storage.AdminProjectAccounts(readback),
		Degraded: degraded || cfgResult.Degraded,
	}
	return r.finishLocked(ctx, prevGen, "delete_group", groupID, fp, key, actor.ID, result, degraded || cfgResult.Degraded, true, readback)
}

// Bind 给一批 access_token 绑定/解绑 account group（只写 accounts.json）。
// 非空 group_id 必须是已存在的 account group。成功后一次推进 accounts generation、
// 原地刷新 Proxy registry，并按同 generation reconcile AccountPool。
func (r *AccountGroupsRepository) Bind(ctx context.Context, input AccountGroupBind, meta WriteMeta, actor Actor) (AccountGroupResult, error) {
	if r == nil {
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
	items, prevExists, err := r.reloadAccountsLocked()
	if err != nil {
		return AccountGroupResult{}, err
	}
	prevItems := cloneAccountItems(items)
	prevGen := r.gen
	key := strings.TrimSpace(meta.IdempotencyKey)
	fp := groupFingerprint(actor.ID, "bind_accounts", map[string]any{
		"tokens": input.AccessTokens, "group_id": input.GroupID,
	})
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
	var errs []string
	for _, token := range input.AccessTokens {
		idx := indexAccountByToken(items, token)
		if idx < 0 {
			errs = append(errs, tokenPrefix(token)+"... not found")
			continue
		}
		next[idx]["group_id"] = input.GroupID
		updated++
	}
	readback, degraded, err := r.commitAccountsLocked(ctx, next, prevItems, prevExists)
	if err != nil {
		return AccountGroupResult{}, err
	}
	result := AccountGroupResult{
		Updated:  updated,
		Errors:   errs,
		GroupID:  input.GroupID,
		Items:    storage.AdminProjectAccounts(readback),
		Degraded: degraded,
	}
	return r.finishLocked(ctx, prevGen, "bind_accounts", input.GroupID, fp, key, actor.ID, result, degraded, true, readback)
}

// checkIdemLocked 检查幂等键：命中同 actor 同 fingerprint 返回命中记录，否则返回
// IdempotencyConflictError；key 为空返回 nil。
func (r *AccountGroupsRepository) checkIdemLocked(key, actorID, fp string) (*accountGroupIdemRecord, error) {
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

// finishLocked 在成功提交后推进一次 accounts generation、写 idempotency 记录、
// 原地刷新唯一 Proxy registry，并按需以同 generation 原地 reconcile AccountPool。
// 到达此处时 durable 提交已成功，不得因请求取消而放弃 post-commit side effect
// （取消语义已由各写入口在提交前检查 ctx 处理；pool reconcile 内部使用独立有界
// context）。reconcile 失败把结果标记为 committed-but-degraded（degraded=true），
// 并把 pool 置为 unavailable，禁止继续用旧快照选择账号。
func (r *AccountGroupsRepository) finishLocked(ctx context.Context, prevGen uint64, op, groupID, fp, idemKey, actorID string, result AccountGroupResult, degraded, reconcile bool, readback []map[string]any) (AccountGroupResult, error) {
	r.gen = prevGen + 1
	result.Generation = prevGen + 1
	result.CurrentGeneration = prevGen + 1
	result.PreviousGeneration = prevGen
	result.Degraded = degraded
	// 原地刷新唯一 Proxy registry（account_groups 的 proxy 引用可能变化）。
	if r.registry != nil && r.configStore != nil {
		r.registry.ReloadFromConfig(r.configStore.Raw())
	}
	// accounts.json 变化时按同 generation 原地 reconcile AccountPool（不替换 pointer）。
	// 失败 → committed-but-degraded：200 响应 degraded=true，且 idempotency 记录保存
	// 该 degraded 事实，禁止 pool 继续使用旧的（可能含已删除凭据的）快照。
	if reconcile && r.pool != nil {
		if r.reconcilePoolAfterCommit(readback, r.gen) {
			result.Degraded = true
		}
	}
	// idempotency 记录只保存脱敏/标量字段（不保存 Items/Group/Groups/ProxyGroups）。
	if idemKey != "" {
		if r.idem == nil {
			r.idem = map[string]accountGroupIdemRecord{}
		}
		r.idem[idemKey] = accountGroupIdemRecord{
			Actor:              actorID,
			Fingerprint:        fp,
			Op:                 op,
			GroupID:            groupID,
			Deleted:            result.Deleted,
			Updated:            result.Updated,
			Errors:             result.Errors,
			Generation:         result.Generation,
			PreviousGeneration: result.PreviousGeneration,
			Degraded:           result.Degraded,
		}
		r.idemOrder = append(r.idemOrder, idemKey)
		r.trimIdem()
	}
	return result, nil
}

// reconcilePoolAfterCommit 用独立有界 context 原地 reconcile AccountPool：durable
// 已提交，请求在提交后被取消时 side effect 仍完成。返回 true 表示 reconcile 失败，
// 调用方必须把结果标记 committed-but-degraded；pool 已 fail-closed，下次同
// generation read-back 重试恢复。
func (r *AccountGroupsRepository) reconcilePoolAfterCommit(readback []map[string]any, generation uint64) bool {
	rctx, cancel := context.WithTimeout(context.Background(), accountRestoreTimeout)
	defer cancel()
	if err := r.pool.Reconcile(rctx, readback, generation); err != nil {
		r.pool.MarkUnavailable(err)
		return true
	}
	return false
}

// replayIdemLocked 重建一次幂等重放的完整 public result：从当前严格 reload/readback
// 重建 admin items / group 投影，保留原 commit generation，并附加 current generation
// 与 idempotent 标记。调用方必须已持有 r.mu。
func (r *AccountGroupsRepository) replayIdemLocked(rec *accountGroupIdemRecord) (AccountGroupResult, error) {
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
func (r *AccountGroupsRepository) replayResultLocked(rec accountGroupIdemRecord) (AccountGroupResult, error) {
	groups, proxyGroups := r.currentGroupsLocked()
	result := AccountGroupResult{
		Groups:             groups,
		ProxyGroups:        proxyGroups,
		Updated:            rec.Updated,
		Errors:             rec.Errors,
		GroupID:            rec.GroupID,
		Deleted:            rec.Deleted,
		Generation:         rec.Generation,
		PreviousGeneration: rec.PreviousGeneration,
		Degraded:           rec.Degraded,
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
// 调用方必须已持有 r.mu。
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

// commitAccountsLocked 执行 accounts.json 原子写（含 `.bak`）并 read-back/checksum
// 校验，成功后返回 read-back 原始列表。主文件替换成功但 `.bak` 失败时返回 degraded
// （BackupError 语义）。read-back/checksum 失败时用写前快照恢复。
func (r *AccountGroupsRepository) commitAccountsLocked(ctx context.Context, next []map[string]any, prev []map[string]any, prevExists bool) ([]map[string]any, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if r.writer == nil {
		return nil, false, errors.New("accounts groups: no accounts writer configured")
	}
	if strings.TrimSpace(r.accountsPath) == "" {
		return nil, false, errors.New("accounts groups: accounts path is empty")
	}
	if next == nil {
		next = []map[string]any{}
	}
	degraded := false
	err := r.writer.SaveAccounts(ctx, next)
	if err != nil {
		var backupErr *jsonio.BackupError
		if errors.As(err, &backupErr) {
			degraded = true
		} else {
			return nil, false, err
		}
	}
	readback, readErr := readAccountsPrimary(r.accountsPath)
	if readErr != nil {
		restoreErr := r.restoreAccountsLocked(r.accountsPath, prev, prevExists)
		return nil, false, fmt.Errorf("accounts groups: read-back failed after write: %w (restore: %v)", readErr, restoreErr)
	}
	candChecksum, err := jsonio.Checksum(next)
	if err != nil {
		return nil, false, fmt.Errorf("accounts groups: checksum encode: %w", err)
	}
	readChecksum, err := jsonio.Checksum(readback)
	if err != nil {
		return nil, false, fmt.Errorf("accounts groups: read-back checksum encode: %w", err)
	}
	if candChecksum != readChecksum {
		restoreErr := r.restoreAccountsLocked(r.accountsPath, prev, prevExists)
		return nil, false, fmt.Errorf("accounts groups: read-back checksum mismatch: primary changed unexpectedly (restore: %v)", restoreErr)
	}
	return readback, degraded, nil
}

// restoreAccountsLocked 使用独立的有界 context 恢复写前 accounts 快照；恢复失败会
// 持久标记仓库 unavailable，后续写全部 fail-closed。
func (r *AccountGroupsRepository) restoreAccountsLocked(path string, prev []map[string]any, prevExists bool) error {
	restoreCtx, cancel := context.WithTimeout(context.Background(), accountRestoreTimeout)
	defer cancel()
	err := restoreAccounts(restoreCtx, path, prev, prevExists)
	if err != nil {
		// 恢复失败时同时把 AccountPool 置为 unavailable：磁盘状态可能与 pool 快照
		// 不一致（可能含已删除凭据），禁止继续用旧快照选择账号（fail-closed）。
		r.failClosedLocked(fmt.Errorf("accounts snapshot restore failed: %w", err))
	}
	return err
}

// failClosedLocked 把 Accounts 域持久标记 unavailable，并同步把 AccountPool 置为
// unavailable（禁止继续用旧快照选择账号）。调用方必须已持有 r.mu。
func (r *AccountGroupsRepository) failClosedLocked(err error) {
	r.unavailableErr = err
	if r.pool != nil {
		r.pool.MarkUnavailable(err)
	}
}

// reloadAccountsLocked 每次写前严格读取最新 accounts.json（保留 unknown 字段）。
// 主文件损坏时从 `.bak` 恢复读取；两者都不存在表示首次初始化，返回空列表；
// 任一文件存在但两者均不可解码时返回 UnavailableError 并 fail-closed，禁止把
// 损坏数据静默当成空列表覆盖。
func (r *AccountGroupsRepository) reloadAccountsLocked() ([]map[string]any, bool, error) {
	if r.unavailableErr != nil {
		return nil, false, &UnavailableError{Err: fmt.Errorf("repository unavailable: %w", r.unavailableErr)}
	}
	if strings.TrimSpace(r.accountsPath) == "" {
		return nil, false, &UnavailableError{Err: errors.New("accounts path is empty")}
	}
	items, exists, err := readAccountsSnapshot(r.accountsPath)
	if err != nil {
		return nil, false, &UnavailableError{Err: fmt.Errorf("accounts snapshot reload failed: %w", err)}
	}
	return items, exists, nil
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

func (r *AccountGroupsRepository) trimIdem() {
	if len(r.idem) <= accountGroupIdemMaxRecords {
		return
	}
	for len(r.idem) > accountGroupIdemMaxRecords && len(r.idemOrder) > 0 {
		oldest := r.idemOrder[0]
		r.idemOrder = r.idemOrder[1:]
		delete(r.idem, oldest)
	}
}

// groupFingerprint 计算 accounts 域写 idempotency 的 canonical fingerprint。
func groupFingerprint(actor, op string, payload map[string]any) string {
	sum, err := jsonio.Checksum(map[string]any{"actor": actor, "op": op, "payload": payload})
	if err != nil {
		return fmt.Sprintf("%s:%s", actor, op)
	}
	return sum
}

// indexAccountByToken 返回 items 中 access_token/id/user_id 匹配的索引；不存在
// 返回 -1（对齐 Python account_service.update_account 的匹配语义）。
func indexAccountByToken(items []map[string]any, token string) int {
	key := strings.TrimSpace(token)
	for i, item := range items {
		if item == nil {
			continue
		}
		if cleanAccountString(item["access_token"]) == key ||
			cleanAccountString(item["id"]) == key ||
			cleanAccountString(item["user_id"]) == key {
			return i
		}
	}
	return -1
}

// tokenPrefix 只回显 token 前 6 字符（Python `token[:6]` 兼容），不回显完整 token。
func tokenPrefix(token string) string {
	text := strings.TrimSpace(token)
	if len(text) > 6 {
		return text[:6]
	}
	return text
}

func cleanAccountString(value any) string {
	return strings.TrimSpace(asString(value))
}

// cloneAccountItem 深拷贝单条 raw account（保留 unknown 字段与 json.Number 精度）。
func cloneAccountItem(item map[string]any) map[string]any {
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

func cloneAccountItems(items []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		out = append(out, cloneAccountItem(item))
	}
	return out
}

// readAccountsSnapshot 严格读取 accounts.json。主文件有效时使用主文件；主文件损坏
// 或 JSON 可解码但域形状非法、且 `.bak` 有效时使用备份；两者都不存在表示首次初始化
// （exists=false）。任何其它错误或「两者均坏」都必须 fail-closed。
func readAccountsSnapshot(path string) ([]map[string]any, bool, error) {
	var payload any
	status, readErr := jsonio.ReadJSON(path, &payload)
	if readErr == nil {
		items, decodeErr := decodeAccountsItems(payload)
		if decodeErr != nil {
			if status.Recovered {
				return nil, false, decodeErr
			}
			bak, bakOK, bakErr := readBackupAccountsList(path)
			if bakErr != nil {
				return nil, false, bakErr
			}
			if bakOK {
				return bak, true, nil
			}
			return nil, false, decodeErr
		}
		return items, true, nil
	}
	if jsonio.IsReadNotExist(readErr) {
		return nil, false, nil
	}
	return nil, false, fmt.Errorf("accounts groups: snapshot failed: %w", readErr)
}

// readBackupAccountsList 只读取 `.bak` 文件并做域形状校验；返回 ok=false 表示备份
// 缺失/不可解码/形状非法（调用方保留主文件形状错误并 fail-closed）。
func readBackupAccountsList(path string) ([]map[string]any, bool, error) {
	bakPath := jsonio.BackupPath(path)
	raw, readErr := os.ReadFile(bakPath)
	if readErr != nil {
		if errors.Is(readErr, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, readErr
	}
	var payload any
	if err := jsonio.Unmarshal(raw, &payload); err != nil {
		return nil, false, nil
	}
	items, decodeErr := decodeAccountsItems(payload)
	if decodeErr != nil {
		return nil, false, nil
	}
	return items, true, nil
}

// readAccountsPrimary 只读 accounts.json 主文件（不做 `.bak` 兜底），用于写前快照
// 与 read-back/checksum 校验。
func readAccountsPrimary(path string) ([]map[string]any, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var payload any
	if err := jsonio.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	return decodeAccountsItems(payload)
}

// decodeAccountsItems 校验并解码 accounts 根为 object 列表（accounts.json 是纯 list）。
func decodeAccountsItems(payload any) ([]map[string]any, error) {
	raw, ok := payload.([]any)
	if !ok {
		return nil, errors.New("accounts groups: accounts root must be an array")
	}
	out := make([]map[string]any, 0, len(raw))
	for index, item := range raw {
		object, ok := item.(map[string]any)
		if !ok || object == nil {
			return nil, fmt.Errorf("accounts groups: account item %d must be an object", index)
		}
		out = append(out, cloneAccountItem(object))
	}
	return out, nil
}

// restoreAccounts 用写前快照回写 accounts 主文件；prevExists=false 表示写前文件与
// 备份均不存在，恢复为不存在（删除本次写产生的主文件与 .bak）。
func restoreAccounts(ctx context.Context, path string, prev []map[string]any, prevExists bool) error {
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
	if prev == nil {
		prev = []map[string]any{}
	}
	return jsonio.WriteJSON(ctx, path, prev, jsonio.WithBackup())
}

var _ AccountGroupRepository = (*AccountGroupsRepository)(nil)
