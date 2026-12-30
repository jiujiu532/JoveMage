package config

// 本文件实现 Phase C2 Proxy 域写核心：proxy_profiles / proxy_groups 的
// upsert 与 delete，走 config repository（writeMu + reload 最新 raw + generation/
// idempotency + 原子写 + read-back/checksum + BackupError degraded），
// 与 C1 Settings 使用同一把 writeMu 与同一原子写边界。
//
// 与 Settings 的差异：
//   - proxy_profiles / proxy_groups 不在 settingsUpdateKeys 白名单内，写入口独立，
//     不经过 FilterSettingsPatch，避免把整表 list 误当 settings 字段。
//   - 两表都是 list，采用整键替换；upsert 按 id 去重后 append（对齐 Python）。
//   - 删除带引用保护：账号/账号组/默认出口/fallback/runtime proxy 仍引用时拒绝。
//
// owner gate（active+go 且 flag 开启）由 internal/httpapi 在调用前通过
// control.Manager.WithWrite 统一施加；本包不依赖 control，保持低层可测试。

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/proxy"
)

const proxyIdemMaxRecords = 256

// ProxyWriteMeta 是 proxy 写请求的控制元信息（不写入 config.json）。
type ProxyWriteMeta struct {
	ExpectedGeneration *uint64
	IdempotencyKey     string
}

// ProxyUpdateResult 是一次 proxy 写的结果投影。
type ProxyUpdateResult struct {
	Profile            map[string]any   `json:"profile,omitempty"`
	Profiles           []map[string]any `json:"profiles"`
	Group              map[string]any   `json:"group,omitempty"`
	Groups             []map[string]any `json:"groups"`
	Deleted            string           `json:"deleted,omitempty"`
	Generation         uint64           `json:"generation"`
	PreviousGeneration uint64           `json:"previous_generation"`
	Idempotent         bool             `json:"idempotent"`
	Degraded           bool             `json:"degraded"`
}

// ProxyValidationError 表示 proxy 域业务校验失败（对应 Python ValueError → 400）。
type ProxyValidationError struct {
	Message string
}

func (e *ProxyValidationError) Error() string { return e.Message }

// ProxyNotFoundError 表示要删除的 profile/group 不存在（对应 Python 404）。
type ProxyNotFoundError struct {
	Kind string // "profile" | "group"
	ID   string
}

func (e *ProxyNotFoundError) Error() string {
	return fmt.Sprintf("proxy %s %q not found", e.Kind, e.ID)
}

// proxyIdemRecord 记录 proxy 域 idempotency_key 的绑定信息。
type proxyIdemRecord struct {
	Actor       string
	Fingerprint string
	Result      ProxyUpdateResult
}

