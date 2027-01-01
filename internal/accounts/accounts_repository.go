package accounts

// 本文件实现 Accounts 域写核心（共享 AccountsDomain 的 accounts transaction mutex +
// DomainAccounts generation/idempotency + 同步本地管理写入 + 乐观版本续期持久化）。
//
// 安全与渠道边界（R1, R11, R13）：
//   - 仅允许保留渠道（chatgpt [web/codex/chatgpt]、vivify、igly）；显式传入已删除旧渠道
//     或未知渠道一律返回 *ValidationError，绝不静默回落。
//   - 支持 vivify 与 igly 的已有账号通过 session_token、cookie 或 access_token 导入与管理，
//     保持原渠道归属不跨渠道误改写；顶层 access_token 为空时派生稳定不透明
//     token:<sha256前10位> 写入 id；已登录单管理员账号投影（AdminProjectAccounts）支持按需
//     查看四类上游凭据原文，通用投影/日志/错误/幂等记录仍严格脱敏。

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
type AccountCreateInput struct {
	Tokens      []string
	Accounts    []map[string]any
	Refresh     bool
	ReturnItems bool
}

// AccountUpdateInput 是 POST /api/accounts/update 的 DTO。指针字段区分「未传」与
// 显式设置；当显式传入 AccountID（或 HasAccountID）时进入严格稳定 ID 定位模式，绝不回落至凭据匹配；
// 否则保持向后兼容，优先使用 ID，其次使用 AccessToken（支持原始 token 或派生的不透明 token:<10hex> ID）。
// 当同时传入 AccountID / ID 与 NewAccessToken 时支持原地替换 access_token。
type AccountUpdateInput struct {
	ID             string
	AccountID      string
	HasAccountID   bool
	AccessToken    string
	NewAccessToken *string
	RefreshToken   *string
	Type           *string
	SourceType     *string
	ChannelID      *string
	Status         *string
	Quota          *int
	Proxy          *string
	GroupID        *string
	Notes          *string
	Cookie         *string
	SessionToken   *string
}

// StrictIDMode 报告本次更新是否采用严格稳定不透明 ID 定位（禁止凭据回落）。
func (u AccountUpdateInput) StrictIDMode() bool {
	return u.HasAccountID || strings.TrimSpace(u.AccountID) != ""
}

func (u AccountUpdateInput) lookupKey() string {
	if u.StrictIDMode() {
		return strings.TrimSpace(u.AccountID)
	}
	if id := strings.TrimSpace(u.ID); id != "" {
		return id
	}
	return strings.TrimSpace(u.AccessToken)
}

func (u AccountUpdateInput) hasAnyField() bool {
	return u.NewAccessToken != nil || u.RefreshToken != nil ||
		u.Type != nil || u.SourceType != nil || u.ChannelID != nil || u.Status != nil ||
		u.Quota != nil || u.Proxy != nil || u.GroupID != nil || u.Notes != nil ||
		u.Cookie != nil || u.SessionToken != nil
}

// AccountDeleteInput 是 DELETE /api/accounts 的 DTO。
// AccountIDs 为 ID 专用严格定位字段，与 Tokens 互斥且禁止空集合。
type AccountDeleteInput struct {
	Tokens        []string
	AccountIDs    []string
	HasAccountIDs bool
}

// ValidateDeleteTargets 校验并归一化删除目标：禁止 account_ids 与 tokens 同时非空或传入空 account_ids。
func (d AccountDeleteInput) ValidateDeleteTargets() (targets []string, strictIDMode bool, err error) {
	tokens := uniqueTokens(d.Tokens)
	accountIDs := uniqueTokens(d.AccountIDs)
	hasStrict := d.HasAccountIDs || d.AccountIDs != nil
	if len(tokens) > 0 && len(accountIDs) > 0 {
		return nil, false, &ValidationError{Message: "account_ids 与 tokens 不能同时传入"}
	}
	if hasStrict {
		if len(accountIDs) == 0 {
			return nil, true, &ValidationError{Message: "account_ids 不能为空"}
		}
		return accountIDs, true, nil
	}
	if len(tokens) == 0 {
		return nil, false, &ValidationError{Message: "tokens is required"}
	}
	return tokens, false, nil
}

// AccountBatchUpdateInput 是 POST /api/accounts/batch-update 的 DTO。
// AccountIDs 为 ID 专用严格定位字段，与 AccessTokens 互斥且禁止空集合。
type AccountBatchUpdateInput struct {
	AccessTokens  []string
	AccountIDs    []string
	HasAccountIDs bool
	Status        string
	Action        string
}

