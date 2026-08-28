package accounts

// 本文件实现 Phase C3c Accounts 域写核心（共享 AccountsDomain 的 accounts
// transaction mutex + DomainAccounts generation/idempotency + 同步本地管理写入）。
//
// 覆盖旧 Vue 兼容的同步路由：POST /api/accounts（create/import）、
// POST /api/accounts/update（patch）、POST /api/accounts/batch-update（status 批量）、
// DELETE /api/accounts（批量删除）。`as_task=true` 由 HTTP 层拒绝（task_owner_python），
// 本仓库不创建任何 Go task，也不访问网络（refresh:true 只本地保存 + refresh_deferred）。
//
// 安全约束：
//   - idempotency record 只保存脱敏/标量字段，绝不缓存 Items/raw credential/proxy；
//     replay 从当前严格 reload 重建 admin items。
//   - create/import 按 access_token 去重；Firefly 稳定身份发生 credential 变化时拒绝；
//     cookie-only Firefly 返回 network_refresh_required，不访问 Adobe；重复-only 请求是成功 no-op。
//   - update 使用字段存在语义；显式字段值未变化是成功 no-op；masked cookie/proxy
//     只有与当前 raw 投影精确相等时保留 raw，任何其它 masked 输入均拒绝。
//   - batch errors 最多 50 条且只使用 opaque account identity，不回显 token 前缀。
//   - 写响应 item(s) 使用 storage.AdminProjectAccounts：只恢复顶层 access_token，
//     refresh/id token、cookie 等其余 credential 递归 [REDACTED]。
//   - 不执行「限流自动删除」或 Firefly token alias 轮换（Python owner 行为）。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/storage"
)

// AccountCreateInput 是 POST /api/accounts 的 DTO（HTTP 层解析 body 后传入）。
// Refresh 语义：Go 永不访问网络，已有 access token 本地保存并标记 deferred。
type AccountCreateInput struct {
	Tokens      []string
	Accounts    []map[string]any
	Refresh     bool
	ReturnItems bool
}

// AccountUpdateInput 是 POST /api/accounts/update 的 DTO。指针字段区分「未传」与
// 显式设置；AccessToken 是必填定位键。Quota 为严格整数（HTTP 层已校验）。
type AccountUpdateInput struct {
	AccessToken string
	Type        *string
	SourceType  *string
	Status      *string
	Quota       *int
	Proxy       *string
	GroupID     *string
	Cookie      *string
}

// hasAnyField 报告除 access_token 外是否还有任何更新字段。
func (u AccountUpdateInput) hasAnyField() bool {
	return u.Type != nil || u.SourceType != nil || u.Status != nil || u.Quota != nil ||
		u.Proxy != nil || u.GroupID != nil || u.Cookie != nil
}

// AccountDeleteInput 是 DELETE /api/accounts 的 DTO。
type AccountDeleteInput struct {
	Tokens []string
}

// AccountBatchUpdateInput 是 POST /api/accounts/batch-update 的 DTO。
// Action 优先于 Status；两者都空时返回 400。
type AccountBatchUpdateInput struct {
	AccessTokens []string
	Status       string
	Action       string
}

// AccountResult 是一次 C3c accounts 写的结果投影。CommitMeta 被平铺为
// generation / current_generation / previous_generation / idempotent / degraded。
type AccountResult struct {
	CommitMeta
	Item            map[string]any   `json:"item,omitempty"`
	Added           int              `json:"added,omitempty"`
	Skipped         int              `json:"skipped,omitempty"`
	Items           []map[string]any `json:"items,omitempty"`
	Refreshed       int              `json:"refreshed,omitempty"`
	Errors          []string         `json:"errors,omitempty"`
	RefreshDeferred bool             `json:"refresh_deferred,omitempty"`
	Removed         int              `json:"removed,omitempty"`
	Updated         int              `json:"updated,omitempty"`
}

// AccountRepository 是 C3c 组合根对 HTTP 暴露的写端口。
type AccountRepository interface {
	Generation() uint64
	Create(context.Context, AccountCreateInput, WriteMeta, Actor) (AccountResult, error)
	Update(context.Context, AccountUpdateInput, WriteMeta, Actor) (AccountResult, error)
	Delete(context.Context, AccountDeleteInput, WriteMeta, Actor) (AccountResult, error)
	BatchUpdate(context.Context, AccountBatchUpdateInput, WriteMeta, Actor) (AccountResult, error)
}

// AccountsRepository 是 accounts.json 的 C3c 写仓库。embed 共享 AccountsDomain，
// 与 C3b AccountGroupsRepository 共用同一把 transaction mutex / generation /
// idempotency / unavailable 状态。owner gate 由调用方统一施加。
type AccountsRepository struct {
	*AccountsDomain
}

// NewAccountsRepository 用共享 AccountsDomain 构造 C3c 仓库。组合根必须把同一
// domain 实例同时传给 C3b/C3c，确保共享状态。
func NewAccountsRepository(domain *AccountsDomain) *AccountsRepository {
	if domain == nil {
		domain = NewAccountsDomain(nil, nil, "", nil, nil)
	}
	return &AccountsRepository{AccountsDomain: domain}
}

