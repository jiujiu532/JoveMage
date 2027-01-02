package config

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/jiujiu532/jovemage/internal/jsonio"
)

// 本文件实现 Settings 写核心：raw-safe Update（白名单过滤、legacy promotion、
// 保留三渠道一层深合并与已删四渠道显式拒绝、flat→namespace 同步、masked secret 保留、
// 分节归一化、进程内单调 generation/expected_generation、idempotency、
// 原子写 + read-back/checksum 与 BackupError degraded 语义）。

const (
	// SecretSentinel 与 Python _SECRET_SENTINEL 一致：脱敏回传值，不得当真值写回。
	SecretSentinel = "********"

	ApplyModeHot             = "hot"
	ApplyModeRestartRequired = "restart_required"
	ApplyModeRolledBack      = "rolled_back"
	ApplyModeDegraded        = "degraded"

	settingsIdemMaxRecords = 256
)

// SettingsUpdateRequest 是 C1 Settings 写 DTO（HTTP 层也会用它承载兼容旧 Vue 的
// flat POST：没有 patch 包装时把白名单字段视为 patch）。expected_generation 与
// idempotency_key 只作为控制元信息，绝不写入 config.json。
type SettingsUpdateRequest struct {
	Patch              map[string]any                            `json:"patch,omitempty"`
	ExpectedGeneration *uint64                                   `json:"expected_generation,omitempty"`
	IdempotencyKey     string                                    `json:"idempotency_key,omitempty"`
	BeforeCommit       func(prevRaw, nextRaw map[string]any) error `json:"-"`
}

// SettingsUpdateResult 是一次 Settings 写的结果投影。
type SettingsUpdateResult struct {
	Config             map[string]any `json:"config"`
	Generation         uint64         `json:"generation"`
	PreviousGeneration uint64         `json:"previous_generation"`
	ApplyMode          string         `json:"apply_mode"` // hot|restart_required|rolled_back|degraded
	Idempotent         bool           `json:"idempotent"`
	Degraded           bool           `json:"degraded"`
}

// GenerationConflictError 表示 expected_generation 与当前 generation 不匹配。
type GenerationConflictError struct {
	Domain   string
	Expected uint64
	Current  uint64
}

func (e *GenerationConflictError) Error() string {
	return fmt.Sprintf("settings generation conflict: expected %d, current %d", e.Expected, e.Current)
}

// IdempotencyConflictError 表示同一 idempotency_key 已用于不同的 patch。
type IdempotencyConflictError struct {
	Key string
}

func (e *IdempotencyConflictError) Error() string {
	return fmt.Sprintf("settings idempotency conflict: key %q was already used with a different patch", e.Key)
}

// SettingsValidationError 表示业务校验失败（对应 Python ValueError → 400）。
type SettingsValidationError struct {
	Message string
}

func (e *SettingsValidationError) Error() string { return e.Message }

// settingsIdemRecord 记录 idempotency_key 的绑定信息。
type settingsIdemRecord struct {
	Actor       string
	Fingerprint string
	Result      SettingsUpdateResult
}

// retainedChannelIDs 是首版唯一保留的三个渠道 ID（R12、R13）。
var retainedChannelIDs = map[string]struct{}{
	"chatgpt": {},
	"vivify":  {},
	"igly":    {},
}

// deletedChannelIDs 是彻底删除、禁止写入配置或投影默认块的四个旧渠道 ID（R11）。
var deletedChannelIDs = map[string]struct{}{
	"firefly":   {},
	"gptimage2": {},
	"elss":      {},
	"tokshub":   {},
}