// ValidateBatchUpdateTargets 校验并归一化批改目标：禁止 account_ids 与 access_tokens 同时非空或传入空 account_ids。
func (b AccountBatchUpdateInput) ValidateBatchUpdateTargets() (targets []string, strictIDMode bool, err error) {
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

// AccountResult 是一次 accounts 写的结果投影。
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

// ErrAccountNotFound 表示目标账号不存在（与 *NotFoundError 同源，可直接按 404 映射）。
var ErrAccountNotFound = &NotFoundError{Message: "account not found"}

// AccountClearCooldownResult 是一次原子清除账号冷却、人工验证暂停与限流态的结果投影。
type AccountClearCooldownResult struct {
	CommitMeta
	AccountID   string         `json:"account_id"`
	ChannelID   string         `json:"channel_id"`
	IsCodex     bool           `json:"is_codex"`
	ClearedDisk bool           `json:"cleared_disk"`
	ClearedPool bool           `json:"cleared_pool"`
	Item        map[string]any `json:"item,omitempty"`
}

// AccountRepository 是组合根对 HTTP 暴露的写端口。
type AccountRepository interface {
	Generation() uint64
	Create(context.Context, AccountCreateInput, WriteMeta, Actor) (AccountResult, error)
	Update(context.Context, AccountUpdateInput, WriteMeta, Actor) (AccountResult, error)
	Delete(context.Context, AccountDeleteInput, WriteMeta, Actor) (AccountResult, error)
	BatchUpdate(context.Context, AccountBatchUpdateInput, WriteMeta, Actor) (AccountResult, error)
	ClearCooldown(context.Context, string, Actor) (AccountClearCooldownResult, error)
}

// AccountsRepository 是 accounts.json 的持久化写仓库。
type AccountsRepository struct {
	*AccountsDomain
}

func NewAccountsRepository(domain *AccountsDomain) *AccountsRepository {
	if domain == nil {
		domain = NewAccountsDomain(nil, nil, "", nil, nil)
	}
	return &AccountsRepository{AccountsDomain: domain}
}

// Create 导入/创建已有账号：去重并规范化后原子写入 accounts.json。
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
	entries, normalizeErrors, normalizeErr := buildCreatePayloads(input.Tokens, input.Accounts)
	if normalizeErr != nil {
		return AccountResult{}, normalizeErr
	}
	if len(entries) == 0 {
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
		if accountExistsInItems(next, entry) {
			skipped++
			continue
		}
		next = append(next, cloneAccountItem(entry.payload))
		addedEntries = append(addedEntries, entry)
		added++
	}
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

func accountExistsInItems(items []map[string]any, entry createPayloadEntry) bool {
	if entry.token != "" && indexAccountByToken(items, entry.token) >= 0 {
		return true
	}
	if entry.identity != "" && indexAccountByToken(items, entry.identity) >= 0 {
		return true
	}
	return false
}

// Update 按 account_id（严格稳定 ID）或旧版 id / access_token 定位并覆盖显式字段。
func (r *AccountsRepository) Update(ctx context.Context, input AccountUpdateInput, meta WriteMeta, actor Actor) (AccountResult, error) {
	if r == nil || r.AccountsDomain == nil {
		return AccountResult{}, errors.New("accounts: nil AccountsRepository")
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
	var idx int
	if strictIDMode {
		idx = indexAccountByStrictID(items, token)
	} else {
		idx = indexAccountByToken(items, token)
	}
	if idx < 0 {
		return AccountResult{}, &NotFoundError{Message: "account not found"}
	}
	current := items[idx]
	if err := r.validateAccountItemChannel(cleanAccountString(current["source_type"]), cleanAccountString(current["channel_id"])); err != nil {
		return AccountResult{}, err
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
	nextItem["updated_at"] = time.Now().UTC().Format(time.RFC3339Nano)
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
		AccountID:   accountReplayID(nextItem),
		Updated:     1,
		Degraded:    degraded,
	}
	return r.finishLocked(ctx, prevGen, "update_account", fp, key, actor.ID, result, rec, true, readback)
}

// Delete 按 account_ids（严格稳定 ID）或旧版 tokens（access_token/id/account_id/user_id/派生 Identity）批量删除账号。
func (r *AccountsRepository) Delete(ctx context.Context, input AccountDeleteInput, meta WriteMeta, actor Actor) (AccountResult, error) {
	if r == nil || r.AccountsDomain == nil {
		return AccountResult{}, errors.New("accounts: nil AccountsRepository")
	}
	targets, strictIDMode, valErr := input.ValidateDeleteTargets()
	if valErr != nil {
		return AccountResult{}, valErr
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
	fpPayload := map[string]any{"tokens": targets}
	if strictIDMode {
		fpPayload = map[string]any{"account_ids": targets}
	}
	fp := domainFingerprint(actor.ID, "delete_accounts", fpPayload)
	if rec, err := r.checkIdemLocked(key, actor.ID, fp); err != nil {
		return AccountResult{}, err
	} else if rec != nil {
		return r.replayIdemLocked(rec)
	}
	if meta.ExpectedGeneration != nil && *meta.ExpectedGeneration != prevGen {
		return AccountResult{}, &GenerationConflictError{Domain: "accounts", Expected: *meta.ExpectedGeneration, Current: prevGen}
	}
	removeSet := make(map[string]bool, len(targets))
	for _, token := range targets {
		removeSet[token] = true
	}
	next := make([]map[string]any, 0, len(items))
	removed := 0
	for _, item := range items {
		if item == nil {
			continue
		}
		var matched bool
		if strictIDMode {
			matched = matchesStrictAccountIDSet(item, "", removeSet)
		} else {
			matched = removeSet[cleanAccountString(item["access_token"])] ||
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
// 支持 account_ids 严格稳定 ID 定位与旧版 access_tokens 兼容定位。
func (r *AccountsRepository) BatchUpdate(ctx context.Context, input AccountBatchUpdateInput, meta WriteMeta, actor Actor) (AccountResult, error) {
	if r == nil || r.AccountsDomain == nil {
		return AccountResult{}, errors.New("accounts: nil AccountsRepository")
	}
	targets, strictIDMode, valErr := input.ValidateBatchUpdateTargets()
	if valErr != nil {
		return AccountResult{}, valErr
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
	fpPayload := map[string]any{"access_tokens": targets, "status": status}
	if strictIDMode {
		fpPayload = map[string]any{"account_ids": targets, "status": status}
	}
	fp := domainFingerprint(actor.ID, "batch_update_accounts", fpPayload)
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

// ClearCooldown 在单一 AccountsDomain.mu 事务锁内原子清除指定账号的磁盘持久化限流/验证/冷却字段与号池内存冷却态，
// 严格遵守单向锁序（d.mu -> pool.mu），杜绝并发写 Reconcile 插队导致的 ABA Lost Update，且写盘失败绝不吞错返回伪 200。
func (r *AccountsRepository) ClearCooldown(ctx context.Context, accountID string, actor Actor) (AccountClearCooldownResult, error) {
	var zero AccountClearCooldownResult
	if r == nil || r.AccountsDomain == nil {
		return zero, errors.New("accounts: nil AccountsRepository")
	}
	target := strings.TrimSpace(accountID)
	if target == "" {
		return zero, &ValidationError{Message: "account_id is required"}
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	if r.unavailableErr != nil {
		return zero, &UnavailableError{Err: fmt.Errorf("repository unavailable: %w", r.unavailableErr)}
	}
	items, prevExists, err := r.reloadAccountsLocked()
	if err != nil {
		return zero, err
	}
	prevGen := r.gen

	idx := indexAccountByStrictID(items, target)
	if idx < 0 {
		return zero, ErrAccountNotFound
	}

	current := items[idx]
	snap, snapOK := SnapshotFromRaw(current)
	canonicalID := StableOpaqueAccountID(current, nil)
	if canonicalID == "" && snapOK && snap.Identity() != "" {
		canonicalID = snap.Identity()
	}
	if canonicalID == "" {
		canonicalID = target
	}

	nextItem := cloneAccountItem(current)
	clearedDisk := false
	wasLimited := IsLimitedStatus(cleanAccountString(nextItem["status"]))
	if wasLimited {
		nextItem["status"] = StatusNormal
		clearedDisk = true
	}
	wasKnownZero := !asBool(nextItem["image_quota_unknown"]) && asInt(nextItem["quota"]) <= 0 && cleanAccountString(nextItem["last_remote_checked_at"]) != ""
	if wasLimited || wasKnownZero {
		if _, exists := nextItem["last_remote_checked_at"]; exists {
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
		"last_image_cooldown_reason",
		"last_upload_cooldown_reason",
	} {
		if _, exists := nextItem[field]; exists {
			delete(nextItem, field)
			clearedDisk = true
		}
	}

	metaOut := CommitMeta{
		Generation:         prevGen,
		CurrentGeneration:  prevGen,
		PreviousGeneration: prevGen,
	}
	latestItem := current
	if clearedDisk {
		prevItems := cloneAccountItems(items)
		next := cloneAccountItems(items)
		nextItem["updated_at"] = time.Now().UTC().Format(time.RFC3339Nano)
		next[idx] = nextItem
		readback, degraded, commitErr := r.commitAccountsLocked(ctx, next, prevItems, prevExists)
		if commitErr != nil {
			return zero, commitErr
		}
		fp := domainFingerprint(actor.ID, "clear_cooldown", map[string]any{"account_id": canonicalID})
		rec := accountIdemRecord{
			Actor:       actor.ID,
			Fingerprint: fp,
			Op:          "clear_cooldown",
			AccountID:   canonicalID,
			Updated:     1,
			Degraded:    degraded,
		}
		metaOut, err = r.AccountsDomain.commitSideEffectsLocked(ctx, prevGen, "clear_cooldown", fp, "", actor.ID, rec, true, readback)
		if err != nil {
			return zero, err
		}
		latestItem = nextItem
		if idx < len(readback) && readback[idx] != nil {
			latestItem = readback[idx]
		}
	}

	// 仍在 d.mu 保护下清理号池内存状态（单向锁序 d.mu -> pool.mu），杜绝并发写 Reconcile 插队逆转。
	clearedPool := false
	channelID := ""
	isCodex := false
	if snapOK {
		channelID = snap.ChannelID
		isCodex = snap.IsCodex
	}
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

// ProbeCommitResult 是一次探活批量落盘的结果投影。
type ProbeCommitResult struct {
	CommitMeta
	Updated           int
	AppliedIdentities []string
	SkippedStale      []string
	NotFound          []string
	Errors            []string
}

// ApplyProbeResults 批量把探活结果落盘到 accounts.json，推进 generation 并原地 reconcile 号池。
// 写回前在域写锁内重新比对每条账号的凭据快照指纹：若探活期间凭据已更新/替换，则直接丢弃
// 该陈旧探活结果，绝不覆盖新账号状态与额度。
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
	appliedIdentities := make([]string, 0, len(updates))
	skippedStale := make([]string, 0)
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
		// 写锁内重新核对账号凭据快照指纹：若凭据已变更，丢弃陈旧探活结果，防止覆盖新状态与额度。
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
		next[idx] = nextItem
		appliedIdentities = append(appliedIdentities, update.Identity)
		updated++
	}
	if updated == 0 {
		result := ProbeCommitResult{
			Updated:           0,
			AppliedIdentities: appliedIdentities,
			SkippedStale:      skippedStale,
			NotFound:          notFound,
			Errors:            errs,
		}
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
		CommitMeta:        metaOut,
		Updated:           updated,
		AppliedIdentities: appliedIdentities,
		SkippedStale:      skippedStale,
		NotFound:          notFound,
		Errors:            errs,
	}, nil
}

// ApplyRefreshResult 在持有域写锁下核对起始凭据指纹与当前状态（乐观版本保护），
// 安全写回已有账号的授权续期结果并原地 reconcile 号池。
func (r *AccountsRepository) ApplyRefreshResult(ctx context.Context, apply RefreshApply, now time.Time) (RefreshCommitResult, error) {
	var zero RefreshCommitResult
	if r == nil || r.AccountsDomain == nil {
		return zero, errors.New("accounts: nil AccountsRepository")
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
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	items, prevExists, err := r.reloadAccountsLocked()
	if err != nil {
		return zero, err
	}
	prevGen := r.gen
	idx := indexAccountByProbeIdentity(items, apply.Identity)
	if idx < 0 {
		idx = indexAccountByToken(items, apply.Identity)
	}
	if idx < 0 {
		return RefreshCommitResult{
			CommitMeta: CommitMeta{Generation: prevGen, CurrentGeneration: prevGen, PreviousGeneration: prevGen},
			Conflict:   true,
			Reason:     "account was deleted before refresh write-back",
		}, nil
	}
	current, ok := SnapshotFromRaw(items[idx])
	if !ok {
		return RefreshCommitResult{
			CommitMeta: CommitMeta{Generation: prevGen, CurrentGeneration: prevGen, PreviousGeneration: prevGen},
			Conflict:   true,
			Reason:     "account snapshot is no longer valid",
		}, nil
	}
	if IsDisabledAccount(current) {
		return RefreshCommitResult{
			CommitMeta:      CommitMeta{Generation: prevGen, CurrentGeneration: prevGen, PreviousGeneration: prevGen},
			Conflict:        true,
			SkippedDisabled: true,
			Reason:          "account was disabled during refresh",
		}, nil
	}
	if apply.ExpectedCredDigest != "" && AccountCredentialDigest(current) != apply.ExpectedCredDigest {
		return RefreshCommitResult{
			CommitMeta: CommitMeta{Generation: prevGen, CurrentGeneration: prevGen, PreviousGeneration: prevGen},
			Conflict:   true,
			Reason:     "account credentials changed concurrently",
		}, nil
	}

	// 临时网络故障/超时/5xx：绝不删除健康账号，也不修改其 status 或配额。
	if apply.Kind == RefreshOutcomeTemporaryError {
		return RefreshCommitResult{
			CommitMeta: CommitMeta{Generation: prevGen, CurrentGeneration: prevGen, PreviousGeneration: prevGen},
		}, nil
	}

	prevItems := cloneAccountItems(items)
	next := cloneAccountItems(items)
	nextItem := cloneAccountItem(items[idx])

	switch apply.Kind {
	case RefreshOutcomeUpdated:
		// 在轮换 access_token/session_token 前固化稳定不透明 ID，防止后续查找身份漂移。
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
		// 仅明确不可恢复的凭据失效才标记为「异常」（绝不删除账号，也不永久设为「禁用」）。
		nextItem["status"] = StatusAbnormal
		nextItem["last_refresh_attempt_at"] = now.Format(time.RFC3339Nano)
		nextItem["last_refresh_error"] = SanitizeReason(firstNonEmptyTrim(apply.DiagnosticError, "credential permanently invalidated"))

	default:
		return RefreshCommitResult{
			CommitMeta: CommitMeta{Generation: prevGen, CurrentGeneration: prevGen, PreviousGeneration: prevGen},
		}, nil
	}

	next[idx] = nextItem
	readback, degraded, err := r.commitAccountsLocked(ctx, next, prevItems, prevExists)
	if err != nil {
		return zero, err
	}
	fp := domainFingerprint("system:refresher", "apply_refresh_result", map[string]any{
		"identity": current.Identity(),
		"kind":     string(apply.Kind),
	})
	rec := accountIdemRecord{
		Actor:       "system:refresher",
		Fingerprint: fp,
		Op:          "apply_refresh_result",
		AccountID:   current.Identity(),
		Updated:     1,
		Degraded:    degraded,
	}
	metaOut, err := r.AccountsDomain.commitSideEffectsLocked(ctx, prevGen, "apply_refresh_result", fp, "", "system:refresher", rec, true, readback)
	if err != nil {
		return zero, err
	}
	return RefreshCommitResult{
		CommitMeta: metaOut,
		Updated:    true,
	}, nil
}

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
	if ChannelIDOf(snapshot.SourceType, snapshot.ChannelID) == "chatgpt" {
		raw["is_codex"] = snapshot.IsCodex
	}
	if strings.TrimSpace(snapshot.DailyImageDate) != "" {
		raw["daily_image_date"] = strings.TrimSpace(snapshot.DailyImageDate)
		raw["daily_image_count"] = snapshot.DailyImageCount
	}
	if !snapshot.LastRemoteChecked.IsZero() {
		raw["last_remote_checked_at"] = snapshot.LastRemoteChecked.UTC().Format(time.RFC3339Nano)
	}
	if snapshot.VerificationRequired {
		raw["verification_required"] = true
		if reason := SanitizeReason(snapshot.VerificationReason); reason != "" {
			raw["verification_reason"] = reason
		}
		if !snapshot.VerificationSetAt.IsZero() {
			raw["verification_set_at"] = snapshot.VerificationSetAt.UTC().Format(time.RFC3339Nano)
		}
	} else {
		delete(raw, "verification_required")
		delete(raw, "verification_reason")
		delete(raw, "verification_set_at")
	}
	return raw
}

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

// indexAccountByOpaqueCredentialHash 兜底按凭据派生的不透明 token:<10hex> ID 查找磁盘账号。
func indexAccountByOpaqueCredentialHash(items []map[string]any, key string) int {
	want := strings.TrimSpace(key)
	if !strings.HasPrefix(want, "token:") {
		return -1
	}
	for i, item := range items {
		if item == nil {
			continue
		}
		tok := cleanAccountString(item["access_token"])
		if tok == "" {
			tok = cleanAccountString(item["accessToken"])
		}
		if tok != "" && opaqueAccountID(tok) == want {
			return i
		}
		if sess := rawSessionToken(item); sess != "" && opaqueAccountID(sess) == want {
			return i
		}
		if ck := rawCookie(item); ck != nil && nonEmptyCredentialValue(ck) && opaqueCookieID(ck) == want {
			return i
		}
	}
	return -1
}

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

func (r *AccountsRepository) finishLocked(ctx context.Context, prevGen uint64, op, fp, idemKey, actorID string, result AccountResult, rec accountIdemRecord, reconcile bool, readback []map[string]any) (AccountResult, error) {
	meta, err := r.AccountsDomain.commitSideEffectsLocked(ctx, prevGen, op, fp, idemKey, actorID, rec, reconcile, readback)
	if err != nil {
		return result, err
	}
	result.CommitMeta = meta
	return result, nil
}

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
	if snapshot, ok := SnapshotFromRaw(item); ok {
		return snapshot.Identity()
	}
	if token := cleanAccountString(item["access_token"]); token != "" {
		return opaqueAccountID(token)
	}
	return cleanAccountString(item["id"])
}

type createPayloadEntry struct {
	dedupKey string
	token    string
	identity string
	payload  map[string]any
}

// buildCreatePayloads 合并 tokens 与 accounts，校验渠道合法性，支持 ChatGPT token 以及
// Vivify / igly 的 session_token、cookie 或 access_token 导入，保持原渠道归属。
func buildCreatePayloads(tokens []string, accounts []map[string]any) ([]createPayloadEntry, []string, error) {
	deduped := map[string]map[string]any{}
	order := make([]string, 0)

	addEntry := func(dedupKey string, payload map[string]any) {
		dedupKey = strings.TrimSpace(dedupKey)
		if dedupKey == "" {
			return
		}
		if existing, ok := deduped[dedupKey]; ok {
			merged := cloneAccountItem(existing)
			for key, value := range payload {
				merged[key] = value
			}
			deduped[dedupKey] = merged
			return
		}
		deduped[dedupKey] = payload
		order = append(order, dedupKey)
	}

	for _, rawToken := range tokens {
		text := strings.TrimSpace(rawToken)
		if text == "" {
			continue
		}
		if looksMaskedCredential(text) {
			return nil, nil, &ValidationError{Message: "masked_value_requires_full_replacement"}
		}
		addEntry("tok:"+text, map[string]any{
			"access_token": text,
			"source_type":  "web",
		})
	}

	for _, item := range accounts {
		if item == nil {
			continue
		}
		payload := cloneAccountItem(item)
		if err := validateCreatePayloadTypes(payload); err != nil {
			return nil, nil, err
		}

		rawSource := cleanAccountString(payload["source_type"])
		rawChannel := cleanAccountString(payload["channel_id"])
		sourceType, channelID, validChannel := ResolveAccountSourceAndChannel(rawSource, rawChannel)
		if !validChannel {
			if rawChannel != "" && (!IsRetainedChannelID(rawChannel) || IsDeletedChannelID(rawChannel)) {
				return nil, nil, &ValidationError{Message: fmt.Sprintf("unsupported channel_id: %s", rawChannel)}
			}
			return nil, nil, &ValidationError{Message: fmt.Sprintf("unknown source_type: %s", rawSource)}
		}

		if looksMaskedCredential(cleanAccountString(payload["access_token"])) ||
			looksMaskedCredential(cleanAccountString(payload["accessToken"])) ||
			looksMaskedCredential(cleanAccountString(payload["refresh_token"])) ||
			looksMaskedCredential(cleanAccountString(payload["session_token"])) ||
			looksMaskedCredential(cleanAccountString(payload["sessionToken"])) ||
			looksMaskedCredential(canonicalCookie(rawCookie(payload))) ||
			looksMaskedCredential(cleanAccountString(payload["proxy"])) {
			return nil, nil, &ValidationError{Message: "masked_value_requires_full_replacement"}
		}

		if rawProxy := cleanAccountString(payload["proxy"]); rawProxy != "" {
			normalized, err := normalizeAccountProxyValue(rawProxy)
			if err != nil {
				return nil, nil, err
			}
			payload["proxy"] = normalized
		}

		token := cleanAccountString(payload["access_token"])
		if token == "" {
			token = cleanAccountString(payload["accessToken"])
		}
		delete(payload, "accessToken")

		sessionTok := rawSessionToken(payload)
		delete(payload, "sessionToken")
		if sessionTok != "" {
			payload["session_token"] = sessionTok
		}

		cookie := rawCookie(payload)
		hasCookie := nonEmptyCredentialValue(cookie)

		if channelID == "chatgpt" {
			if token == "" {
				return nil, nil, &ValidationError{Message: "access_token is required"}
			}
		} else {
			// vivify / igly 允许通过 session_token、cookie 或 access_token 导入已有账号。
			if token == "" && sessionTok == "" && !hasCookie {
				return nil, nil, &ValidationError{Message: fmt.Sprintf("%s account requires session_token, cookie, or access_token", channelID)}
			}
		}

		payload["source_type"] = sourceType
		if rawChannel != "" {
			payload["channel_id"] = channelID
		}
		if token != "" {
			payload["access_token"] = token
		} else {
			delete(payload, "access_token")
		}

		snap, ok := SnapshotFromRaw(payload)
		if !ok || snap.Identity() == "" {
			return nil, nil, &ValidationError{Message: "account credential is required"}
		}
		if token == "" {
			// 无顶层 access_token 时写入派生的稳定不透明 token:<sha256前10位> ID，
			// 绝不把 session_token 或 cookie 明文填入 access_token。
			payload["id"] = snap.Identity()
		}

		dedupKey := "id:" + snap.Identity()
		if token != "" {
			dedupKey = "tok:" + token
		}
		addEntry(dedupKey, payload)
	}

	out := make([]createPayloadEntry, 0, len(order))
	for _, key := range order {
		normalized := normalizeAccountForCreate(deduped[key])
		if normalized == nil {
			continue
		}
		snap, ok := SnapshotFromRaw(normalized)
		if !ok {
			continue
		}
		out = append(out, createPayloadEntry{
			dedupKey: key,
			token:    cleanAccountString(normalized["access_token"]),
			identity: snap.Identity(),
			payload:  normalized,
		})
	}
	return out, nil, nil
}

func validateCreatePayloadTypes(payload map[string]any) error {
	for _, field := range []string{
		"access_token", "accessToken", "refresh_token", "session_token", "sessionToken",
		"type", "source_type", "channel_id", "status", "proxy", "group_id",
	} {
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

func normalizeAccountForCreate(payload map[string]any) map[string]any {
	if payload == nil {
		return nil
	}
	sourceType, channelID, ok := ResolveAccountSourceAndChannel(
		cleanAccountString(payload["source_type"]),
		cleanAccountString(payload["channel_id"]),
	)
	if !ok {
		return nil
	}

	item := cloneAccountItem(payload)
	delete(item, "accessToken")
	delete(item, "sessionToken")

	token := cleanAccountString(item["access_token"])
	sessionTok := rawSessionToken(item)
	cookie := rawCookie(item)
	if token == "" && sessionTok == "" && !nonEmptyCredentialValue(cookie) {
		return nil
	}
	if token != "" {
		item["access_token"] = token
	} else {
		delete(item, "access_token")
	}
	if sessionTok != "" {
		item["session_token"] = sessionTok
	}

	item["source_type"] = sourceType
	if _, hasChannel := item["channel_id"]; hasChannel {
		item["channel_id"] = channelID
	}
	syncChatGPTAccountMetadata(item, false, false)
	if cleanAccountString(item["type"]) == "" {
		if channelID == "chatgpt" {
			item["type"] = "free"
		} else {
			item["type"] = channelID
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

	if looksMaskedCredential(token) ||
		looksMaskedCredential(cleanAccountString(item["refresh_token"])) ||
		looksMaskedCredential(sessionTok) ||
		looksMaskedCredential(canonicalCookie(cookie)) ||
		looksMaskedCredential(cleanAccountString(item["proxy"])) {
		return nil
	}

	if token == "" {
		if snap, ok := SnapshotFromRaw(item); ok && snap.Identity() != "" {
			item["id"] = snap.Identity()
		}
	}
	return item
}

func (r *AccountsRepository) validateCreateEntries(entries []createPayloadEntry) error {
	for _, entry := range entries {
		item := entry.payload
		if err := r.validateAccountItemChannel(cleanAccountString(item["source_type"]), cleanAccountString(item["channel_id"])); err != nil {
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

func (r *AccountsRepository) validateAccountItemChannel(rawSource, rawChannel string) error {
	_, channelID, ok := ResolveAccountSourceAndChannel(rawSource, rawChannel)
	if !ok || !IsRetainedChannelID(channelID) || IsDeletedChannelID(channelID) {
		if rawChannel != "" && (!IsRetainedChannelID(rawChannel) || IsDeletedChannelID(rawChannel)) {
			return &ValidationError{Message: "unknown channel_id"}
		}
		return &ValidationError{Message: "unknown source_type"}
	}
	if r.channels != nil {
		if _, exists := r.channels.Get(channelID); !exists {
			return &ValidationError{Message: "unknown source_type"}
		}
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
	if value == "" || strings.EqualFold(value, "global") || strings.EqualFold(value, proxy.SourceDirect) {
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

func (r *AccountsRepository) applyAccountUpdate(next, projected map[string]any, input AccountUpdateInput) (bool, error) {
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
			// 若未同时传 channel_id，清除旧 channel_id 以按新 source_type 严格解析。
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
		if err := r.validateAccountItemChannel(resolvedSource, resolvedChannel); err != nil {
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
	if input.Notes != nil {
		value := strings.TrimSpace(*input.Notes)
		if cleanAccountString(next["notes"]) != value {
			next["notes"] = value
			changed = true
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
			if cleanAccountString(next["id"]) == "" {
				if snap, ok := SnapshotFromRaw(next); ok && snap.Identity() != "" {
					next["id"] = snap.Identity()
				}
			}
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

// validateUpdatedAccountCredentials 确保更新后的账号记录仍然持有目标渠道所需的非空有效凭据：
// 禁止把仅有 cookie/session_token 的账号改为 chatgpt/web/codex，也禁止通过更新清空账号的唯一有效凭据。
func validateUpdatedAccountCredentials(item map[string]any) error {
	_, channelID, ok := ResolveAccountSourceAndChannel(
		cleanAccountString(item["source_type"]),
		cleanAccountString(item["channel_id"]),
	)
	if !ok || !IsRetainedChannelID(channelID) {
		return &ValidationError{Message: "unknown source_type"}
	}
	token := cleanAccountString(item["access_token"])
	if channelID == "chatgpt" {
		if token == "" {
			return &ValidationError{Message: "chatgpt account requires non-empty access_token"}
		}
		return nil
	}
	sessionTok := rawSessionToken(item)
	hasCookie := nonEmptyCredentialValue(rawCookie(item))
	if token == "" && sessionTok == "" && !hasCookie {
		return &ValidationError{Message: fmt.Sprintf("%s account requires at least one valid credential", channelID)}
	}
	return nil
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

func normalizeAccountProxyValue(value string) (string, error) {
	text := strings.TrimSpace(value)
	if text == "" || strings.EqualFold(text, "global") {
		return text, nil
	}
	if strings.EqualFold(text, proxy.SourceDirect) {
		return proxy.SourceDirect, nil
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

func updateFingerprintPayload(input AccountUpdateInput) map[string]any {
	var payload map[string]any
	if input.StrictIDMode() {
		payload = map[string]any{"account_id": strings.TrimSpace(input.AccountID)}
	} else {
		payload = map[string]any{"access_token": input.lookupKey()}
	}
	if input.NewAccessToken != nil {
		payload["new_access_token"] = *input.NewAccessToken
	}
	if input.RefreshToken != nil {
		payload["refresh_token"] = *input.RefreshToken
	}
	if input.Type != nil {
		payload["type"] = *input.Type
	}
	if input.SourceType != nil {
		payload["source_type"] = *input.SourceType
	}
	if input.ChannelID != nil {
		payload["channel_id"] = *input.ChannelID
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
	if input.Notes != nil {
		payload["notes"] = *input.Notes
	}
	if input.Cookie != nil {
		payload["cookie"] = *input.Cookie
	}
	if input.SessionToken != nil {
		payload["session_token"] = *input.SessionToken
	}
	return payload
}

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

// hasNonBypassToken 报告新增账号中是否含有可 OAuth 续期的默认 ChatGPT 渠道账号。
func hasNonBypassToken(entries []createPayloadEntry) bool {
	for _, entry := range entries {
		source := NormalizeSourceType(cleanAccountString(entry.payload["source_type"]))
		channelID := ChannelIDOf(source, cleanAccountString(entry.payload["channel_id"]))
		if channelID == "chatgpt" {
			return true
		}
	}
	return false
}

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

var (
	_ AccountRepository      = (*AccountsRepository)(nil)
	_ AccountProbeRepository = (*AccountsRepository)(nil)
	_ AccountRefreshStore    = (*AccountsRepository)(nil)
)
