package accounts

// 本文件实现 Phase C3 的共享 Accounts 事务域（AccountsDomain）。C3b Account Groups
// 与 C3c Accounts 两个 repository 各自 embed 同一实例，保证以下状态严格共享：
//   - accounts transaction mutex（串行化全部 accounts.json 写）
//   - DomainAccounts commit generation（group/accounts 写共用一套计数）
//   - idempotency namespace（跨 repository 同 key 不同 op/actor/fingerprint → 409）
//   - fail-closed unavailableErr（任一 repository 恢复失败同时阻断两个 repository）
//   - 唯一 raw JSON writer / accounts path / *proxy.GroupRegistry / *accounts.Pool
//
// 锁序固定为：owner.mu → AccountsDomain.mu → config.writeMu → registry.mu → pool.mu。
// 任何 repository 方法持 domain.mu 时不得跨调另一个 repository（避免反向持锁死锁）。
// 组合根只调用一次 NewAccountsDomain，再分别传给 NewAccountGroupRepository（旧 5 参数
// 构造器保持兼容）与 NewAccountsRepository。
//
// owner gate（active+go 且 flag 开启）由 internal/httpapi 在调用前通过
// control.Manager.WithWrite(control.DomainAccounts, ...) 统一施加；本包不依赖 control。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/storage"
)

const (
	// accountsIdemMaxRecords 是 accounts 域 idempotency 记录的 FIFO 上界。
	accountsIdemMaxRecords = 256
	// accountRestoreTimeout 保证请求取消后仍有一个有界窗口恢复/应用提交后的 side effect。
	accountRestoreTimeout = 5 * time.Second
	// accountGroupsTxnSuffix 是双文件事务的 durable intent marker；marker 只含
	// 操作元数据，不含 accounts/config 原始内容或任何凭据。
	accountGroupsTxnSuffix = ".account-groups.txn"
	accountGroupsTxnSchema = 1
)

// CommitMeta 是 accounts 域写结果中的 generation/idempotency/degraded 元信息，
// 由 C3b/C3c 两个 repository 的 result 类型嵌入并输出为平铺 JSON 字段。
type CommitMeta struct {
	Generation         uint64
	CurrentGeneration  uint64
	PreviousGeneration uint64
	Idempotent         bool
	Degraded           bool
}

// accountIdemRecord 记录 accounts 域 idempotency_key 的绑定信息。只保存脱敏/标量
// public result（Added/Skipped/Updated/Removed/Refreshed/Errors/Deleted/GroupID、
// AccountID、ReturnItems、generation、degraded）；绝不保存 Items/Group/Groups/
// ProxyGroups 或 raw access_token/cookie/proxy userinfo。AccountID 是稳定 opaque hash，
// replay 时从当前严格 reload/readback 重建 admin items/item。
type accountIdemRecord struct {
	Actor              string
	Fingerprint        string
	Op                 string // "upsert_group"|"delete_group"|"bind_accounts"|"create_accounts"|"update_account"|"delete_accounts"|"batch_update_accounts"
	GroupID            string // group 写目标 id；bind 的 group_id（空=解绑）
	AccountID          string // update 目标账号的 credential-free opaque identity
	ReturnItems        bool   // create replay 是否返回 items；delete 恒 false
	Deleted            string
	Updated            int
	Added              int
	Skipped            int
	Refreshed          int
	Removed            int
	RefreshDeferred    bool
	Errors             []string
	Generation         uint64 // 原 commit generation；no-op 为当时 current generation
	PreviousGeneration uint64
	Degraded           bool
}

// AccountsDomain 是 accounts.json 域写的共享事务状态。组合根只创建一个实例并注入
// C3b/C3c 两个 repository；任何写先经本域 mutex 串行，成功后一次推进共享 generation。
type AccountsDomain struct {
	configStore  *config.Store
	writer       storage.Writer
	channels     *channels.Registry
	registry     *proxy.GroupRegistry
	pool         *Pool
	accountsPath string

	mu             sync.Mutex
	gen            uint64
	idem           map[string]accountIdemRecord
	idemOrder      []string
	unavailableErr error
}