// settingsUpdateKeys 定义允许通过 Settings Update 更新的顶层配置键白名单。
var settingsUpdateKeys = map[string]struct{}{
	"proxy": {}, "fallback_proxy": {}, "proxy_runtime": {}, "base_url": {},
	"refresh_account_interval_minute": {}, "image_retention_days": {}, "log_retention_days": {},
	"image_poll_timeout_secs": {}, "image_stream_timeout_secs": {},
	"image_poll_interval_secs": {}, "image_poll_initial_wait_secs": {},
	"image_model_name": {}, "default_upstream_model_name": {},
	"image_codex_model": {}, "image_codex_image_model": {},
	"image_codex_timeout_secs": {}, "image_account_daily_limit": {},
	"image_account_concurrency": {}, "image_parallel_generation": {},
	"image_remove_conversation_after_result": {}, "image_error_friendly_enabled": {},
	"image_error_messages": {}, "image_settle_enabled": {}, "image_check_before_hit_enabled": {},
	"image_settle_secs": {}, "image_timeout_retry_secs": {},
	"auto_remove_invalid_accounts": {}, "auto_remove_rate_limited_accounts": {},
	"unreachable_threshold": {}, "image_upscale_enabled": {}, "image_upscale_engine": {},
	"channels": {}, "log_levels": {}, "global_system_prompt": {},
	"sensitive_words": {}, "ai_review": {}, "image_generation": {},
	"quota_limits": {}, "runtime_capacity": {}, "image_storage": {}, "backup": {},
	"chat_completion_cache": {}, "third_party_apps": {},
	"vivify_enabled": {}, "vivify_poll_interval_sec": {}, "vivify_gen_timeout_sec": {},
	"vivify_retry_max_attempts": {}, "vivify_default_model": {}, "vivify_base_url": {},
	"vivify_credits_ttl_minutes": {},
}

// ValidateSettingsPatchChannels 导出给 HTTP 层前置校验已删四渠道与非法 channels 命名空间，
// 避免复合写（如仅含已删渠道键 + IP 策略键）绕过渠道拒绝校验。
func ValidateSettingsPatchChannels(patch map[string]any) error {
	return validateSettingsPatchChannels(patch)
}

// validateSettingsPatchChannels 显式拒绝向已删除的四个渠道（firefly/gptimage2/elss/tokshub）
// 或未知渠道写入配置，仅允许保留渠道 chatgpt、vivify、igly。
func validateSettingsPatchChannels(patch map[string]any) error {
	if len(patch) == 0 {
		return nil
	}
	for rawKey := range patch {
		lowerKey := strings.ToLower(strings.TrimSpace(rawKey))
		for deleted := range deletedChannelIDs {
			if lowerKey == deleted || strings.HasPrefix(lowerKey, deleted+"_") {
				return &SettingsValidationError{
					Message: fmt.Sprintf("渠道 %q 已移除，不支持写入配置项 %q", deleted, rawKey),
				}
			}
		}
	}
	rawChannels, hasChannels := patch["channels"]
	if !hasChannels {
		return nil
	}
	channelsMap, ok := rawChannels.(map[string]any)
	if !ok || channelsMap == nil {
		return &SettingsValidationError{Message: "channels 配置必须是 JSON 对象"}
	}
	for rawCID, sectionValue := range channelsMap {
		cid := strings.ToLower(strings.TrimSpace(rawCID))
		if _, deleted := deletedChannelIDs[cid]; deleted {
			return &SettingsValidationError{
				Message: fmt.Sprintf("渠道 %q 已移除，拒绝写入渠道配置", cid),
			}
		}
		if _, retained := retainedChannelIDs[cid]; !retained {
			return &SettingsValidationError{
				Message: fmt.Sprintf("不支持的渠道 %q：仅允许配置 chatgpt、vivify、igly", rawCID),
			}
		}
		if sectionValue == nil || mapOf(sectionValue) == nil {
			return &SettingsValidationError{
				Message: fmt.Sprintf("channels.%s 配置必须是 JSON 对象", cid),
			}
		}
	}
	return nil
}