// ProxyGeneration 返回当前 proxy 域 generation（供错误响应与空操作展示）。
func (s *Store) ProxyGeneration() uint64 {
	if s == nil {
		return 0
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.proxyGen
}

// UpsertProxyProfile 创建或更新命名 profile（create_only 时已存在返回 400）。
// 经 writeMu 串行：reload 最新 raw → 归一化 item → 按 id 去重 → 原子写 + read-back。
func (s *Store) UpsertProxyProfile(ctx context.Context, input proxy.ProfileInput, meta ProxyWriteMeta, actor string) (ProxyUpdateResult, error) {
	item, err := proxy.NormalizeProfileItem(input)
	if err != nil {
		return ProxyUpdateResult{}, err
	}
	if s == nil {
		return ProxyUpdateResult{}, errors.New("config: nil store cannot update proxy profiles")
	}
	if err := ctx.Err(); err != nil {
		return ProxyUpdateResult{}, err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	result, err := s.proxyUpsertLocked(ctx, item, input.CreateOnly, "profile", proxyFingerprint(actor, "upsert_profile", item), meta, actor)
	if err != nil {
		return ProxyUpdateResult{}, err
	}
	return result, nil
}

// DeleteProxyProfile 删除命名 profile；被账号/账号组/默认出口等引用时返回
// *proxy.ReferenceError（400/409）。accounts 用于引用保护扫描。
func (s *Store) DeleteProxyProfile(ctx context.Context, id string, accounts []map[string]any, meta ProxyWriteMeta, actor string) (ProxyUpdateResult, error) {
	return s.proxyDeleteLocked(ctx, id, "profile", accounts, nil, meta, actor)
}

// DeleteProxyProfileWithAccountGroups 删除命名 profile，并把外部 SQL 托管的 accountGroups 一并纳入引用保护扫描（W5）。
func (s *Store) DeleteProxyProfileWithAccountGroups(ctx context.Context, id string, accounts []map[string]any, accountGroups []map[string]any, meta ProxyWriteMeta, actor string) (ProxyUpdateResult, error) {
	return s.proxyDeleteLocked(ctx, id, "profile", accounts, accountGroups, meta, actor)
}

// UpsertProxyGroup 创建或更新 proxy group（create_only 时已存在返回 400）。
func (s *Store) UpsertProxyGroup(ctx context.Context, input proxy.GroupInput, meta ProxyWriteMeta, actor string) (ProxyUpdateResult, error) {
	item, err := proxy.NormalizeGroupItem(input)
	if err != nil {
		return ProxyUpdateResult{}, err
	}
	if s == nil {
		return ProxyUpdateResult{}, errors.New("config: nil store cannot update proxy groups")
	}
	if err := ctx.Err(); err != nil {
		return ProxyUpdateResult{}, err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	result, err := s.proxyUpsertLocked(ctx, item, input.CreateOnly, "group", proxyFingerprint(actor, "upsert_group", item), meta, actor)
	if err != nil {
		return ProxyUpdateResult{}, err
	}
	return result, nil
}

// DeleteProxyGroup 删除 proxy group；被引用时返回 *proxy.ReferenceError。
func (s *Store) DeleteProxyGroup(ctx context.Context, id string, accounts []map[string]any, meta ProxyWriteMeta, actor string) (ProxyUpdateResult, error) {
	return s.proxyDeleteLocked(ctx, id, "group", accounts, nil, meta, actor)
}

// DeleteProxyGroupWithAccountGroups 删除 proxy group，并把外部 SQL 托管的 accountGroups 一并纳入引用保护扫描（W5）。
func (s *Store) DeleteProxyGroupWithAccountGroups(ctx context.Context, id string, accounts []map[string]any, accountGroups []map[string]any, meta ProxyWriteMeta, actor string) (ProxyUpdateResult, error) {
	return s.proxyDeleteLocked(ctx, id, "group", accounts, accountGroups, meta, actor)
}

// ProxyProfiles 返回最新 raw 的 proxy_profiles 列表（admin 编辑回显）。读取与 Settings
// public 投影一样在 writeMu 下按 mtime 重载，避免外部配置变更后的明文编辑面陈旧。
func (s *Store) ProxyProfiles() []map[string]any {
	if s == nil {
		return nil
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.reloadIfChangedLocked()
	return rawProxyList(s.loadRaw()["proxy_profiles"])
}

// ProxyGroups 返回最新 raw 的 proxy_groups 列表（admin 编辑回显）。
func (s *Store) ProxyGroups() []map[string]any {
	if s == nil {
		return nil
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.reloadIfChangedLocked()
	return rawProxyList(s.loadRaw()["proxy_groups"])
}

// ProxyProfilesWithGeneration 在同一个 writeMu 临界区内按 mtime 重载最新 raw，
// 返回深拷贝后的 proxy_profiles 不可变列表副本与同一快照的 proxy 域 generation，
// 避免列表与 generation 分属两次锁导致的错位。
// 当 s == nil 时返回空切片、0、false（绝不伪造合法初始版本 0）。
func (s *Store) ProxyProfilesWithGeneration() ([]map[string]any, uint64, bool) {
	if s == nil {
		return []map[string]any{}, 0, false
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.reloadIfChangedLocked()
	return cloneProxyList(s.loadRaw()["proxy_profiles"]), s.proxyGen, true
}

// ProxyGroupsWithGeneration 在同一个 writeMu 临界区内按 mtime 重载最新 raw，
// 返回深拷贝后的 proxy_groups 不可变列表副本与同一快照的 proxy 域 generation，
// 避免列表与 generation 分属两次锁导致的错位。
// 当 s == nil 时返回空切片、0、false（绝不伪造合法初始版本 0）。
func (s *Store) ProxyGroupsWithGeneration() ([]map[string]any, uint64, bool) {
	if s == nil {
		return []map[string]any{}, 0, false
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.reloadIfChangedLocked()
	return cloneProxyList(s.loadRaw()["proxy_groups"]), s.proxyGen, true
}

// proxyUpsertLocked 在写锁内执行 upsert（profile/group 共用）。
func (s *Store) proxyUpsertLocked(ctx context.Context, item map[string]any, createOnly bool, kind, fp string, meta ProxyWriteMeta, actor string) (ProxyUpdateResult, error) {
	if err := s.unavailableErrorLocked(); err != nil {
		return ProxyUpdateResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return ProxyUpdateResult{}, err
	}
	s.reloadIfChangedLocked()
	prevGen := s.proxyGen
	key := strings.TrimSpace(meta.IdempotencyKey)
	if key != "" {
		if rec, ok := s.proxyIdem[key]; ok {
			if rec.Actor == actor && rec.Fingerprint == fp {
				result := rec.Result
				result.Idempotent = true
				return result, nil
			}
			return ProxyUpdateResult{}, &IdempotencyConflictError{Key: key}
		}
	}
	if meta.ExpectedGeneration != nil && *meta.ExpectedGeneration != prevGen {
		return ProxyUpdateResult{}, &GenerationConflictError{Domain: "proxy", Expected: *meta.ExpectedGeneration, Current: prevGen}
	}
	raw := s.loadRaw()
	keyName := "proxy_profiles"
	if kind == "group" {
		keyName = "proxy_groups"
	}
	items := rawProxyList(raw[keyName])
	itemID := cleanString(item["id"])
	exists := false
	for _, existing := range items {
		if cleanString(existing["id"]) == itemID {
			exists = true
			break
		}
	}
	if createOnly && exists {
		return ProxyUpdateResult{}, &ProxyValidationError{Message: fmt.Sprintf("proxy %s already exists", kind)}
	}
	next := make([]any, 0, len(items)+1)
	var matchedExisting map[string]any
	for _, existing := range items {
		if cleanString(existing["id"]) == itemID {
			matchedExisting = existing
			resolved, resolveErr := preserveMaskedProxyItemCredentials(existing, item, kind)
			if resolveErr != nil {
				return ProxyUpdateResult{}, resolveErr
			}
			item = mergeProxyItem(existing, resolved)
			continue
		}
		next = append(next, existing)
	}
	if matchedExisting == nil {
		resolved, resolveErr := preserveMaskedProxyItemCredentials(nil, item, kind)
		if resolveErr != nil {
			return ProxyUpdateResult{}, resolveErr
		}
		item = resolved
	}
	next = append(next, item)
	nextData := cloneMap(raw)
	nextData[keyName] = next
	result, err := s.writeProxyFile(ctx, nextData, prevGen, kind, itemID)
	if err != nil {
		return ProxyUpdateResult{}, err
	}
	if key != "" {
		if s.proxyIdem == nil {
			s.proxyIdem = map[string]proxyIdemRecord{}
		}
		s.proxyIdem[key] = proxyIdemRecord{Actor: actor, Fingerprint: fp, Result: result}
		s.proxyIdemOrder = append(s.proxyIdemOrder, key)
		s.trimProxyIdem()
	}
	return result, nil
}

// proxyDeleteLocked 在写锁内执行 delete + 引用保护。
func (s *Store) proxyDeleteLocked(ctx context.Context, id, kind string, accounts []map[string]any, extraAccountGroups []map[string]any, meta ProxyWriteMeta, actor string) (ProxyUpdateResult, error) {
	if s == nil {
		return ProxyUpdateResult{}, errors.New("config: nil store cannot delete proxy")
	}
	if err := ctx.Err(); err != nil {
		return ProxyUpdateResult{}, err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.unavailableErrorLocked(); err != nil {
		return ProxyUpdateResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return ProxyUpdateResult{}, err
	}
	s.reloadIfChangedLocked()
	prevGen := s.proxyGen
	normalized := proxy.SlugID(proxy.StripPrefix(id, kind+":"))
	if normalized == "" {
		return ProxyUpdateResult{}, &ProxyValidationError{Message: fmt.Sprintf("proxy %s id is required", kind)}
	}
	key := strings.TrimSpace(meta.IdempotencyKey)
	var fp string
	if key != "" {
		fp = proxyFingerprint(actor, "delete_"+kind, map[string]any{"id": normalized})
		if rec, ok := s.proxyIdem[key]; ok {
			if rec.Actor == actor && rec.Fingerprint == fp {
				result := rec.Result
				result.Idempotent = true
				return result, nil
			}
			return ProxyUpdateResult{}, &IdempotencyConflictError{Key: key}
		}
	}
	if meta.ExpectedGeneration != nil && *meta.ExpectedGeneration != prevGen {
		return ProxyUpdateResult{}, &GenerationConflictError{Domain: "proxy", Expected: *meta.ExpectedGeneration, Current: prevGen}
	}
	checkRaw := s.loadRaw()
	if len(extraAccountGroups) > 0 {
		mergedRaw := cloneMap(checkRaw)
		if mergedRaw == nil {
			mergedRaw = map[string]any{}
		}
		groupsAny := make([]any, 0, len(extraAccountGroups))
		for _, g := range extraAccountGroups {
			if g != nil {
				groupsAny = append(groupsAny, g)
			}
		}
		mergedRaw["account_groups"] = groupsAny
		checkRaw = mergedRaw
	}
	if err := proxy.CheckDeleteReference(checkRaw, accounts, kind, normalized); err != nil {
		return ProxyUpdateResult{}, err
	}
	raw := s.loadRaw()
	keyName := "proxy_profiles"
	if kind == "group" {
		keyName = "proxy_groups"
	}
	items := rawProxyList(raw[keyName])
	found := false
	next := make([]any, 0, len(items))
	for _, existing := range items {
		if cleanString(existing["id"]) == normalized {
			found = true
			continue
		}
		next = append(next, existing)
	}
	if !found {
		return ProxyUpdateResult{}, &ProxyNotFoundError{Kind: kind, ID: normalized}
	}
	nextData := cloneMap(raw)
	nextData[keyName] = next
	result, err := s.writeProxyFile(ctx, nextData, prevGen, kind, normalized)
	if err != nil {
		return ProxyUpdateResult{}, err
	}
	result.Deleted = normalized
	if key != "" {
		if s.proxyIdem == nil {
			s.proxyIdem = map[string]proxyIdemRecord{}
		}
		s.proxyIdem[key] = proxyIdemRecord{Actor: actor, Fingerprint: fp, Result: result}
		s.proxyIdemOrder = append(s.proxyIdemOrder, key)
		s.trimProxyIdem()
	}
	return result, nil
}

// writeProxyFile 执行 proxy 域原子写（含 `.bak`）并 read-back/checksum 校验，
// 成功后提交内存 raw 与 proxyGen。主文件替换成功但 `.bak` 失败时返回 degraded
// 结果（BackupError 语义）。写失败（非 BackupError）与 read-back/checksum 失败
// 用写前快照恢复（独立有界 context，恢复失败则永久 fail-closed）；BackupError
// 后 read-back/checksum 失败**不得**用旧 snapshot 覆盖已提交 primary，保留现状并
// fail-closed。
func (s *Store) writeProxyFile(ctx context.Context, nextData map[string]any, prevGen uint64, kind, itemID string) (ProxyUpdateResult, error) {
	path := strings.TrimSpace(s.path)
	if path == "" {
		return ProxyUpdateResult{}, errors.New("config: proxy update requires a config.json path")
	}
	if err := ctx.Err(); err != nil {
		return ProxyUpdateResult{}, err
	}
	prevRaw := s.loadRaw()
	degraded := false
	err := s.writeConfigFile(ctx, path, nextData)
	if err != nil {
		var backupErr *jsonio.BackupError
		if errors.As(err, &backupErr) {
			degraded = true
		} else {
			restoreErr := s.restoreConfigFileLocked(path, prevRaw)
			return ProxyUpdateResult{}, fmt.Errorf("config: proxy write failed: %w (restore: %v)", err, restoreErr)
		}
	}
	failAfterCommit := func(message string, cause error) (ProxyUpdateResult, error) {
		if degraded {
			// BackupError 表示 primary 已经替换；此时不能再用旧 snapshot 覆盖
			// primary。无法 read-back/checksum 证明提交内容时保留现状并持久
			// fail-closed，等待人工/运维恢复，而不是伪造一次回滚成功。
			s.unavailableErr = fmt.Errorf("%s: %w", message, cause)
			return ProxyUpdateResult{}, &ConfigUnavailableError{Err: s.unavailableErr}
		}
		restoreErr := s.restoreConfigFileLocked(path, prevRaw)
		return ProxyUpdateResult{}, fmt.Errorf("%s: %w (restore: %v)", message, cause, restoreErr)
	}
	readback, readErr := readSettingsPrimary(path)
	if readErr != nil {
		return failAfterCommit("config: proxy read-back failed after write", readErr)
	}
	candChecksum, err := jsonio.Checksum(nextData)
	if err != nil {
		return failAfterCommit("config: proxy checksum encode", err)
	}
	readChecksum, err := jsonio.Checksum(readback)
	if err != nil {
		return failAfterCommit("config: proxy read-back checksum encode", err)
	}
	if candChecksum != readChecksum {
		return failAfterCommit("config: proxy read-back checksum mismatch: primary changed unexpectedly", errors.New("checksum mismatch"))
	}
	s.storeRaw(readback)
	s.proxyGen = prevGen + 1
	if info, err := os.Stat(path); err == nil {
		s.loadedMtimeNs = info.ModTime().UnixNano()
	}
	result := ProxyUpdateResult{
		Profiles:           rawProxyList(readback["proxy_profiles"]),
		Groups:             rawProxyList(readback["proxy_groups"]),
		Generation:         s.proxyGen,
		PreviousGeneration: prevGen,
		Degraded:           degraded,
	}
	if kind == "profile" {
		for _, p := range result.Profiles {
			if cleanString(p["id"]) == itemID {
				result.Profile = p
				break
			}
		}
	} else {
		for _, g := range result.Groups {
			if cleanString(g["id"]) == itemID {
				result.Group = g
				break
			}
		}
	}
	return result, nil
}

func (s *Store) trimProxyIdem() {
	if len(s.proxyIdem) <= proxyIdemMaxRecords {
		return
	}
	for len(s.proxyIdem) > proxyIdemMaxRecords && len(s.proxyIdemOrder) > 0 {
		oldest := s.proxyIdemOrder[0]
		s.proxyIdemOrder = s.proxyIdemOrder[1:]
		delete(s.proxyIdem, oldest)
	}
}

// proxyFingerprint 计算 proxy 写 idempotency 的 canonical fingerprint。
func proxyFingerprint(actor, op string, payload map[string]any) string {
	sum, err := jsonio.Checksum(map[string]any{"actor": actor, "op": op, "payload": payload})
	if err != nil {
		return fmt.Sprintf("%s:%s", actor, op)
	}
	return sum
}

// mergeProxyItem 以 Go 当前已知字段覆盖既有条目，同时保留 Python/运维侧尚未
// 迁移的未知字段。nodes 是 group 的完整写模型，故新 nodes 必须整键替换。
func mergeProxyItem(existing, normalized map[string]any) map[string]any {
	merged := cloneMap(existing)
	for key, value := range normalized {
		merged[key] = value
	}
	return merged
}

// preserveMaskedProxyItemCredentials 处理管理台编辑代理节点/分组时原样提交脱敏 `[REDACTED]@` URL 的 round-trip：
//   - 若与既有同 ID 条目（或组内同 ID / 同掩码节点）的脱敏结果一致，保留磁盘原始未脱敏凭据 URL；
//   - 若新建条目或修改了宿主机/端口却仍携带 `[REDACTED]@`，返回 400 ProxyValidationError 要求提供完整凭据。
func preserveMaskedProxyItemCredentials(existing, incoming map[string]any, kind string) (map[string]any, error) {
	cloned := cloneMap(incoming)
	if kind == "profile" {
		rawURL := cleanString(cloned["proxy"])
		if strings.Contains(rawURL, "[REDACTED]@") {
			if existing != nil {
				prevURL := cleanString(existing["proxy"])
				if proxy.MaskProxyCredentials(prevURL) == rawURL {
					cloned["proxy"] = prevURL
					return cloned, nil
				}
			}
			return nil, &ProxyValidationError{Message: "代理地址包含脱敏凭据，必须提供完整新代理地址"}
		}
		return cloned, nil
	}

	rawNodes := rawProxyList(cloned["nodes"])
	if len(rawNodes) == 0 {
		return cloned, nil
	}
	var prevNodes []map[string]any
	if existing != nil {
		prevNodes = rawProxyList(existing["nodes"])
	}
	nextNodes := make([]any, 0, len(rawNodes))
	for _, node := range rawNodes {
		nodeCopy := cloneMap(node)
		nodeURL := cleanString(nodeCopy["url"])
		if strings.Contains(nodeURL, "[REDACTED]@") {
			nodeID := cleanString(nodeCopy["id"])
			restored := ""
			for _, prev := range prevNodes {
				prevURL := cleanString(prev["url"])
				if cleanString(prev["id"]) == nodeID && proxy.MaskProxyCredentials(prevURL) == nodeURL {
					restored = prevURL
					break
				}
			}
			if restored == "" {
				for _, prev := range prevNodes {
					prevURL := cleanString(prev["url"])
					if proxy.MaskProxyCredentials(prevURL) == nodeURL {
						restored = prevURL
						break
					}
				}
			}
			if restored == "" {
				return nil, &ProxyValidationError{Message: "代理节点地址包含脱敏凭据，必须提供完整新代理地址"}
			}
			nodeCopy["url"] = restored
		}
		nextNodes = append(nextNodes, nodeCopy)
	}
	cloned["nodes"] = nextNodes
	return cloned, nil
}

// rawProxyList 把 raw config 的 list 值归一化为 map 列表。
func rawProxyList(value any) []map[string]any {
	items, ok := value.([]any)
	if !ok {
		return nil
	}
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if object, ok := item.(map[string]any); ok && object != nil {
			out = append(out, object)
		}
	}
	return out
}

// cloneProxyList 将 raw config 的 list 值归一化并深拷贝为非 nil 不可变切片，
// 保证返回副本与内部 raw 快照完全隔离。
func cloneProxyList(value any) []map[string]any {
	items := rawProxyList(value)
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if cloned := cloneMap(item); cloned != nil {
			out = append(out, cloned)
		}
	}
	return out
}

// cleanString 归一化 map 中的字符串字段。
func cleanString(value any) string {
	return strings.TrimSpace(asString(value))
}