type accountGroupsTxnMarker struct {
	SchemaVersion int    `json:"schema_version"`
	Operation     string `json:"operation"`
	GroupID       string `json:"group_id"`
	AccountsHash  string `json:"accounts_hash"`
	ConfigHash    string `json:"config_hash"`
	CreatedAt     string `json:"created_at"`
}

// NewAccountsDomain 构造共享 Accounts 事务域。accountsPath 来自 storage.Writer.Paths()
// 的 accounts 路径（与 reader 同源）；configStore 复用唯一 Config Store 的 writeMu/原子
// 边界；registry/pool 为共享 pointer，写后原地刷新。渠道 registry 缺省使用内建表，
// 组合根可通过 SetChannelRegistry 注入其唯一实例。
func NewAccountsDomain(configStore *config.Store, writer storage.Writer, accountsPath string, registry *proxy.GroupRegistry, pool *Pool) *AccountsDomain {
	d := &AccountsDomain{
		configStore:  configStore,
		writer:       writer,
		channels:     channels.Default(),
		registry:     registry,
		pool:         pool,
		accountsPath: accountsPath,
		idem:         map[string]accountIdemRecord{},
	}
	if err := inspectAccountGroupsTxnMarker(accountsPath); err != nil {
		d.unavailableErr = err
	}
	if pool != nil && writer != nil && strings.TrimSpace(accountsPath) != "" {
		pool.SetVerificationPersister(d.persistVerificationState)
	}
	return d
}

// persistVerificationState 将号池中指定账号的最新人工验证暂停状态同步持久化到 accounts.json，
// 确保进程重启后不会丢失 challenge pause 导致被暂停账号被重新派发。
// 锁序严格遵守 AccountsDomain.mu -> pool.mu，绝不在持 pool.mu 时反向调用。
func (d *AccountsDomain) persistVerificationState(identity string) {
	if d == nil || d.writer == nil || strings.TrimSpace(d.accountsPath) == "" || d.pool == nil {
		return
	}
	key := strings.TrimSpace(identity)
	if key == "" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.unavailableErr != nil {
		return
	}
	snap, ok := d.pool.GetAccount(key)
	if !ok {
		return
	}
	items, prevExists, err := d.reloadAccountsLocked()
	if err != nil {
		return
	}
	idx := indexAccountByProbeIdentity(items, snap.Identity())
	if idx < 0 {
		idx = indexAccountByToken(items, key)
	}
	if idx < 0 {
		return
	}
	current := items[idx]
	curRequired := asBool(current["verification_required"])
	curReason := cleanAccountString(current["verification_reason"])
	curSetAt := cleanAccountString(current["verification_set_at"])

	wantReason := ""
	wantSetAt := ""
	if snap.VerificationRequired {
		wantReason = SanitizeReason(firstNonEmptyTrim(snap.VerificationReason, "human verification required"))
		if !snap.VerificationSetAt.IsZero() {
			wantSetAt = snap.VerificationSetAt.UTC().Format(time.RFC3339Nano)
		}
	}
	if curRequired == snap.VerificationRequired && curReason == wantReason && curSetAt == wantSetAt {
		return
	}

	prevItems := cloneAccountItems(items)
	next := cloneAccountItems(items)
	nextItem := cloneAccountItem(current)
	if snap.VerificationRequired {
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
	next[idx] = nextItem

	ctx, cancel := context.WithTimeout(context.Background(), accountRestoreTimeout)
	defer cancel()
	readback, degraded, err := d.commitAccountsLocked(ctx, next, prevItems, prevExists)
	if err != nil {
		return
	}
	fp := domainFingerprint("system:pool", "persist_verification", map[string]any{
		"identity": snap.Identity(),
		"required": snap.VerificationRequired,
	})
	rec := accountIdemRecord{
		Actor:       "system:pool",
		Fingerprint: fp,
		Op:          "persist_verification",
		AccountID:   snap.Identity(),
		Updated:     1,
		Degraded:    degraded,
	}
	_, _ = d.commitSideEffectsLocked(ctx, d.gen, "persist_verification", fp, "", "system:pool", rec, true, readback)
}

func accountGroupsTxnPath(accountsPath string) string {
	path := strings.TrimSpace(accountsPath)
	if path == "" {
		return ""
	}
	return path + accountGroupsTxnSuffix
}

func inspectAccountGroupsTxnMarker(accountsPath string) error {
	path := accountGroupsTxnPath(accountsPath)
	if path == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("interrupted account groups transaction marker unreadable")
	}
	var marker accountGroupsTxnMarker
	if err := jsonio.Unmarshal(raw, &marker); err != nil || marker.SchemaVersion != accountGroupsTxnSchema ||
		strings.TrimSpace(marker.Operation) != "delete_group" || strings.TrimSpace(marker.GroupID) == "" {
		return fmt.Errorf("interrupted account groups transaction marker invalid")
	}
	return fmt.Errorf("interrupted account groups transaction requires reconciliation")
}