// stripDeletedChannelEntries 从投影字典中剔除四个已删除渠道的命名空间与平铺键。
func stripDeletedChannelEntries(target map[string]any) {
	if target == nil {
		return
	}
	if channels := mapOf(target["channels"]); channels != nil {
		for deleted := range deletedChannelIDs {
			delete(channels, deleted)
		}
	}
	for key := range target {
		lower := strings.ToLower(strings.TrimSpace(key))
		for deleted := range deletedChannelIDs {
			if lower == deleted || strings.HasPrefix(lower, deleted+"_") {
				delete(target, key)
				break
			}
		}
	}
}

// SettingsUpdateKeys 返回 Settings 白名单键集合（用于 handler 空 patch 预检与测试）。
func SettingsUpdateKeys() map[string]struct{} {
	out := make(map[string]struct{}, len(settingsUpdateKeys))
	for key := range settingsUpdateKeys {
		out[key] = struct{}{}
	}
	return out
}

// FilterSettingsPatch 只保留白名单内的键，未知键忽略（与 Python 行为一致）。
func FilterSettingsPatch(patch map[string]any) map[string]any {
	if patch == nil {
		return map[string]any{}
	}
	out := make(map[string]any, len(patch))
	for key, value := range patch {
		if _, ok := settingsUpdateKeys[key]; ok {
			out[key] = value
		}
	}
	return out
}

