package config

// 本文件实现 Phase C3b Account Groups 域的 config.json 写核心：account_groups
// 整表替换（upsert/delete 共用），复用 writeMu / reload 最新 raw / atomic 原子写 /
// read-back/checksum / BackupError degraded 语义，与 C1 Settings / C2 Proxy 使用
// 同一把 writeMu 与同一原子写边界。
//
// 与 C1/C2 的差异：
//   - 本入口不管理 generation/idempotency —— 这两者由 accounts 域仓库
//     （internal/accounts AccountGroupRepository）统一持有，account groups 与
//     accounts 共用 DomainAccounts generation；两文件事务成功后一次推进。
//   - 校验 C2 兼容的 profile/group/direct proxy 引用：`profile:<id>` / `group:<id>`
//     前缀必须是已存在的命名 profile / proxy group；direct proxy URL 归一化；
//     "global" / 空 = 不使用代理。未变更的既有引用保留原值不重新校验（兼容历史
//     悬空引用，避免无关编辑被校验卡住）。
//   - 禁止把含 `[REDACTED]@` 掩码 userinfo 的代理写盘：与既有值掩码一致时保留
//     原值，否则 400 要求完整新代理。
//
// owner gate（active+go 且 flag 开启）由 internal/httpapi 在调用前通过
// control.Manager.WithWrite(control.DomainAccounts, ...) 统一施加；本包不依赖 control。

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/proxy"
)

// AccountGroupInput 是 account group 写 DTO（HTTP 层解析 body 后传入）。
// ProxyGroupID 是 legacy 兼容：仅在 Proxy 为空时生效，转成 `group:<id>` 引用。
type AccountGroupInput struct {
	ID           string
	Name         string
	Proxy        string
	ProxyGroupID string
	Enabled      bool
	Notes        string
	CreateOnly   bool
}

// AccountGroupsResult 是一次 account_groups 写的结果投影。Group 仅在 upsert 时
// 存在（被写入的 item）；generation 字段不在此处，由 accounts 域仓库附加。
type AccountGroupsResult struct {
	Group       map[string]any   `json:"group,omitempty"`
	Groups      []map[string]any `json:"groups"`
	ProxyGroups []map[string]any `json:"proxy_groups"`
	Degraded    bool             `json:"degraded"`
}

// AccountGroupValidationError 表示 account group 业务校验失败（对应 Python
// ValueError → 400）。
type AccountGroupValidationError struct {
	Message string
}

func (e *AccountGroupValidationError) Error() string { return e.Message }

// AccountGroupNotFoundError 表示要删除的 account group 不存在（对应 Python 404）。
type AccountGroupNotFoundError struct {
	ID string
}

func (e *AccountGroupNotFoundError) Error() string {
	return fmt.Sprintf("account group %q not found", e.ID)
}

// AccountGroupRestoreError 表示 account_groups 原子写的主文件替换/read-back/checksum
// 失败且恢复写前快照也失败。调用方（accounts 域仓库）必须把 Accounts 域 fail-closed
// （persistent unavailable + pool.MarkUnavailable），不能假装写成功或留下不一致状态。
type AccountGroupRestoreError struct {
	Reason string
	Err    error
}

func (e *AccountGroupRestoreError) Error() string {
	return fmt.Sprintf("account groups write failed and restore failed: %s: %v", e.Reason, e.Err)
}

func (e *AccountGroupRestoreError) Unwrap() error { return e.Err }