func writeAccountGroupsTxnMarker(accountsPath, groupID string) error {
	path := accountGroupsTxnPath(accountsPath)
	if path == "" {
		return errors.New("accounts transaction marker path is empty")
	}
	marker := accountGroupsTxnMarker{
		SchemaVersion: accountGroupsTxnSchema,
		Operation:     "delete_group",
		GroupID:       groupID,
		CreatedAt:     time.Now().UTC().Format(time.RFC3339Nano),
	}
	raw, err := json.Marshal(marker)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func clearAccountGroupsTxnMarker(accountsPath string) {
	path := accountGroupsTxnPath(accountsPath)
	if path != "" {
		_ = os.Remove(path)
	}
}

// SetChannelRegistry 为 repository 级 source_type 校验注入 composition root 的唯一
// channel registry。必须在仓库对外发布前调用；运行期不得替换。
func (d *AccountsDomain) SetChannelRegistry(registry *channels.Registry) {
	if d == nil || registry == nil {
		return
	}
	d.channels = registry
}

// Generation 返回当前 accounts 域 generation（供错误响应与展示）。nil 返回 0。
func (d *AccountsDomain) Generation() uint64 {
	if d == nil {
		return 0
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.gen
}

// commitSideEffectsLocked 是 C3b/C3c 成功提交后共享的 post-commit side effect：
// 推进一次 generation、刷新唯一 Proxy registry、按需原地 reconcile AccountPool、
// 写入 idempotency 记录。到达此处时 durable 提交已成功，不得因请求取消而放弃
// side effect；pool reconcile 内部使用独立有界 context。reconcile 失败把 meta 标记
// committed-but-degraded，并把 pool 置为 unavailable。调用方必须已持有 d.mu。
func (d *AccountsDomain) commitSideEffectsLocked(ctx context.Context, prevGen uint64, op, fp, idemKey, actorID string, rec accountIdemRecord, reconcile bool, readback []map[string]any) (CommitMeta, error) {
	gen := prevGen + 1
	d.gen = gen
	meta := CommitMeta{
		Generation:         gen,
		CurrentGeneration:  gen,
		PreviousGeneration: prevGen,
		Degraded:           rec.Degraded,
	}
	// 原地刷新唯一 Proxy registry（account_groups 的 proxy 引用可能变化）。
	if d.registry != nil && d.configStore != nil {
		d.registry.ReloadFromConfig(d.configStore.Raw())
	}
	// accounts.json 变化时按同 generation 原地 reconcile AccountPool（不替换 pointer）。
	// 失败 → committed-but-degraded：200 响应 degraded=true，且 idempotency 记录保存
	// 该 degraded 事实，禁止 pool 继续使用旧的（可能含已删除凭据的）快照。
	if reconcile && d.pool != nil {
		if d.reconcilePoolAfterCommit(readback, gen) {
			meta.Degraded = true
			rec.Degraded = true
		}
	}
	// idempotency 记录只保存脱敏/标量字段（不保存 Items/Group/Groups/ProxyGroups）。
	if idemKey != "" {
		if d.idem == nil {
			d.idem = map[string]accountIdemRecord{}
		}
		rec.Generation = meta.Generation
		rec.PreviousGeneration = meta.PreviousGeneration
		rec.Degraded = meta.Degraded
		d.idem[idemKey] = rec
		d.idemOrder = append(d.idemOrder, idemKey)
		d.trimIdem()
	}
	return meta, nil
}

// checkIdemLocked 检查幂等键：命中同 actor 同 fingerprint 返回命中记录，否则返回
// IdempotencyConflictError；key 为空返回 nil。调用方必须已持有 d.mu。
func (d *AccountsDomain) checkIdemLocked(key, actorID, fp string) (*accountIdemRecord, error) {
	if key == "" {
		return nil, nil
	}
	if rec, ok := d.idem[key]; ok {
		if rec.Actor == actorID && rec.Fingerprint == fp {
			copy := rec
			return &copy, nil
		}
		return nil, &IdempotencyConflictError{Key: key}
	}
	return nil, nil
}

func (d *AccountsDomain) trimIdem() {
	if len(d.idem) <= accountsIdemMaxRecords {
		return
	}
	for len(d.idem) > accountsIdemMaxRecords && len(d.idemOrder) > 0 {
		oldest := d.idemOrder[0]
		d.idemOrder = d.idemOrder[1:]
		delete(d.idem, oldest)
	}
}

// reconcilePoolAfterCommit 用独立有界 context 原地 reconcile AccountPool：durable
// 已提交，请求在提交后被取消时 side effect 仍完成。返回 true 表示 reconcile 失败，
// 调用方必须把结果标记 committed-but-degraded；pool 已 fail-closed，下次同
// generation read-back 重试恢复。调用方必须已持有 d.mu。
func (d *AccountsDomain) reconcilePoolAfterCommit(readback []map[string]any, generation uint64) bool {
	rctx, cancel := context.WithTimeout(context.Background(), accountRestoreTimeout)
	defer cancel()
	if err := d.pool.Reconcile(rctx, readback, generation); err != nil {
		d.pool.MarkUnavailable(err)
		return true
	}
	return false
}

// commitAccountsLocked 执行 accounts.json 原子写（含 `.bak`）并 read-back/checksum
// 校验，成功后返回 read-back 原始列表。主文件替换成功但 `.bak` 失败时返回 degraded
// （BackupError 语义）。read-back/checksum 失败时用写前快照恢复。调用方必须已持有 d.mu。
func (d *AccountsDomain) commitAccountsLocked(ctx context.Context, next []map[string]any, prev []map[string]any, prevExists bool) ([]map[string]any, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if d.writer == nil {
		return nil, false, errors.New("accounts: no accounts writer configured")
	}
	if strings.TrimSpace(d.accountsPath) == "" {
		return nil, false, errors.New("accounts: accounts path is empty")
	}
	if next == nil {
		next = []map[string]any{}
	}
	degraded := false
	err := d.writer.SaveAccounts(ctx, next)
	if err != nil {
		var backupErr *jsonio.BackupError
		if errors.As(err, &backupErr) {
			degraded = true
		} else {
			return nil, false, err
		}
	}
	readback, readErr := readAccountsPrimary(d.accountsPath)
	if readErr != nil {
		restoreErr := d.restoreAccountsLocked(d.accountsPath, prev, prevExists)
		return nil, false, fmt.Errorf("accounts: read-back failed after write: %w (restore: %v)", readErr, restoreErr)
	}
	candChecksum, err := jsonio.Checksum(next)
	if err != nil {
		return nil, false, fmt.Errorf("accounts: checksum encode: %w", err)
	}
	readChecksum, err := jsonio.Checksum(readback)
	if err != nil {
		return nil, false, fmt.Errorf("accounts: read-back checksum encode: %w", err)
	}
	if candChecksum != readChecksum {
		restoreErr := d.restoreAccountsLocked(d.accountsPath, prev, prevExists)
		return nil, false, fmt.Errorf("accounts: read-back checksum mismatch: primary changed unexpectedly (restore: %v)", restoreErr)
	}
	return readback, degraded, nil
}

// restoreAccountsLocked 使用独立的有界 context 恢复写前 accounts 快照；恢复失败会
// 持久标记仓库 unavailable，后续写全部 fail-closed。调用方必须已持有 d.mu。
func (d *AccountsDomain) restoreAccountsLocked(path string, prev []map[string]any, prevExists bool) error {
	restoreCtx, cancel := context.WithTimeout(context.Background(), accountRestoreTimeout)
	defer cancel()
	err := restoreAccounts(restoreCtx, path, prev, prevExists)
	if err != nil {
		// 恢复失败时同时把 AccountPool 置为 unavailable：磁盘状态可能与 pool 快照
		// 不一致（可能含已删除凭据），禁止继续用旧快照选择账号（fail-closed）。
		d.failClosedLocked(fmt.Errorf("accounts snapshot restore failed: %w", err))
	}
	return err
}

// failClosedLocked 把 Accounts 域持久标记 unavailable，并同步把 AccountPool 置为
// unavailable（禁止继续用旧快照选择账号）。两个 repository 都经 reloadAccountsLocked
// 与各写入口检查 unavailableErr，从而同时 fail-closed。调用方必须已持有 d.mu。
func (d *AccountsDomain) failClosedLocked(err error) {
	d.unavailableErr = err
	if d.pool != nil {
		d.pool.MarkUnavailable(err)
	}
}

// reloadAccountsLocked 每次写前严格读取最新 accounts.json（保留 unknown 字段）。
// 主文件损坏时从 `.bak` 恢复读取；两者都不存在表示首次初始化，返回空列表；
// 任一文件存在但两者均不可解码时返回 UnavailableError 并 fail-closed，禁止把
// 损坏数据静默当成空列表覆盖。调用方必须已持有 d.mu。
func (d *AccountsDomain) reloadAccountsLocked() ([]map[string]any, bool, error) {
	if d.unavailableErr != nil {
		return nil, false, &UnavailableError{Err: fmt.Errorf("repository unavailable: %w", d.unavailableErr)}
	}
	if strings.TrimSpace(d.accountsPath) == "" {
		return nil, false, &UnavailableError{Err: errors.New("accounts path is empty")}
	}
	items, exists, err := readAccountsSnapshot(d.accountsPath)
	if err != nil {
		return nil, false, &UnavailableError{Err: fmt.Errorf("accounts snapshot reload failed: %w", err)}
	}
	return items, exists, nil
}

// domainFingerprint 计算 accounts 域写 idempotency 的 canonical fingerprint。
// payload 中的 raw 凭据只参与校验和计算，最终指纹是 SHA-256 hex，不落盘明文。
func domainFingerprint(actor, op string, payload map[string]any) string {
	sum, err := jsonio.Checksum(map[string]any{"actor": actor, "op": op, "payload": payload})
	if err != nil {
		return fmt.Sprintf("%s:%s", actor, op)
	}
	return sum
}

// StableOpaqueAccountID 返回单条账号稳定、去凭据的不透明 ID：
//   - 与运行时快照及 SnapshotFromRaw.Identity() 同口径；
//   - 严禁返回 access_token / refresh_token / session_token / cookie 原文或 JWT/Bearer/Cookie 形态串；
//   - 对缺凭据的 incomplete 记录，在显式 id / account_id 非凭据形态时保留其稳定标识，确保管理端可精准定位。
func StableOpaqueAccountID(raw map[string]any, runtimeSnap *AccountSnapshot) string {
	if runtimeSnap != nil {
		if id := strings.TrimSpace(runtimeSnap.Identity()); id != "" && !looksLikeCredentialID(id) && !matchesAnyRawCredential(raw, id) {
			return id
		}
	}
	if raw == nil {
		return ""
	}
	if snap, ok := SnapshotFromRaw(raw); ok {
		if id := strings.TrimSpace(snap.Identity()); id != "" && !looksLikeCredentialID(id) && !matchesAnyRawCredential(raw, id) {
			return id
		}
		return deriveCredentialOpaqueID(raw)
	}
	id := strings.TrimSpace(asString(raw["id"]))
	if id == "" {
		id = strings.TrimSpace(asString(raw["account_id"]))
	}
	if id == "" || looksLikeCredentialID(id) || matchesAnyRawCredential(raw, id) {
		return deriveCredentialOpaqueID(raw)
	}
	return id
}

func matchesAnyRawCredential(raw map[string]any, candidate string) bool {
	want := strings.TrimSpace(candidate)
	if want == "" || raw == nil {
		return false
	}
	for _, key := range []string{"access_token", "accessToken", "refresh_token", "refreshToken", "session_token", "sessionToken"} {
		if val := strings.TrimSpace(asString(raw[key])); val != "" && val == want {
			return true
		}
	}
	if ck := rawCookie(raw); ck != nil && nonEmptyCredentialValue(ck) {
		if text := canonicalCookie(ck); text != "" && text == want {
			return true
		}
		if rawStr, ok := ck.(string); ok && strings.TrimSpace(rawStr) == want {
			return true
		}
	}
	return false
}

func deriveCredentialOpaqueID(raw map[string]any) string {
	if raw == nil {
		return ""
	}
	if tok := strings.TrimSpace(asString(raw["access_token"])); tok != "" {
		return opaqueAccountID(tok)
	}
	if tok := strings.TrimSpace(asString(raw["accessToken"])); tok != "" {
		return opaqueAccountID(tok)
	}
	if sess := rawSessionToken(raw); sess != "" {
		return opaqueAccountID(sess)
	}
	if ck := rawCookie(raw); ck != nil && nonEmptyCredentialValue(ck) {
		return opaqueCookieID(ck)
	}
	return ""
}

// matchesStrictAccountID 严格按稳定不透明 ID 精确匹配账号，绝不回落至明文凭据或 user_id 匹配。
func matchesStrictAccountID(item map[string]any, rowAccountID, targetID string) bool {
	want := strings.TrimSpace(targetID)
	if want == "" || item == nil {
		return false
	}
	if matchesAnyRawCredential(item, want) {
		return false
	}
	if stableID := StableOpaqueAccountID(item, nil); stableID != "" && stableID == want {
		return true
	}
	if rID := strings.TrimSpace(rowAccountID); rID != "" && rID == want && !looksLikeCredentialID(rID) {
		return true
	}
	return false
}

// matchesStrictAccountIDSet 严格判断账号是否命中目标稳定不透明 ID 集合（绝不按凭据匹配）。
func matchesStrictAccountIDSet(item map[string]any, rowAccountID string, targetSet map[string]bool) bool {
	if item == nil || len(targetSet) == 0 {
		return false
	}
	if stableID := StableOpaqueAccountID(item, nil); stableID != "" && targetSet[stableID] && !matchesAnyRawCredential(item, stableID) {
		return true
	}
	if rID := strings.TrimSpace(rowAccountID); rID != "" && targetSet[rID] && !looksLikeCredentialID(rID) && !matchesAnyRawCredential(item, rID) {
		return true
	}
	return false
}

// indexAccountByStrictID 仅按稳定不透明 ID 精确查找账号索引，不存在返回 -1。
func indexAccountByStrictID(items []map[string]any, targetID string) int {
	want := strings.TrimSpace(targetID)
	if want == "" {
		return -1
	}
	for i, item := range items {
		if matchesStrictAccountID(item, "", want) {
			return i
		}
	}
	return -1
}

// indexAccountByToken 返回 items 中 access_token/id/account_id/user_id 或派生不透明 Identity 匹配的索引；
// 不存在返回 -1（同时支持 token 类与 Vivify/igly 的 session_token/cookie 类账号）。
func indexAccountByToken(items []map[string]any, token string) int {
	key := strings.TrimSpace(token)
	if key == "" {
		return -1
	}
	for i, item := range items {
		if item == nil {
			continue
		}
		if cleanAccountString(item["access_token"]) == key ||
			cleanAccountString(item["id"]) == key ||
			cleanAccountString(item["account_id"]) == key ||
			cleanAccountString(item["user_id"]) == key {
			return i
		}
		if snap, ok := SnapshotFromRaw(item); ok && snap.Identity() == key {
			return i
		}
	}
	return -1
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
	return nil, false, fmt.Errorf("accounts: snapshot failed: %w", readErr)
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
		return nil, errors.New("accounts: accounts root must be an array")
	}
	out := make([]map[string]any, 0, len(raw))
	for index, item := range raw {
		object, ok := item.(map[string]any)
		if !ok || object == nil {
			return nil, fmt.Errorf("accounts: account item %d must be an object", index)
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