// SettingsGeneration 返回当前 settings generation（供空 patch/错误响应展示）。
func (s *Store) SettingsGeneration() uint64 {
	if s == nil {
		return 0
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.settingsGen
}

// Update 执行一次 Settings 写：在 writeMu 内 reload 最新 raw → 白名单 →
// generation/idempotency 检查 → 候选 merge/normalize → 原子写 + read-back →
// 提交内存 raw/generation。返回 SettingsUpdateResult 供 HTTP 层投影。
//
// owner gate 由调用方（internal/httpapi）在调用前通过 control.Manager.WithWrite
// 施加；本方法本身不做 owner 判断，空 patch 也不会写盘。
func (s *Store) Update(ctx context.Context, req SettingsUpdateRequest, actor string) (SettingsUpdateResult, error) {
	if s == nil {
		return SettingsUpdateResult{}, errors.New("config: nil store cannot update settings")
	}
	if err := ctx.Err(); err != nil {
		return SettingsUpdateResult{}, err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.updateLocked(ctx, req, actor)
}

func (s *Store) updateLocked(ctx context.Context, req SettingsUpdateRequest, actor string) (SettingsUpdateResult, error) {
	if err := s.unavailableErrorLocked(); err != nil {
		return SettingsUpdateResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return SettingsUpdateResult{}, err
	}
	s.reloadIfChangedLocked()
	prevGen := s.settingsGen
	patch := FilterSettingsPatch(req.Patch)
	key := strings.TrimSpace(req.IdempotencyKey)

	if key != "" {
		fp := settingsFingerprint(actor, patch)
		if rec, ok := s.idempotency[key]; ok {
			if rec.Actor == actor && rec.Fingerprint == fp {
				result := rec.Result
				result.Idempotent = true
				return result, nil
			}
			return SettingsUpdateResult{}, &IdempotencyConflictError{Key: key}
		}
	}
	if req.ExpectedGeneration != nil && *req.ExpectedGeneration != prevGen {
		return SettingsUpdateResult{}, &GenerationConflictError{Domain: "settings", Expected: *req.ExpectedGeneration, Current: prevGen}
	}
	if err := validateSettingsPatchChannels(req.Patch); err != nil {
		return SettingsUpdateResult{}, err
	}
	if len(patch) == 0 {
		return SettingsUpdateResult{
			Config:             s.publicLocked(),
			Generation:         prevGen,
			PreviousGeneration: prevGen,
			ApplyMode:          ApplyModeHot,
		}, nil
	}
	prevRaw := s.loadRaw()
	nextData, err := s.mergeSettingsPatch(prevRaw, patch)
	if err != nil {
		return SettingsUpdateResult{}, err
	}
	if req.BeforeCommit != nil {
		if err := req.BeforeCommit(cloneMap(prevRaw), cloneMap(nextData)); err != nil {
			return SettingsUpdateResult{}, err
		}
	}
	result, err := s.writeSettings(ctx, nextData, prevGen, patch)
	if err != nil {
		return SettingsUpdateResult{}, err
	}
	if key != "" {
		if s.idempotency == nil {
			s.idempotency = map[string]settingsIdemRecord{}
		}
		s.idempotency[key] = settingsIdemRecord{Actor: actor, Fingerprint: settingsFingerprint(actor, patch), Result: result}
		s.idemOrder = append(s.idemOrder, key)
		if len(s.idempotency) > settingsIdemMaxRecords {
			for len(s.idempotency) > settingsIdemMaxRecords && len(s.idemOrder) > 0 {
				oldest := s.idemOrder[0]
				s.idemOrder = s.idemOrder[1:]
				delete(s.idempotency, oldest)
			}
		}
	}
	return result, nil
}

// reloadIfChangedLocked 在写锁内按 mtime 重读 config.json（外部改盘/重启恢复后
// 的 latest raw）。主文件缺失或损坏时保留当前内存 raw（fail-safe）。
func (s *Store) reloadIfChangedLocked() {
	path := strings.TrimSpace(s.path)
	if path == "" {
		return
	}
	info, err := os.Stat(path)
	if err != nil {
		return
	}
	mtime := info.ModTime().UnixNano()
	if mtime == s.loadedMtimeNs {
		return
	}
	raw, readErr := readSettingsPrimary(path)
	if readErr != nil {
		return
	}
	s.storeRaw(promoteLegacySettings(raw))
	s.loadedMtimeNs = mtime
}

// mergeSettingsPatch 合并候选 raw：
// 渠道合法性校验 → legacy promotion → flat 整键替换 → channels 一层深合并 →
// masked secret 保留 → 分节归一化（含校验）→ flat→namespace 同步/迁移 → legacy basic 重建。
func (s *Store) mergeSettingsPatch(current, patch map[string]any) (map[string]any, error) {
	if err := validateSettingsPatchChannels(patch); err != nil {
		return nil, err
	}
	nextData := promoteLegacySettings(cloneMap(current))
	incoming := promoteLegacySettings(cloneMap(patch))
	incomingChannels := mapOf(incoming["channels"])
	delete(incoming, "channels")
	for key, value := range incoming {
		nextData[key] = value
	}
	if incomingChannels != nil {
		mergedChannels := map[string]any{}
		if existing := mapOf(nextData["channels"]); existing != nil {
			mergedChannels = cloneMap(existing)
		}
		if mergedChannels == nil {
			mergedChannels = map[string]any{}
		}
		for cid, sectionValue := range incomingChannels {
			key := strings.ToLower(strings.TrimSpace(asString(cid)))
			if key == "" {
				continue
			}
			section := mapOf(sectionValue)
			if section == nil {
				continue
			}
			base := map[string]any{}
			if existing := mapOf(mergedChannels[key]); existing != nil {
				base = cloneMap(existing)
			}
			for k, v := range section {
				base[k] = v
			}
			mergedChannels[key] = base
		}
		nextData["channels"] = mergedChannels
	}
	nextData = promoteLegacySettings(nextData)
	preserveMaskedSecrets(current, nextData)
	preserveMaskedProxies(current, nextData)
	if err := normalizeSettingsSections(current, nextData); err != nil {
		return nil, err
	}
	if err := normalizeAndSyncChatGPTSettings(nextData, patch); err != nil {
		return nil, err
	}
	syncFlatIntoNamespace(nextData, patch)
	nextData, _ = migrateFlatToNamespace(nextData)
	nextData["basic"] = legacyBasicFromSettings(nextData)
	delete(nextData, "backup_state")
	return nextData, nil
}

// writeSettings 执行原子写（含 `.bak`）并 read-back/checksum 校验，成功后提交
// 内存 raw 与 generation。主文件替换成功但 `.bak` 失败时返回 degraded 结果
// （BackupError 语义），不伪装为完全成功。
//
// 写失败（非 BackupError）与 read-back/checksum 失败用写前快照（prevRaw）恢复主文件，
// 避免「磁盘新、内存旧」的偏离；恢复使用独立的有界 context（请求取消不打断恢复），
// 恢复失败则 Store 永久 fail-closed。BackupError 表示 primary 已提交，此时 read-back/
// checksum 失败**不得**再用旧 snapshot 覆盖 primary：保留已提交 primary 并 fail-closed，
// 等待人工/运维恢复，而不是伪造一次回滚成功。
func (s *Store) writeSettings(ctx context.Context, nextData map[string]any, prevGen uint64, patch map[string]any) (SettingsUpdateResult, error) {
	path := strings.TrimSpace(s.path)
	if path == "" {
		return SettingsUpdateResult{}, errors.New("config: settings update requires a config.json path")
	}
	if err := ctx.Err(); err != nil {
		return SettingsUpdateResult{}, err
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
			return SettingsUpdateResult{}, fmt.Errorf("config: settings write failed: %w (restore: %v)", err, restoreErr)
		}
	}
	failAfterCommit := func(message string, cause error) (SettingsUpdateResult, error) {
		if degraded {
			// BackupError 表示 primary 已经替换；此时不能再用旧 snapshot 覆盖
			// primary。无法 read-back/checksum 证明提交内容时保留现状并持久
			// fail-closed，等待人工/运维恢复，而不是伪造一次回滚成功。
			s.unavailableErr = fmt.Errorf("%s: %w", message, cause)
			return SettingsUpdateResult{}, &ConfigUnavailableError{Err: s.unavailableErr}
		}
		restoreErr := s.restoreConfigFileLocked(path, prevRaw)
		return SettingsUpdateResult{}, fmt.Errorf("%s: %w (restore: %v)", message, cause, restoreErr)
	}
	readback, readErr := readSettingsPrimary(path)
	if readErr != nil {
		return failAfterCommit("config: settings read-back failed after write", readErr)
	}
	candChecksum, err := jsonio.Checksum(nextData)
	if err != nil {
		return failAfterCommit("config: settings checksum encode", err)
	}
	readChecksum, err := jsonio.Checksum(readback)
	if err != nil {
		return failAfterCommit("config: settings read-back checksum encode", err)
	}
	if candChecksum != readChecksum {
		return failAfterCommit("config: settings read-back checksum mismatch: primary changed unexpectedly", errors.New("checksum mismatch"))
	}
	s.storeRaw(readback)
	s.settingsGen = prevGen + 1
	if info, err := os.Stat(path); err == nil {
		s.loadedMtimeNs = info.ModTime().UnixNano()
	}
	applyMode := settingsApplyMode(patch)
	if degraded {
		applyMode = ApplyModeDegraded
	}
	return SettingsUpdateResult{
		Config:             s.publicLocked(),
		Generation:         s.settingsGen,
		PreviousGeneration: prevGen,
		ApplyMode:          applyMode,
		Degraded:           degraded,
	}, nil
}

// settingsFingerprint 计算 idempotency 绑定的 canonical fingerprint：
// actor + whitelist-filtered patch。同 key 同 actor 同 patch 才可幂等重放。
func settingsFingerprint(actor string, patch map[string]any) string {
	payload := map[string]any{"actor": actor, "patch": patch}
	sum, err := jsonio.Checksum(payload)
	if err != nil {
		return fmt.Sprintf("actor:%s", actor)
	}
	return sum
}

// readSettingsPrimary 只读主文件（不做 `.bak` 兜底），用于 reload 与 read-back。
func readSettingsPrimary(path string) (map[string]any, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := jsonio.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	if out == nil {
		out = map[string]any{}
	}
	return out, nil
}

// settingsApplyMode 按 patch 是否涉及需要重启 daemon/scheduler 的字段分类。
// Go 端 C1 只刷新本地 effective view；涉及 daemon 的字段如实标记 restart_required，
// 不伪造已热生效。
func settingsApplyMode(patch map[string]any) string {
	for key := range patch {
		if _, ok := restartRequiredSettingsKeys[key]; ok {
			return ApplyModeRestartRequired
		}
	}
	return ApplyModeHot
}

// restartRequiredSettingsKeys 是需要重启后台调度任务才生效的字段。
var restartRequiredSettingsKeys = map[string]struct{}{
	"image_retention_days":              {},
	"log_retention_days":                {},
	"refresh_account_interval_minute":   {},
	"auto_remove_invalid_accounts":      {},
	"auto_remove_rate_limited_accounts": {},
	"proxy_runtime":                     {},
	"backup":                            {},
}

// isBusinessSettingsKey 报告顶层键是否属于逻辑备份与原地恢复允许迁移的业务配置白名单
// （覆盖 settingsUpdateKeys 以及代理池配置 proxy_profiles / proxy_groups，严禁包含实例身份、
// 管理员密码哈希、数据库连接配置或网络监听地址）。
func isBusinessSettingsKey(key string) bool {
	if _, ok := settingsUpdateKeys[key]; ok {
		return true
	}
	return key == "proxy_profiles" || key == "proxy_groups"
}

// BusinessSettingsKeys 返回逻辑备份白名单允许导出的顶层业务配置键集合副本。
func BusinessSettingsKeys() map[string]struct{} {
	out := SettingsUpdateKeys()
	out["proxy_profiles"] = struct{}{}
	out["proxy_groups"] = struct{}{}
	return out
}

// ExtractBusinessSettings 从原始配置字典中按白名单提取可跨实例/跨库迁移的业务配置，
// 剔除安装元数据、管理员口令、数据库连接串与已删除渠道。
func ExtractBusinessSettings(raw map[string]any) map[string]any {
	out := map[string]any{}
	if len(raw) == 0 {
		return out
	}
	promoted := promoteLegacySettings(cloneMap(raw))
	stripDeletedChannelEntries(promoted)
	for key, value := range promoted {
		if !isBusinessSettingsKey(key) {
			continue
		}
		out[key] = cloneBusinessValue(value)
	}
	return out
}

// ExportBusinessSettings 在写锁一致性快照下导出当前允许备份的业务配置白名单子集。
func (s *Store) ExportBusinessSettings() map[string]any {
	if s == nil {
		return map[string]any{}
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.reloadIfChangedLocked()
	return ExtractBusinessSettings(s.loadRaw())
}

// ApplyBusinessSettingsPatch 在 Q4/Q5 备份恢复或失败回滚时原子替换全部白名单业务配置：
//   - 严格保留目标实例的 instance_id、install_state、admin_password_hash、storage、listen/host/port 等部署标识；
//   - 完整回退至传入 settings 的白名单业务配置（原配置中多出但备份不存在的白名单键会被清除）；
//   - 显式拒绝旧版禁止字段及已删除四渠道；
//   - 经原子落盘与 read-back 校验成功后同步推进 settingsGen/proxyGen 并清空旧幂等缓存。
func (s *Store) ApplyBusinessSettingsPatch(ctx context.Context, settings map[string]any) error {
	if s == nil {
		return errors.New("config: nil store cannot apply business settings")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if legacy := detectLegacyConfigKeys(settings); len(legacy) > 0 {
		return &LegacyConfigError{Keys: legacy}
	}
	if err := validateSettingsPatchChannels(settings); err != nil {
		return err
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	if err := s.unavailableErrorLocked(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	path := strings.TrimSpace(s.path)
	if path == "" {
		return errors.New("config: apply business settings requires a config.json path")
	}
	s.reloadIfChangedLocked()
	prevRaw := s.loadRaw()

	// 从当前配置复制，仅保留非白名单部署/身份字段，清除所有白名单业务键后再回填目标业务配置。
	nextData := cloneMap(prevRaw)
	if nextData == nil {
		nextData = map[string]any{}
	}
	for key := range nextData {
		if isBusinessSettingsKey(key) || key == "basic" || key == "backup_state" {
			delete(nextData, key)
		}
	}

	filtered := ExtractBusinessSettings(settings)
	for key, value := range filtered {
		nextData[key] = value
	}
	if _, hasLogLevels := nextData["log_levels"]; !hasLogLevels {
		nextData["log_levels"] = []string{"info", "warning", "error"}
	}
	if err := normalizeSettingsSections(nil, nextData); err != nil {
		return err
	}
	if err := normalizeAndSyncChatGPTSettings(nextData, filtered); err != nil {
		return err
	}
	syncFlatIntoNamespace(nextData, filtered)
	nextData, _ = migrateFlatToNamespace(nextData)
	stripDeletedChannelEntries(nextData)
	nextData["basic"] = legacyBasicFromSettings(nextData)
	delete(nextData, "backup_state")

	// 双重守卫：确保实例部署标识、数据库配置与管理员密码哈希与恢复前逐键一致。
	for _, protectedKey := range []string{
		InstanceIDKey,
		InstallStateKey,
		StorageConfigKey,
		AdminPasswordHashKey,
		"auth-key",
		"listen",
		"host",
		"port",
	} {
		if v, existed := prevRaw[protectedKey]; existed {
			nextData[protectedKey] = cloneBusinessValue(v)
		} else {
			delete(nextData, protectedKey)
		}
	}

	degraded := false
	if err := s.writeConfigFile(ctx, path, nextData); err != nil {
		var backupErr *jsonio.BackupError
		if errors.As(err, &backupErr) {
			degraded = true
		} else {
			restoreErr := s.restoreConfigFileLocked(path, prevRaw)
			return fmt.Errorf("config: apply business settings failed: %w (restore: %v)", err, restoreErr)
		}
	}

	readback, readErr := readSettingsPrimary(path)
	if readErr != nil {
		if degraded {
			s.unavailableErr = fmt.Errorf("config: apply business settings read-back failed: %w", readErr)
			return &ConfigUnavailableError{Err: s.unavailableErr}
		}
		restoreErr := s.restoreConfigFileLocked(path, prevRaw)
		return fmt.Errorf("config: apply business settings read-back failed: %w (restore: %v)", readErr, restoreErr)
	}
	candSum, err := jsonio.Checksum(nextData)
	if err != nil {
		return err
	}
	readSum, err := jsonio.Checksum(readback)
	if err != nil {
		return err
	}
	if candSum != readSum {
		if degraded {
			s.unavailableErr = errors.New("config: apply business settings checksum mismatch")
			return &ConfigUnavailableError{Err: s.unavailableErr}
		}
		restoreErr := s.restoreConfigFileLocked(path, prevRaw)
		return fmt.Errorf("config: apply business settings checksum mismatch (restore: %v)", restoreErr)
	}

	s.storeRaw(readback)
	s.settingsGen++
	s.proxyGen++
	s.idempotency = nil
	s.idemOrder = nil
	s.proxyIdem = nil
	s.proxyIdemOrder = nil
	if info, statErr := os.Stat(path); statErr == nil {
		s.loadedMtimeNs = info.ModTime().UnixNano()
	}
	return nil
}

func cloneBusinessValue(v any) any {
	if v == nil {
		return nil
	}
	return cloneMap(map[string]any{"v": v})["v"]
}
