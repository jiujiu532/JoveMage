package config

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/jiujiu532/jovemage/internal/jsonio"
)

// 本文件实现 Phase C1 Settings 写核心：raw-safe Update（白名单过滤、legacy
// promotion、channels 一层深合并、turnstile 仅 solver_urls、flat→namespace 同步、
// masked secret 保留、分节归一化、generation/expected_generation、idempotency、
// 原子写 + read-back/checksum 与 BackupError degraded 语义）。
//
// owner gate（active+go 且 flag 开启）由 internal/httpapi 在调用 Update 前通过
// control.Manager.WithWrite 统一施加；本包不依赖 control，保持低层可测试。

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
	Patch              map[string]any `json:"patch,omitempty"`
	ExpectedGeneration *uint64        `json:"expected_generation,omitempty"`
	IdempotencyKey     string         `json:"idempotency_key,omitempty"`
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

// settingsUpdateKeys 与 Python api/system.py SETTINGS_UPDATE_KEYS 一致。
var settingsUpdateKeys = map[string]struct{}{
	"proxy": {}, "fallback_proxy": {}, "proxy_runtime": {}, "base_url": {},
	"refresh_account_interval_minute": {}, "image_retention_days": {}, "log_retention_days": {},
	"image_poll_timeout_secs": {}, "image_stream_timeout_secs": {},
	"image_poll_interval_secs": {}, "image_poll_initial_wait_secs": {},
	"image_account_concurrency": {}, "image_parallel_generation": {},
	"image_remove_conversation_after_result": {}, "image_error_friendly_enabled": {},
	"image_error_messages": {}, "image_settle_enabled": {}, "image_check_before_hit_enabled": {},
	"image_settle_secs": {}, "image_timeout_retry_secs": {},
	"auto_remove_invalid_accounts": {}, "auto_remove_rate_limited_accounts": {},
	"unreachable_threshold": {}, "image_upscale_enabled": {}, "image_upscale_engine": {},
	"channels": {}, "turnstile": {}, "log_levels": {}, "global_system_prompt": {},
	"sensitive_words": {}, "ai_review": {}, "public_display": {}, "image_generation": {},
	"quota_limits": {}, "runtime_capacity": {}, "image_storage": {}, "backup": {},
	"chat_completion_cache": {}, "third_party_apps": {}, "domain_ban_rules": {},
	"firefly_enabled": {}, "firefly_poll_interval_sec": {}, "firefly_gen_timeout_sec": {},
	"firefly_retry_max_attempts": {}, "firefly_refresh_interval_hours": {},
	"firefly_default_model": {}, "firefly_video_enabled": {},
	"firefly_video_poll_interval_sec": {}, "firefly_video_timeout_sec": {},
	"firefly_video_default_model": {},
	"vivify_enabled":              {}, "vivify_poll_interval_sec": {}, "vivify_gen_timeout_sec": {},
	"vivify_retry_max_attempts": {}, "vivify_default_model": {}, "vivify_base_url": {},
	"vivify_credits_ttl_minutes": {},
	"gptimage2_enabled":          {}, "gptimage2_poll_interval_sec": {}, "gptimage2_gen_timeout_sec": {},
	"gptimage2_retry_max_attempts": {}, "gptimage2_base_url": {}, "gptimage2_credits_ttl_minutes": {},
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
	if len(patch) == 0 {
		return SettingsUpdateResult{
			Config:             s.publicLocked(),
			Generation:         prevGen,
			PreviousGeneration: prevGen,
			ApplyMode:          ApplyModeHot,
		}, nil
	}
	// C6-P1：空 patch / 幂等重放 / expected_generation 冲突已提前返回；即将真实写
	// config.json 前必须过 fencing 校验（外部改写/stale checksum 拒绝）。
	if err := s.checkConfigFencingLocked(); err != nil {
		return SettingsUpdateResult{}, err
	}
	nextData, err := s.mergeSettingsPatch(s.loadRaw(), patch)
	if err != nil {
		return SettingsUpdateResult{}, err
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

// mergeSettingsPatch 按 Python ConfigStore.update() 语义合并候选 raw：
// legacy promotion → flat 整键替换 → channels 一层深合并 → turnstile 仅
// solver_urls → masked secret 保留 → 分节归一化（含校验）→ flat→namespace
// 同步/迁移 → legacy basic 重建。
func (s *Store) mergeSettingsPatch(current, patch map[string]any) (map[string]any, error) {
	nextData := promoteLegacySettings(cloneMap(current))
	incoming := promoteLegacySettings(cloneMap(patch))
	incomingChannels := mapOf(incoming["channels"])
	incomingTurnstile := mapOf(incoming["turnstile"])
	delete(incoming, "channels")
	delete(incoming, "turnstile")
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
	if incomingTurnstile != nil {
		mergedTurnstile := map[string]any{}
		if existing := mapOf(nextData["turnstile"]); existing != nil {
			mergedTurnstile = cloneMap(existing)
		}
		if mergedTurnstile == nil {
			mergedTurnstile = map[string]any{}
		}
		if urls, ok := incomingTurnstile["solver_urls"]; ok {
			mergedTurnstile["solver_urls"] = normalizeSolverURLs(urls)
		}
		nextData["turnstile"] = mergedTurnstile
	}
	nextData = promoteLegacySettings(nextData)
	preserveMaskedSecrets(current, nextData)
	preserveMaskedProxies(current, nextData)
	if err := normalizeSettingsSections(current, nextData); err != nil {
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
	s.configChecksum = readChecksum
	// C6-P1：config.json 已原子提交并 read-back/checksum 验证通过，原子提交 fencing
	// sidecar。sidecar 失败是持久 fail-closed：无法证明 fencing 状态，后续写全部拒绝。
	if err := s.persistConfigFencingLocked(); err != nil {
		return SettingsUpdateResult{}, s.fencingPersistFailLocked(err)
	}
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

// restartRequiredSettingsKeys 是需要重启后台 daemon/scheduler 才生效的字段。
var restartRequiredSettingsKeys = map[string]struct{}{
	"firefly_enabled":                   {},
	"firefly_video_enabled":             {},
	"image_retention_days":              {},
	"log_retention_days":                {},
	"refresh_account_interval_minute":   {},
	"auto_remove_invalid_accounts":      {},
	"auto_remove_rate_limited_accounts": {},
	"proxy_runtime":                     {},
	"backup":                            {},
}