// AccountGroups 返回最新 raw 的 account_groups 列表（admin 编辑回显）。读取与
// Settings public 投影一样在 writeMu 下按 mtime 重载，避免外部配置变更后的明文
// 编辑面陈旧。
func (s *Store) AccountGroups() []map[string]any {
	if s == nil {
		return nil
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.reloadIfChangedLocked()
	return rawProxyList(s.loadRaw()["account_groups"])
}

// UpsertAccountGroup 创建或更新 account group（create_only 时已存在返回 400）。
// 经 writeMu 串行：reload 最新 raw → 校验/归一化 item（含 proxy 引用与 masked
// 保护）→ 按 slug id 去重 → 原子写 + read-back。不推进任何 generation（由
// accounts 域仓库在双文件事务成功后一次推进）。
func (s *Store) UpsertAccountGroup(ctx context.Context, input AccountGroupInput) (AccountGroupsResult, error) {
	if s == nil {
		return AccountGroupsResult{}, errors.New("config: nil store cannot upsert account groups")
	}
	if err := ctx.Err(); err != nil {
		return AccountGroupsResult{}, err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := ctx.Err(); err != nil {
		return AccountGroupsResult{}, err
	}
	s.reloadIfChangedLocked()
	raw := s.loadRaw()
	current := rawProxyList(raw["account_groups"])
	id := proxy.SlugID(proxy.StripPrefix(input.ID, "group:"))
	if id == "" {
		id = proxy.SlugID(input.Name)
	}
	if id == "" {
		return AccountGroupsResult{}, &AccountGroupValidationError{Message: "account group id is required"}
	}
	var existing map[string]any
	for _, item := range current {
		if proxy.SlugID(cleanString(item["id"])) == id {
			existing = item
			break
		}
	}
	if input.CreateOnly && existing != nil {
		return AccountGroupsResult{}, &AccountGroupValidationError{Message: "account group already exists"}
	}
	item, err := normalizeAccountGroupItem(input, existing, raw)
	if err != nil {
		return AccountGroupsResult{}, err
	}
	next := make([]any, 0, len(current)+1)
	for _, item := range current {
		if proxy.SlugID(cleanString(item["id"])) == id {
			continue // 被新 item 替换
		}
		next = append(next, item)
	}
	next = append(next, item)
	result, err := s.applyAccountGroupsLocked(ctx, next)
	if err != nil {
		return AccountGroupsResult{}, err
	}
	for _, group := range result.Groups {
		if proxy.SlugID(cleanString(group["id"])) == id {
			result.Group = group
			break
		}
	}
	return result, nil
}

// DeleteAccountGroup 删除 account group（不存在返回 AccountGroupNotFoundError）。
// 只改 config.json 的 account_groups；accounts 解绑由 accounts 域仓库在两文件
// 事务中先写 accounts.json。
func (s *Store) DeleteAccountGroup(ctx context.Context, id string) (AccountGroupsResult, error) {
	if s == nil {
		return AccountGroupsResult{}, errors.New("config: nil store cannot delete account groups")
	}
	if err := ctx.Err(); err != nil {
		return AccountGroupsResult{}, err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := ctx.Err(); err != nil {
		return AccountGroupsResult{}, err
	}
	s.reloadIfChangedLocked()
	raw := s.loadRaw()
	normalized := proxy.SlugID(proxy.StripPrefix(id, "group:"))
	if normalized == "" {
		return AccountGroupsResult{}, &AccountGroupValidationError{Message: "account group id is required"}
	}
	current := rawProxyList(raw["account_groups"])
	next := make([]any, 0, len(current))
	found := false
	for _, item := range current {
		if proxy.SlugID(cleanString(item["id"])) == normalized {
			found = true
			continue
		}
		next = append(next, item)
	}
	if !found {
		return AccountGroupsResult{}, &AccountGroupNotFoundError{ID: normalized}
	}
	return s.applyAccountGroupsLocked(ctx, next)
}

// applyAccountGroupsLocked 执行 account_groups 原子写（含 `.bak`）并 read-back/
// checksum 校验，成功后提交内存 raw。主文件替换成功但 `.bak` 失败时返回 degraded
// 结果（BackupError 语义）。read-back/checksum 失败时：普通失败用写前快照回写主文件；
// degraded（BackupError）失败**不得**用旧 snapshot 覆盖已提交 primary（C6.1），保留
// 提交态并持久 fail-closed。
// C6-P1：写前过 fencing 校验（外部改写/stale checksum 拒绝），写后原子提交共享
// sidecar checksum（settings/proxy generation 不变，由 accounts 域推进）。
// 调用方必须已持有 writeMu。
func (s *Store) applyAccountGroupsLocked(ctx context.Context, nextGroups []any) (AccountGroupsResult, error) {
	if err := ctx.Err(); err != nil {
		return AccountGroupsResult{}, err
	}
	if err := s.unavailableErrorLocked(); err != nil {
		return AccountGroupsResult{}, err
	}
	if err := s.checkConfigFencingLocked(); err != nil {
		return AccountGroupsResult{}, err
	}
	path := strings.TrimSpace(s.path)
	if path == "" {
		return AccountGroupsResult{}, errors.New("config: account groups update requires a config.json path")
	}
	if nextGroups == nil {
		nextGroups = []any{}
	}
	prevRaw := s.loadRaw()
	nextData := cloneMap(prevRaw)
	nextData["account_groups"] = nextGroups
	degraded := false
	// 与 C1 Settings / C2 Proxy 一致：经 s.writeConfigFile 走 writeFn 可注入边界，
	// 使 BackupError / read-back 故障路径可用同一故障注入方式测试。
	err := s.writeConfigFile(ctx, path, nextData)
	if err != nil {
		var backupErr *jsonio.BackupError
		if errors.As(err, &backupErr) {
			degraded = true
		} else {
			restoreErr := s.restoreConfigFileLocked(path, prevRaw)
			return AccountGroupsResult{}, fmt.Errorf("config: account groups write failed: %w (restore: %v)", err, restoreErr)
		}
	}
	// failAfterCommit 处理 read-back/checksum 失败：BackupError（degraded）表示 primary
	// 已替换，此时不得用旧 snapshot 覆盖已提交 primary（C6.1），保留提交态并持久
	// fail-closed，返回 AccountGroupRestoreError 使 accounts 域仓库整体 fail-closed；
	// 普通失败则用写前快照恢复，恢复失败同样 fail-closed。
	failAfterCommit := func(message string, cause error) (AccountGroupsResult, error) {
		if degraded {
			s.unavailableErr = fmt.Errorf("config: account groups %s: %w", message, cause)
			return AccountGroupsResult{}, &AccountGroupRestoreError{Reason: "degraded commit unverifiable (backup missing): " + message, Err: cause}
		}
		restoreErr := s.restoreConfigFileLocked(path, prevRaw)
		if restoreErr != nil {
			return AccountGroupsResult{}, &AccountGroupRestoreError{Reason: message, Err: restoreErr}
		}
		return AccountGroupsResult{}, fmt.Errorf("config: account groups %s: %w (restore ok)", message, cause)
	}
	readback, readErr := readSettingsPrimary(path)
	if readErr != nil {
		return failAfterCommit("read-back failed after write", readErr)
	}
	candChecksum, err := jsonio.Checksum(nextData)
	if err != nil {
		return failAfterCommit("checksum encode", err)
	}
	readChecksum, err := jsonio.Checksum(readback)
	if err != nil {
		return failAfterCommit("read-back checksum encode", err)
	}
	if candChecksum != readChecksum {
		return failAfterCommit("read-back checksum mismatch: primary changed unexpectedly", errors.New("checksum mismatch"))
	}
	s.storeRaw(readback)
	s.configChecksum = readChecksum
	// C6-P1：account groups 写只刷新共享 checksum（generation 由 accounts 域仓库
	// 在双文件事务后推进）。sidecar 提交失败是持久 fail-closed。
	if err := s.persistConfigFencingLocked(); err != nil {
		return AccountGroupsResult{}, s.fencingPersistFailLocked(err)
	}
	if info, err := os.Stat(path); err == nil {
		s.loadedMtimeNs = info.ModTime().UnixNano()
	}
	return AccountGroupsResult{
		Groups:      rawProxyList(readback["account_groups"]),
		ProxyGroups: rawProxyList(readback["proxy_groups"]),
		Degraded:    degraded,
	}, nil
}

// normalizeAccountGroupItem 校验并归一化单条 account group item（对齐 Python
// _upsert_account_group + C3b 引用校验）：id/name slug 派生、enabled bool、
// notes 去空白、proxy 引用归一化，并保留 existing 的 unknown 字段。
func normalizeAccountGroupItem(input AccountGroupInput, existing, raw map[string]any) (map[string]any, error) {
	id := proxy.SlugID(proxy.StripPrefix(input.ID, "group:"))
	if id == "" {
		id = proxy.SlugID(input.Name)
	}
	if id == "" {
		return nil, &AccountGroupValidationError{Message: "account group id is required"}
	}
	name := strings.TrimSpace(input.Name)
	if name == "" {
		name = id
	}
	proxyRef, err := normalizeAccountGroupProxy(input.Proxy, input.ProxyGroupID, existing, raw)
	if err != nil {
		return nil, err
	}
	item := map[string]any{
		"id":      id,
		"name":    name,
		"proxy":   proxyRef,
		"enabled": input.Enabled,
		"notes":   strings.TrimSpace(input.Notes),
	}
	if pgid := proxyGroupIDFromRef(proxyRef); pgid != "" {
		item["proxy_group_id"] = pgid
	}
	// 保留 unknown 字段（Python/运维侧可能写入）。
	if existing != nil {
		for key, value := range existing {
			if _, known := item[key]; !known {
				item[key] = value
			}
		}
	}
	return item, nil
}

// normalizeAccountGroupProxy 归一化 account group 的 proxy 引用：
//   - "" / "global" → ""（不使用代理）。
//   - 未变更的既有引用保留原值（兼容历史悬空引用）。
//   - `profile:<id>` / `group:<id>` → 必须是已存在的命名 profile / proxy group。
//   - 其余按 direct proxy URL 归一化（含 host:port / socks 升级）。
//   - 含 `[REDACTED]@` 掩码 userinfo：与既有值掩码一致时保留原值，否则 400。
func normalizeAccountGroupProxy(proxyValue, proxyGroupID string, existing, raw map[string]any) (string, error) {
	ref := strings.TrimSpace(proxyValue)
	if strings.EqualFold(ref, "global") {
		return "", nil
	}
	if ref == "" {
		if legacy := strings.TrimSpace(proxyGroupID); legacy != "" {
			ref = "group:" + legacy
		}
	}
	if ref == "" {
		return "", nil
	}
	// 未变更的既有引用：保留原值，不重新校验。
	if existing != nil {
		prev := strings.TrimSpace(cleanString(existing["proxy"]))
		if prev != "" && (strings.EqualFold(ref, prev) || accountGroupDerivedProxy(existing) == ref) {
			return prev, nil
		}
	}
	// masked round-trip：与既有值掩码一致时保留原 raw 值。
	if strings.Contains(ref, "[REDACTED]@") {
		if existing != nil {
			prev := strings.TrimSpace(cleanString(existing["proxy"]))
			if proxy.MaskProxyCredentials(prev) == ref {
				return prev, nil
			}
		}
		return "", &AccountGroupValidationError{Message: "代理地址包含脱敏凭据，必须提供完整新代理地址"}
	}
	lower := strings.ToLower(ref)
	if strings.HasPrefix(lower, "profile:") {
		id := proxy.SlugID(proxy.StripPrefix(ref, "profile:"))
		if id == "" {
			return "", &AccountGroupValidationError{Message: "proxy profile reference 缺少 id"}
		}
		if !proxyProfileExists(raw, id) {
			return "", &AccountGroupValidationError{Message: fmt.Sprintf("proxy profile %q 不存在", id)}
		}
		return "profile:" + id, nil
	}
	if strings.HasPrefix(lower, "group:") {
		id := proxy.SlugID(proxy.StripPrefix(ref, "group:"))
		if id == "" {
			return "", &AccountGroupValidationError{Message: "proxy group reference 缺少 id"}
		}
		if !proxyGroupExists(raw, id) {
			return "", &AccountGroupValidationError{Message: fmt.Sprintf("proxy group %q 不存在", id)}
		}
		return "group:" + id, nil
	}
	return proxy.NormalizeProxyURL(ref), nil
}

// accountGroupDerivedProxy 计算 existing item 的规范化引用（proxy 为空时由
// proxy_group_id 派生），用于判断 incoming 引用是否与既有值一致。
func accountGroupDerivedProxy(item map[string]any) string {
	if p := strings.TrimSpace(cleanString(item["proxy"])); p != "" {
		if strings.EqualFold(p, "global") {
			return ""
		}
		return p
	}
	if legacy := strings.TrimSpace(cleanString(item["proxy_group_id"])); legacy != "" {
		return "group:" + legacy
	}
	return ""
}

// proxyGroupIDFromRef 从 `group:<id>` 引用中提取 proxy group id（对齐 Python
// _proxy_group_id_from_reference）。
func proxyGroupIDFromRef(ref string) string {
	lower := strings.ToLower(strings.TrimSpace(ref))
	if !strings.HasPrefix(lower, "group:") {
		return ""
	}
	return proxy.SlugID(strings.TrimSpace(strings.SplitN(ref, ":", 2)[1]))
}

func proxyProfileExists(raw map[string]any, id string) bool {
	for _, item := range rawProxyList(raw["proxy_profiles"]) {
		if proxy.SlugID(cleanString(item["id"])) == id {
			return true
		}
	}
	return false
}

func proxyGroupExists(raw map[string]any, id string) bool {
	for _, item := range rawProxyList(raw["proxy_groups"]) {
		if proxy.SlugID(cleanString(item["id"])) == id {
			return true
		}
	}
	return false
}