// Create 导入/创建账号：对 tokens 与 accounts 去重并规范化，写入 accounts.json。
//   - refresh:true 永不访问网络：已有 access token 本地保存，refreshed=0，
//     refresh_deferred=true（非旁路 token 存在时）。
//   - cookie-only Firefly（无 access token）→ 不访问 Adobe，整体无有效 token 时
//     返回 400 network_refresh_required；有其它有效 token 时记入 errors。
//   - 写响应 items 使用 AdminProjectAccounts（仅顶层 access_token 可见）。
func (r *AccountsRepository) Create(ctx context.Context, input AccountCreateInput, meta WriteMeta, actor Actor) (AccountResult, error) {
	if r == nil || r.AccountsDomain == nil {
		return AccountResult{}, errors.New("accounts: nil AccountsRepository")
	}
	if err := ctx.Err(); err != nil {
		return AccountResult{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return AccountResult{}, err
	}
	items, prevExists, err := r.reloadAccountsLocked()
	if err != nil {
		return AccountResult{}, err
	}
	prevItems := cloneAccountItems(items)
	prevGen := r.gen
	key := strings.TrimSpace(meta.IdempotencyKey)
	fp := domainFingerprint(actor.ID, "create_accounts", map[string]any{
		"tokens": input.Tokens, "accounts": input.Accounts,
		"refresh": input.Refresh, "return_items": input.ReturnItems,
	})
	if rec, err := r.checkIdemLocked(key, actor.ID, fp); err != nil {
		return AccountResult{}, err
	} else if rec != nil {
		return r.replayIdemLocked(rec)
	}
	if meta.ExpectedGeneration != nil && *meta.ExpectedGeneration != prevGen {
		return AccountResult{}, &GenerationConflictError{Domain: "accounts", Expected: *meta.ExpectedGeneration, Current: prevGen}
	}
	entries, normalizeErrors, fireflyCookieOnly, normalizeErr := buildCreatePayloads(input.Tokens, input.Accounts)
	if normalizeErr != nil {
		return AccountResult{}, normalizeErr
	}
	if len(entries) == 0 {
		if fireflyCookieOnly {
			return AccountResult{}, &ValidationError{Message: "network_refresh_required"}
		}
		return AccountResult{}, &ValidationError{Message: "tokens is required"}
	}
	if err := r.validateCreateEntries(entries); err != nil {
		return AccountResult{}, err
	}
	next := cloneAccountItems(items)
	added := 0
	skipped := 0
	addedEntries := make([]createPayloadEntry, 0, len(entries))
	for _, entry := range entries {
		if indexAccountByToken(items, entry.token) >= 0 {
			skipped++
			continue
		}
		if stableID := fireflyStableIdentity(entry.payload); stableID != "" {
			if existingToken := findFireflyCredentialByIdentity(next, stableID); existingToken != "" && existingToken != entry.token {
				return AccountResult{}, &ValidationError{Message: "credential_rotation_required"}
			}
		}
		next = append(next, cloneAccountItem(entry.payload))
		addedEntries = append(addedEntries, entry)
		added++
	}
	// 真正 no-op 不触碰磁盘、不 reconcile Pool、不推进 generation，也不占用
	// idempotency key。这样客户端可在补充新账号后复用同一个 key 完成真实提交。
	if added == 0 {
		result := AccountResult{
			Added:     0,
			Skipped:   skipped,
			Refreshed: 0,
			Errors:    normalizeErrors,
		}
		if input.ReturnItems {
			result.Items = storage.AdminProjectAccounts(items)
		} else {
			result.Items = []map[string]any{}
		}
		result.Generation = prevGen
		result.CurrentGeneration = prevGen
		result.PreviousGeneration = prevGen
		return result, nil
	}
	readback, degraded, err := r.commitAccountsLocked(ctx, next, prevItems, prevExists)
	if err != nil {
		return AccountResult{}, err
	}
	result := AccountResult{
		Added:     added,
		Skipped:   skipped,
		Refreshed: 0,
		Errors:    normalizeErrors,
		CommitMeta: CommitMeta{
			Degraded: degraded,
		},
	}
	if input.Refresh && hasNonBypassToken(addedEntries) {
		result.RefreshDeferred = true
	}
	if input.ReturnItems {
		result.Items = storage.AdminProjectAccounts(readback)
	} else {
		result.Items = []map[string]any{}
	}
	rec := accountIdemRecord{
		Actor:           actor.ID,
		Fingerprint:     fp,
		Op:              "create_accounts",
		ReturnItems:     input.ReturnItems,
		Added:           added,
		Skipped:         skipped,
		Refreshed:       0,
		RefreshDeferred: result.RefreshDeferred,
		Errors:          normalizeErrors,
		Degraded:        degraded,
	}
	return r.finishLocked(ctx, prevGen, "create_accounts", fp, key, actor.ID, result, rec, true, readback)
}

// Update 按 access_token 定位并覆盖显式字段，保留未触及 credential/unknown/运行
// 统计字段。masked cookie/proxy 只有与当前 raw 投影精确相等时按未传处理；任何其它
// masked 输入返回 400 masked_value_requires_full_replacement。未提供 patch 字段返回 400；
// 显式字段与当前值相同是成功 no-op，不写盘、不推进 generation。不执行限流自动删除。
func (r *AccountsRepository) Update(ctx context.Context, input AccountUpdateInput, meta WriteMeta, actor Actor) (AccountResult, error) {
	if r == nil || r.AccountsDomain == nil {
		return AccountResult{}, errors.New("accounts: nil AccountsRepository")
	}
	token := strings.TrimSpace(input.AccessToken)
	if token == "" {
		return AccountResult{}, &ValidationError{Message: "access_token is required"}
	}
	if !input.hasAnyField() {
		return AccountResult{}, &ValidationError{Message: "还没有检测到改动，请修改后再保存"}
	}
	if err := ctx.Err(); err != nil {
		return AccountResult{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return AccountResult{}, err
	}
	items, prevExists, err := r.reloadAccountsLocked()
	if err != nil {
		return AccountResult{}, err
	}
	prevGen := r.gen
	key := strings.TrimSpace(meta.IdempotencyKey)
	fp := domainFingerprint(actor.ID, "update_account", updateFingerprintPayload(input))
	if rec, err := r.checkIdemLocked(key, actor.ID, fp); err != nil {
		return AccountResult{}, err
	} else if rec != nil {
		return r.replayIdemLocked(rec)
	}
	prevItems := cloneAccountItems(items)
	idx := indexAccountByToken(items, token)
	if idx < 0 {
		return AccountResult{}, &NotFoundError{Message: "account not found"}
	}
	current := items[idx]
	if NormalizeSourceType(cleanAccountString(current["source_type"])) == "firefly" &&
		cleanAccountString(current["access_token"]) == "" && cleanAccountString(current["cookie"]) != "" {
		return AccountResult{}, &ValidationError{Message: "network_refresh_required"}
	}
	if meta.ExpectedGeneration != nil && *meta.ExpectedGeneration != prevGen {
		return AccountResult{}, &GenerationConflictError{Domain: "accounts", Expected: *meta.ExpectedGeneration, Current: prevGen}
	}
	nextItem := cloneAccountItem(current)
	projected := storage.ProjectRecord(current)
	changed, err := r.applyAccountUpdate(nextItem, projected, input)
	if err != nil {
		return AccountResult{}, err
	}
	if !changed {
		projectedCurrent := storage.AdminProjectAccounts([]map[string]any{current})
		result := AccountResult{
			Updated: 0,
			Item:    projectedCurrent[0],
			Items:   storage.AdminProjectAccounts(items),
		}
		result.Generation = prevGen
		result.CurrentGeneration = prevGen
		result.PreviousGeneration = prevGen
		return result, nil
	}
	next := cloneAccountItems(items)
	next[idx] = nextItem
	readback, degraded, err := r.commitAccountsLocked(ctx, next, prevItems, prevExists)
	if err != nil {
		return AccountResult{}, err
	}
	result := AccountResult{
		Updated: 1,
		Item:    storage.AdminProjectAccounts([]map[string]any{nextItem})[0],
		Items:   storage.AdminProjectAccounts(readback),
		CommitMeta: CommitMeta{
			Degraded: degraded,
		},
	}
	rec := accountIdemRecord{
		Actor:       actor.ID,
		Fingerprint: fp,
		Op:          "update_account",
		AccountID:   opaqueAccountID(cleanAccountString(current["access_token"])),
		Updated:     1,
		Degraded:    degraded,
	}
	return r.finishLocked(ctx, prevGen, "update_account", fp, key, actor.ID, result, rec, true, readback)
}

// Delete 按 access_token/id/user_id 批量删除账号。无匹配时返回当前 items 且不推进
// generation（不写盘）；有删除时写 accounts.json 并推进 generation、reconcile pool。
func (r *AccountsRepository) Delete(ctx context.Context, input AccountDeleteInput, meta WriteMeta, actor Actor) (AccountResult, error) {
	if r == nil || r.AccountsDomain == nil {
		return AccountResult{}, errors.New("accounts: nil AccountsRepository")
	}
	tokens := uniqueTokens(input.Tokens)
	if len(tokens) == 0 {
		return AccountResult{}, &ValidationError{Message: "tokens is required"}
	}
	if err := ctx.Err(); err != nil {
		return AccountResult{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return AccountResult{}, err
	}
	items, prevExists, err := r.reloadAccountsLocked()
	if err != nil {
		return AccountResult{}, err
	}
	prevItems := cloneAccountItems(items)
	prevGen := r.gen
	key := strings.TrimSpace(meta.IdempotencyKey)
	fp := domainFingerprint(actor.ID, "delete_accounts", map[string]any{"tokens": tokens})
	if rec, err := r.checkIdemLocked(key, actor.ID, fp); err != nil {
		return AccountResult{}, err
	} else if rec != nil {
		return r.replayIdemLocked(rec)
	}
	if meta.ExpectedGeneration != nil && *meta.ExpectedGeneration != prevGen {
		return AccountResult{}, &GenerationConflictError{Domain: "accounts", Expected: *meta.ExpectedGeneration, Current: prevGen}
	}
	removeSet := make(map[string]bool, len(tokens))
	for _, token := range tokens {
		removeSet[token] = true
	}
	next := make([]map[string]any, 0, len(items))
	removed := 0
	for _, item := range items {
		if item == nil {
			continue
		}
		if removeSet[cleanAccountString(item["access_token"])] ||
			removeSet[cleanAccountString(item["id"])] ||
			removeSet[cleanAccountString(item["user_id"])] {
			removed++
			continue
		}
		next = append(next, item)
	}
	if removed == 0 {
		result := AccountResult{
			Removed: 0,
			Items:   []map[string]any{},
		}
		result.Generation = r.gen
		result.CurrentGeneration = r.gen
		result.PreviousGeneration = r.gen
		return result, nil
	}
	readback, degraded, err := r.commitAccountsLocked(ctx, next, prevItems, prevExists)
	if err != nil {
		return AccountResult{}, err
	}
	result := AccountResult{
		Removed: removed,
		Items:   []map[string]any{},
		CommitMeta: CommitMeta{
			Degraded: degraded,
		},
	}
	rec := accountIdemRecord{
		Actor:       actor.ID,
		Fingerprint: fp,
		Op:          "delete_accounts",
		Removed:     removed,
		Degraded:    degraded,
	}
	return r.finishLocked(ctx, prevGen, "delete_accounts", fp, key, actor.ID, result, rec, true, readback)
}

// BatchUpdate 批量写 status：action 优先（enable/disable/reset），否则使用已知 status。
// 缺失 token 只以 opaque identity 记入 errors（最多 50 条）；只统计实际变更，全部
// matched account 已是目标 status 时不写盘、不推进 generation。
func (r *AccountsRepository) BatchUpdate(ctx context.Context, input AccountBatchUpdateInput, meta WriteMeta, actor Actor) (AccountResult, error) {
	if r == nil || r.AccountsDomain == nil {
		return AccountResult{}, errors.New("accounts: nil AccountsRepository")
	}
	tokens := uniqueTokens(input.AccessTokens)
	if len(tokens) == 0 {
		return AccountResult{}, &ValidationError{Message: "access_tokens is required"}
	}
	status, err := resolveBatchStatus(input.Action, input.Status)
	if err != nil {
		return AccountResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return AccountResult{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return AccountResult{}, err
	}
	items, prevExists, err := r.reloadAccountsLocked()
	if err != nil {
		return AccountResult{}, err
	}
	prevItems := cloneAccountItems(items)
	prevGen := r.gen
	key := strings.TrimSpace(meta.IdempotencyKey)
	fp := domainFingerprint(actor.ID, "batch_update_accounts", map[string]any{
		"access_tokens": tokens, "status": status,
	})
	if rec, err := r.checkIdemLocked(key, actor.ID, fp); err != nil {
		return AccountResult{}, err
	} else if rec != nil {
		return r.replayIdemLocked(rec)
	}
	if meta.ExpectedGeneration != nil && *meta.ExpectedGeneration != prevGen {
		return AccountResult{}, &GenerationConflictError{Domain: "accounts", Expected: *meta.ExpectedGeneration, Current: prevGen}
	}
	next := cloneAccountItems(items)
	updated := 0
	errs := make([]string, 0, min(len(tokens), 50))
	for _, token := range tokens {
		idx := indexAccountByToken(items, token)
		if idx < 0 {
			if len(errs) < 50 {
				errs = append(errs, opaqueAccountID(token)+" not found")
			}
			continue
		}
		if cleanAccountString(items[idx]["status"]) == status {
			continue
		}
		next[idx]["status"] = status
		updated++
	}
	if updated == 0 {
		result := AccountResult{
			Updated: 0,
			Errors:  errs,
			Items:   storage.AdminProjectAccounts(items),
		}
		result.Generation = r.gen
		result.CurrentGeneration = r.gen
		result.PreviousGeneration = r.gen
		return result, nil
	}
	readback, degraded, err := r.commitAccountsLocked(ctx, next, prevItems, prevExists)
	if err != nil {
		return AccountResult{}, err
	}
	result := AccountResult{
		Updated: updated,
		Errors:  errs,
		Items:   storage.AdminProjectAccounts(readback),
		CommitMeta: CommitMeta{
			Degraded: degraded,
		},
	}
	rec := accountIdemRecord{
		Actor:       actor.ID,
		Fingerprint: fp,
		Op:          "batch_update_accounts",
		Updated:     updated,
		Errors:      errs,
		Degraded:    degraded,
	}
	return r.finishLocked(ctx, prevGen, "batch_update_accounts", fp, key, actor.ID, result, rec, true, readback)
}

// ProbeCommitResult 是一次探活批量落盘的结果投影。CommitMeta 被平铺为
// generation / current_generation / previous_generation / degraded。
type ProbeCommitResult struct {
	CommitMeta
	Updated  int
	NotFound []string
	Errors   []string
}

// ApplyProbeResults 批量把探活结果落盘到 accounts.json（仅 credential-free 标量字段：
// status / quota / image_quota_unknown / restore_at 与 last_remote_check_* 痕迹），
// 一次推进 accounts generation 并原地 reconcile 号池。
//
//   - 按 opaque identity（token:/cookie: SHA-256 前缀）匹配账号；未命中的 identity
//     记入 NotFound/Errors（最多 50 条），不阻断其余账号提交。
//   - 不写 idempotency 记录：每次都是新的远端观察，但同 generation 冲突仍拒绝。
//   - owner gate（active+go 且 flag 开启）由 HTTP 层 control.Manager.WithWrite 施加。
func (r *AccountsRepository) ApplyProbeResults(ctx context.Context, updates []ProbeApply, meta WriteMeta, actor Actor, now time.Time) (ProbeCommitResult, error) {
	var zero ProbeCommitResult
	if r == nil || r.AccountsDomain == nil {
		return zero, errors.New("accounts: nil AccountsRepository")
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	if len(updates) == 0 {
		result := ProbeCommitResult{}
		result.Generation = r.Generation()
		result.CurrentGeneration = result.Generation
		result.PreviousGeneration = result.Generation
		return result, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	items, prevExists, err := r.reloadAccountsLocked()
	if err != nil {
		return zero, err
	}
	prevItems := cloneAccountItems(items)
	prevGen := r.gen
	if meta.ExpectedGeneration != nil && *meta.ExpectedGeneration != prevGen {
		return zero, &GenerationConflictError{Domain: "accounts", Expected: *meta.ExpectedGeneration, Current: prevGen}
	}
	next := cloneAccountItems(items)
	updated := 0
	notFound := make([]string, 0, min(len(updates), 50))
	errs := make([]string, 0, min(len(updates), 50))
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
		nextItem := snapshotToRaw(ApplyTransition(current, update.Transition, now))
		if update.RestoreAt != "" {
			nextItem["restore_at"] = update.RestoreAt
		}
		next[idx] = nextItem
		updated++
	}
	if updated == 0 {
		result := ProbeCommitResult{Updated: 0, NotFound: notFound, Errors: errs}
		result.Generation = prevGen
		result.CurrentGeneration = prevGen
		result.PreviousGeneration = prevGen
		return result, nil
	}
	readback, degraded, err := r.commitAccountsLocked(ctx, next, prevItems, prevExists)
	if err != nil {
		return zero, err
	}
	fp := domainFingerprint(actor.ID, "apply_probe_results", map[string]any{"updates": probeFingerprint(updates)})
	rec := accountIdemRecord{
		Actor:       actor.ID,
		Fingerprint: fp,
		Op:          "apply_probe_results",
		Updated:     updated,
		Errors:      errs,
		Degraded:    degraded,
	}
	metaOut, err := r.AccountsDomain.commitSideEffectsLocked(ctx, prevGen, "apply_probe_results", fp, "", actor.ID, rec, true, readback)
	if err != nil {
		return zero, err
	}
	return ProbeCommitResult{
		CommitMeta: metaOut,
		Updated:    updated,
		NotFound:   notFound,
		Errors:     errs,
	}, nil
}

// snapshotToRaw 把 AccountSnapshot 转回 raw map，用于把 ApplyTransition 的结果写回
// accounts.json item。保留原始 Fields（unknown 字段），并显式回写已知标量
// （status/quota/image_quota_unknown/last_remote_checked_at）。不新增 channel_id。
func snapshotToRaw(snapshot AccountSnapshot) map[string]any {
	raw := cloneMap(snapshot.Fields)
	if raw == nil {
		raw = map[string]any{}
	}
	if snapshot.AccessToken != "" {
		raw["access_token"] = snapshot.AccessToken
	}
	if snapshot.SourceType != "" {
		raw["source_type"] = snapshot.SourceType
	}
	raw["status"] = snapshot.Status
	if snapshot.PlanType != "" {
		raw["type"] = snapshot.PlanType
	}
	raw["quota"] = snapshot.Quota
	raw["image_quota_unknown"] = snapshot.ImageQuotaUnknown
	if !snapshot.LastRemoteChecked.IsZero() {
		raw["last_remote_checked_at"] = snapshot.LastRemoteChecked.UTC().Format(time.RFC3339Nano)
	}
	return raw
}

// indexAccountByProbeIdentity 返回 items 中 opaque identity 匹配的索引；不存在返回 -1。
func indexAccountByProbeIdentity(items []map[string]any, identity string) int {
	for i, item := range items {
		if item == nil {
			continue
		}
		snap, ok := SnapshotFromRaw(item)
		if ok && snap.Identity() == identity {
			return i
		}
	}
	return -1
}

// probeFingerprint 构造 ApplyProbeResults 的 canonical fingerprint 载荷（只含
// opaque identity 与脱敏标量，不落盘明文凭据）。
func probeFingerprint(updates []ProbeApply) []map[string]any {
	out := make([]map[string]any, 0, len(updates))
	for _, update := range updates {
		item := map[string]any{"identity": update.Identity, "result": update.LastResult}
		if update.Quota != nil {
			item["quota"] = *update.Quota
		}
		if update.ImageQuotaUnknown != nil {
			item["image_quota_unknown"] = *update.ImageQuotaUnknown
		}
		if update.RestoreAt != "" {
			item["restore_at"] = update.RestoreAt
		}
		out = append(out, item)
	}
	return out
}

// finishLocked 在 C3c 成功提交后推进共享 generation、写 idempotency 记录、原地刷新
// Proxy registry、按需 reconcile AccountPool。结果投影使用 C3c 的 AccountResult。
func (r *AccountsRepository) finishLocked(ctx context.Context, prevGen uint64, op, fp, idemKey, actorID string, result AccountResult, rec accountIdemRecord, reconcile bool, readback []map[string]any) (AccountResult, error) {
	meta, err := r.AccountsDomain.commitSideEffectsLocked(ctx, prevGen, op, fp, idemKey, actorID, rec, reconcile, readback)
	if err != nil {
		return result, err
	}
	result.CommitMeta = meta
	return result, nil
}

// replayIdemLocked 重建一次 C3c 幂等重放的完整 public result，保留原 commit
// generation 并附加 current generation 与 idempotent 标记。调用方必须已持有 d.mu。
func (r *AccountsRepository) replayIdemLocked(rec *accountIdemRecord) (AccountResult, error) {
	if rec == nil {
		return AccountResult{}, errors.New("accounts: nil idempotency record")
	}
	result, err := r.replayResultLocked(*rec)
	if err != nil {
		return AccountResult{}, err
	}
	result.Idempotent = true
	result.CurrentGeneration = r.gen
	return result, nil
}

// replayResultLocked 从当前严格 accounts.json 重建 admin items，并恢复记录中的
// 标量 counts/errors 与原 commit generation。绝不使用缓存的历史 Items。
func (r *AccountsRepository) replayResultLocked(rec accountIdemRecord) (AccountResult, error) {
	items, _, err := r.reloadAccountsLocked()
	if err != nil {
		return AccountResult{}, err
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
			PreviousGeneration: rec.PreviousGeneration,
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
		for index, item := range items {
			if accountReplayID(item) == rec.AccountID && index < len(projected) {
				result.Item = projected[index]
				break
			}
		}
	case "batch_update_accounts":
		result.Items = projected
	case "delete_accounts":
		// 对齐 Python delete 同步路径：return_items=False，items 始终为空列表。
		result.Items = []map[string]any{}
	default:
		return AccountResult{}, fmt.Errorf("accounts: unknown idempotency op %q", rec.Op)
	}
	return result, nil
}

func accountReplayID(item map[string]any) string {
	if item == nil {
		return ""
	}
	if token := cleanAccountString(item["access_token"]); token != "" {
		return opaqueAccountID(token)
	}
	if snapshot, ok := SnapshotFromRaw(item); ok {
		return snapshot.Identity()
	}
	return ""
}

// createPayloadEntry 是去重后的 create 载荷（token + 规范化 payload）。
type createPayloadEntry struct {
	token   string
	payload map[string]any
}

// buildCreatePayloads 合并 tokens 与 accounts，按 access_token 去重并规范化。
// 返回保序条目、normalize 错误（如 cookie-only Firefly）以及是否有 cookie-only
// Firefly（用于整体 400 network_refresh_required 判定）。
func buildCreatePayloads(tokens []string, accounts []map[string]any) ([]createPayloadEntry, []string, bool, error) {
	deduped := map[string]map[string]any{}
	order := make([]string, 0)
	var normalizeErrors []string
	fireflyCookieOnly := false
	add := func(token string, payload map[string]any) {
		token = strings.TrimSpace(token)
		if token == "" {
			return
		}
		if existing, ok := deduped[token]; ok {
			merged := cloneAccountItem(existing)
			for key, value := range payload {
				merged[key] = value
			}
			merged["access_token"] = token
			deduped[token] = merged
			return
		}
		payload["access_token"] = token
		deduped[token] = payload
		order = append(order, token)
	}
	for _, rawToken := range tokens {
		text := strings.TrimSpace(rawToken)
		if text == "" {
			continue
		}
		add(text, map[string]any{"source_type": "web"})
	}
	for _, item := range accounts {
		if item == nil {
			continue
		}
		payload := cloneAccountItem(item)
		if err := validateCreatePayloadTypes(payload); err != nil {
			return nil, nil, false, err
		}
		if looksMaskedCredential(cleanAccountString(payload["cookie"])) || looksMaskedCredential(cleanAccountString(payload["proxy"])) {
			return nil, nil, false, &ValidationError{Message: "masked_value_requires_full_replacement"}
		}
		if rawProxy := cleanAccountString(payload["proxy"]); rawProxy != "" {
			normalized, err := normalizeAccountProxyValue(rawProxy)
			if err != nil {
				return nil, nil, false, err
			}
			payload["proxy"] = normalized
		}
		token := cleanAccountString(payload["access_token"])
		if token == "" {
			token = cleanAccountString(payload["accessToken"])
			delete(payload, "accessToken")
		}
		sourceType := NormalizeSourceType(cleanAccountString(payload["source_type"]))
		if sourceType == "firefly" && token == "" {
			// cookie-only Firefly：Go 不访问 Adobe，记入错误。
			if cleanAccountString(payload["cookie"]) != "" {
				fireflyCookieOnly = true
				if len(normalizeErrors) < 50 {
					normalizeErrors = append(normalizeErrors, "network_refresh_required")
				}
			}
			continue
		}
		if token == "" {
			return nil, nil, false, &ValidationError{Message: "access_token is required"}
		}
		payload["access_token"] = token
		if sourceType == "firefly" {
			payload["source_type"] = "firefly"
			if cleanAccountString(payload["type"]) == "" {
				payload["type"] = "firefly"
			}
		} else {
			payload["source_type"] = sourceType
		}
		add(token, payload)
	}
	out := make([]createPayloadEntry, 0, len(order))
	for _, token := range order {
		normalized := normalizeAccountForCreate(deduped[token])
		if normalized == nil {
			continue
		}
		out = append(out, createPayloadEntry{token: token, payload: normalized})
	}
	return out, normalizeErrors, fireflyCookieOnly, nil
}

// validateCreatePayloadTypes 在规范化前严格校验 C3c 可写字段，防止 asString/asInt 将
// 错误类型、负数或小数静默归零/吞掉。unknown 字段仍原样保留。
func validateCreatePayloadTypes(payload map[string]any) error {
	for _, field := range []string{"access_token", "accessToken", "type", "source_type", "status", "proxy", "group_id"} {
		value, ok := payload[field]
		if !ok || value == nil {
			continue
		}
		if _, ok := value.(string); !ok {
			return &ValidationError{Message: field + " must be a string"}
		}
	}
	if value, ok := payload["quota"]; ok && value != nil {
		quota, valid := strictNonNegativeInt(value)
		if !valid {
			return &ValidationError{Message: "quota must be a non-negative integer"}
		}
		payload["quota"] = quota
	}
	return nil
}

func strictNonNegativeInt(value any) (int, bool) {
	var parsed int64
	switch typed := value.(type) {
	case int:
		if typed < 0 {
			return 0, false
		}
		return typed, true
	case int64:
		parsed = typed
	case json.Number:
		var err error
		parsed, err = typed.Int64()
		if err != nil {
			return 0, false
		}
	case float64:
		if typed < 0 || math.Trunc(typed) != typed || typed > float64(math.MaxInt) {
			return 0, false
		}
		return int(typed), true
	default:
		return 0, false
	}
	if parsed < 0 || uint64(parsed) > uint64(math.MaxInt) {
		return 0, false
	}
	return int(parsed), true
}

// normalizeAccountForCreate 对齐 Python _normalize_account：默认 type=free、
// status=正常、source_type=web、quota 非负 int、image_quota_unknown bool、保留
// unknown 字段、created_at 缺失时填充。token 缺失返回 nil。
func normalizeAccountForCreate(payload map[string]any) map[string]any {
	if payload == nil {
		return nil
	}
	token := cleanAccountString(payload["access_token"])
	if token == "" {
		return nil
	}
	item := cloneAccountItem(payload)
	delete(item, "accessToken")
	item["access_token"] = token
	sourceType := NormalizeSourceType(cleanAccountString(item["source_type"]))
	item["source_type"] = sourceType
	if cleanAccountString(item["type"]) == "" {
		if sourceType == "firefly" {
			item["type"] = "firefly"
		} else {
			item["type"] = "free"
		}
	}
	if cleanAccountString(item["status"]) == "" {
		item["status"] = StatusNormal
	}
	quota := asInt(item["quota"])
	if quota < 0 {
		quota = 0
	}
	item["quota"] = quota
	if _, ok := item["image_quota_unknown"]; ok {
		item["image_quota_unknown"] = asBool(item["image_quota_unknown"])
	}
	if cleanAccountString(item["created_at"]) == "" {
		item["created_at"] = time.Now().UTC().Format("2006-01-02 15:04:05")
	}
	if value, ok := item["proxy"]; ok {
		item["proxy"] = normalizeStoredProxy(cleanAccountString(value))
	}
	if value, ok := item["group_id"]; ok {
		item["group_id"] = strings.TrimSpace(cleanAccountString(value))
	}
	// 创建路径没有「当前 raw」可供逐账号精确比较，任何 masked credential 都必须
	// 显式拒绝，不能丢弃后继续提交（会让客户端误以为 credential 已保存）。
	if looksMaskedCredential(cleanAccountString(item["cookie"])) || looksMaskedCredential(cleanAccountString(item["proxy"])) {
		return nil
	}
	return item
}

func (r *AccountsRepository) validateCreateEntries(entries []createPayloadEntry) error {
	for _, entry := range entries {
		item := entry.payload
		if err := r.validateSourceType(cleanAccountString(item["source_type"])); err != nil {
			return err
		}
		if status := cleanAccountString(item["status"]); status != "" && !IsKnownStatus(status) {
			return &ValidationError{Message: "unknown status"}
		}
		if err := r.validateGroupID(cleanAccountString(item["group_id"])); err != nil {
			return err
		}
		if err := r.validateProxyReference(cleanAccountString(item["proxy"])); err != nil {
			return err
		}
	}
	return nil
}

func (r *AccountsRepository) validateSourceType(source string) error {
	channelID := ChannelIDOf(NormalizeSourceType(source), "")
	if r.channels == nil {
		return &ValidationError{Message: "unknown source_type"}
	}
	if _, ok := r.channels.Get(channelID); !ok {
		return &ValidationError{Message: "unknown source_type"}
	}
	return nil
}

func (r *AccountsRepository) validateGroupID(groupID string) error {
	groupID = strings.TrimSpace(groupID)
	if groupID == "" {
		return nil
	}
	if r.registry != nil {
		if _, ok := r.registry.AccountGroup(groupID); ok {
			return nil
		}
		return &ValidationError{Message: "account group not found"}
	}
	if r.configStore == nil {
		return &ValidationError{Message: "account group not found"}
	}
	want := proxy.SlugID(groupID)
	for _, group := range r.configStore.AccountGroups() {
		if proxy.SlugID(cleanAccountString(group["id"])) == want {
			return nil
		}
	}
	return &ValidationError{Message: "account group not found"}
}

func (r *AccountsRepository) validateProxyReference(value string) error {
	value = strings.TrimSpace(value)
	if value == "" || strings.EqualFold(value, "global") {
		return nil
	}
	lower := strings.ToLower(value)
	if strings.HasPrefix(lower, "profile:") {
		if r.registry == nil {
			return &ValidationError{Message: "proxy profile not found"}
		}
		if _, ok := r.registry.NamedProfile(value); !ok {
			return &ValidationError{Message: "proxy profile not found"}
		}
		return nil
	}
	if strings.HasPrefix(lower, "group:") {
		if r.registry == nil {
			return &ValidationError{Message: "proxy group not found"}
		}
		if _, ok := r.registry.Group(value); !ok {
			return &ValidationError{Message: "proxy group not found"}
		}
	}
	return nil
}

// applyAccountUpdate 把显式字段应用到 next 的克隆；projected 是 current 的 admin
// 投影（用于 masked round-trip 比较）。返回是否有实际改动；masked proxy 部分编辑
// 返回 ValidationError。
func (r *AccountsRepository) applyAccountUpdate(next, projected map[string]any, input AccountUpdateInput) (bool, error) {
	changed := false
	if input.Type != nil {
		value := strings.TrimSpace(*input.Type)
		if cleanAccountString(next["type"]) != value {
			next["type"] = value
			changed = true
		}
	}
	if input.SourceType != nil {
		value := NormalizeSourceType(*input.SourceType)
		if err := r.validateSourceType(value); err != nil {
			return false, err
		}
		if cleanAccountString(next["source_type"]) != value {
			next["source_type"] = value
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
		if asInt(next["quota"]) != quota {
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
			if err := r.validateProxyReference(normalized); err != nil {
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
		if err := r.validateGroupID(value); err != nil {
			return false, err
		}
		if cleanAccountString(next["group_id"]) != value {
			next["group_id"] = value
			changed = true
		}
	}
	if input.Cookie != nil {
		req := strings.TrimSpace(*input.Cookie)
		projectedCookie := strings.TrimSpace(cleanAccountString(projected["cookie"]))
		if req != "" && req == projectedCookie {
			// masked round-trip：只有与当前 raw 投影精确相等才保留 raw 值。
		} else if looksMaskedCredential(req) {
			return false, &ValidationError{Message: "masked_value_requires_full_replacement"}
		} else if cleanAccountString(next["cookie"]) != req {
			next["cookie"] = req
			changed = true
		}
	}
	return changed, nil
}

func looksMaskedCredential(value string) bool {
	text := strings.TrimSpace(value)
	if text == "" {
		return false
	}
	lower := strings.ToLower(text)
	return strings.Contains(lower, "[redacted]") || strings.Contains(text, "***") ||
		strings.Contains(text, "…") || strings.HasSuffix(text, "...")
}

// fireflyStableIdentity 返回 Firefly token 轮换时仍稳定的身份。不同 credential 命中
// 同一 account_id/user_id 时 C3 必须拒绝，交回具备网络校验与 alias 能力的 Python owner。
func fireflyStableIdentity(item map[string]any) string {
	if NormalizeSourceType(cleanAccountString(item["source_type"])) != "firefly" {
		return ""
	}
	if id := cleanAccountString(item["account_id"]); id != "" {
		return id
	}
	return cleanAccountString(item["user_id"])
}

func findFireflyCredentialByIdentity(items []map[string]any, identity string) string {
	identity = strings.TrimSpace(identity)
	if identity == "" {
		return ""
	}
	for _, item := range items {
		if fireflyStableIdentity(item) == identity {
			return cleanAccountString(item["access_token"])
		}
	}
	return ""
}

func normalizeAccountProxyValue(value string) (string, error) {
	text := strings.TrimSpace(value)
	if text == "" || strings.EqualFold(text, "global") {
		return text, nil
	}
	lower := strings.ToLower(text)
	if strings.HasPrefix(lower, "profile:") || strings.HasPrefix(lower, "group:") {
		return text, nil
	}
	normalized := proxy.NormalizeProxyURL(text)
	parsed, err := url.Parse(normalized)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "", &ValidationError{Message: "invalid proxy address"}
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https", "socks5h":
		return normalized, nil
	default:
		return "", &ValidationError{Message: "invalid proxy address"}
	}
}

func normalizeStoredProxy(value string) string {
	normalized, err := normalizeAccountProxyValue(value)
	if err != nil {
		return strings.TrimSpace(value)
	}
	return normalized
}

// updateFingerprintPayload 构造 update 的 canonical fingerprint 载荷（只参与
// 校验和计算，不落盘明文）。
func updateFingerprintPayload(input AccountUpdateInput) map[string]any {
	payload := map[string]any{"access_token": input.AccessToken}
	if input.Type != nil {
		payload["type"] = *input.Type
	}
	if input.SourceType != nil {
		payload["source_type"] = *input.SourceType
	}
	if input.Status != nil {
		payload["status"] = *input.Status
	}
	if input.Quota != nil {
		payload["quota"] = *input.Quota
	}
	if input.Proxy != nil {
		payload["proxy"] = *input.Proxy
	}
	if input.GroupID != nil {
		payload["group_id"] = *input.GroupID
	}
	if input.Cookie != nil {
		payload["cookie"] = *input.Cookie
	}
	return payload
}

// resolveBatchStatus 对齐 Python _resolve_status_action：action 优先，否则由
// status 反推。两者都空返回 400。
func resolveBatchStatus(action, status string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "enable":
		return StatusNormal, nil
	case "disable":
		return StatusDisabled, nil
	case "reset":
		return StatusNormal, nil
	}
	target := strings.TrimSpace(status)
	if target == "" {
		return "", &ValidationError{Message: "action or status is required"}
	}
	if !IsKnownStatus(target) {
		return "", &ValidationError{Message: "unknown status"}
	}
	return target, nil
}

// hasNonBypassToken 报告去重后的 create 载荷里是否有非旁路（可 ChatGPT 刷新）token。
func hasNonBypassToken(entries []createPayloadEntry) bool {
	for _, entry := range entries {
		source := NormalizeSourceType(cleanAccountString(entry.payload["source_type"]))
		if source != "firefly" && source != "vivify" {
			return true
		}
	}
	return false
}

// uniqueTokens 保序去空白去重字符串切片（对齐 Python _unique_tokens）。
func uniqueTokens(values []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(values))
	for _, text := range values {
		trimmed := strings.TrimSpace(text)
		if trimmed == "" || seen[trimmed] {
			continue
		}
		seen[trimmed] = true
		out = append(out, trimmed)
	}
	return out
}

var _ AccountRepository = (*AccountsRepository)(nil)
var _ AccountProbeRepository = (*AccountsRepository)(nil)
