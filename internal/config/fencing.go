package config

// 本文件实现 Phase C6-P1 的最小 fencing 切片：为共享 config.json 资源的
// Settings/Proxy/Account Groups 写路径提供单一持久化 generation/checksum
// fencing sidecar（<config.json>.generation.json）。
//
// 契约：
//   - 同一 config resource 共用单一 sidecar：settings/proxy 各自独立 generation
//     计数，但都从同一个 marker 恢复/推进；account groups 写只刷新共享 checksum
//     （其 generation 由 accounts 域仓库持有）。
//   - 写前校验外部改写/stale checksum：存在基线时，当前 config.json 内容的规范
//     checksum 必须等于 sidecar 记录的 checksum，否则拒绝写（fail-closed），
//     避免覆盖 Go 未观察到的外部（Python/运维）改动。
//   - 写后原子提交 metadata：config.json 原子写 + read-back/checksum 验证通过后，
//     sidecar 以同目录 temp + rename 原子提交新 generation 与 checksum；提交失败
//     使 Store 永久 unavailable（无法证明 fencing 状态）。
//   - 重启恢复 generation：Load 时读 sidecar 恢复 settings/proxy generation；
//     缺失 = 首写（gen 0，无基线）；损坏/不可读/校验和不匹配 = fail-closed。
//   - 不泄漏路径/secret：sidecar 只含 schema/generation/checksum，权限 0600；
//     错误不包含原始路径或配置内容。
//   - 保持 Python owner / Go flag off：sidecar 仅在真实 Go 写提交后创建；默认
//     owner inactive/python + flag off 下不产生任何新文件。

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/jiujiu532/jovemage/internal/jsonio"
)

const (
	// configGenerationSuffix 是共享 config.json 资源 fencing sidecar 的后缀。
	configGenerationSuffix = ".generation.json"
	// configGenerationSchema 是 sidecar 的 schema 版本。
	configGenerationSchema = 1
)

// configGenerationMarker 是 config.json 资源的持久化 generation/checksum fencing
// 元数据。Settings/Proxy 独立计数；Checksum 是整个 config.json 内容的规范 SHA-256
// （raw primary 内容，非提升后内存视图），任何 config 写（含 account groups）后都
// 必须刷新，保证写前 stale 检测看到最新提交。
type configGenerationMarker struct {
	SchemaVersion int    `json:"schema_version"`
	SettingsGen   uint64 `json:"settings_generation"`
	ProxyGen      uint64 `json:"proxy_generation"`
	Checksum      string `json:"checksum"`
}

// StaleConfigError 表示写前检测到 config.json 被外部改写（当前磁盘 checksum 与上次
// Go 提交的基线不一致）。写被拒绝（fail-closed），避免覆盖未观察到的外部改动。
type StaleConfigError struct {
	CurrentChecksum  string
	BaselineChecksum string
}

func (e *StaleConfigError) Error() string {
	return "config: write rejected: config.json was externally modified (stale checksum)"
}

// configGenerationPath 返回 config.json 的 fencing sidecar 路径；无路径返回空串。
func configGenerationPath(configPath string) string {
	path := strings.TrimSpace(configPath)
	if path == "" {
		return ""
	}
	return path + configGenerationSuffix
}

// loadConfigFencing 读取 sidecar 并恢复 settings/proxy generation。
// 返回 (marker, nil) 表示成功恢复；(nil, nil) 表示无 sidecar（首写/无基线）；
// (nil, err) 表示 sidecar 损坏/不可读或 checksum 与当前 config.json 主文件/有效
// `.bak` 内容不一致（fail-closed）。checksum 校验读取磁盘 raw 内容（主文件优先，损坏时
// 回退 `.bak`），避免提升视图差异造成误报。
func loadConfigFencing(configPath string) (*configGenerationMarker, error) {
	path := configGenerationPath(configPath)
	if path == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, errors.New("config: generation marker unreadable")
	}
	var marker configGenerationMarker
	if err := jsonio.Unmarshal(raw, &marker); err != nil ||
		marker.SchemaVersion != configGenerationSchema || marker.Checksum == "" {
		return nil, errors.New("config: generation marker invalid")
	}
	// 主文件缺失/损坏/为目录时回退 `.bak`（与 Load 的 readJSONObject 恢复语义一致），
	// 避免重启时主文件损坏但有效 `.bak` 与 sidecar checksum 一致时误判 fail-closed。
	// 主文件本身有效但被外部改写时仍走 primary，checksum 不匹配即 fail-closed。
	var diskRaw map[string]any
	if _, err := jsonio.ReadJSON(configPath, &diskRaw); err != nil {
		return nil, errors.New("config: generation checksum mismatch")
	}
	checksum, err := jsonio.Checksum(diskRaw)
	if err != nil {
		return nil, errors.New("config: generation checksum mismatch")
	}
	if checksum != marker.Checksum {
		return nil, errors.New("config: generation checksum mismatch: config.json was externally modified")
	}
	return &marker, nil
}

// checkConfigFencingLocked 是写前 fencing 校验：存在基线时，当前 config.json 的规范
// checksum 必须与 sidecar 一致，否则拒绝写（StaleConfigError）。无基线（首写）允许
// 建立基线。调用方必须已持有 writeMu；直接读磁盘而非内存 raw，避免 mtime 未变化但
// 内容被外部改写时漏检。主文件缺失/损坏/为目录时回退 `.bak`（与 Load 恢复语义一致），
// `.bak` 与 sidecar 一致则允许基于 `.bak` 恢复的内容继续写。
func (s *Store) checkConfigFencingLocked() error {
	if s == nil || s.configChecksum == "" {
		return nil
	}
	path := strings.TrimSpace(s.path)
	if path == "" {
		return nil
	}
	var diskRaw map[string]any
	if _, err := jsonio.ReadJSON(path, &diskRaw); err != nil {
		return errors.New("config: fencing read failed")
	}
	checksum, err := jsonio.Checksum(diskRaw)
	if err != nil {
		return errors.New("config: fencing checksum encode failed")
	}
	if checksum != s.configChecksum {
		return &StaleConfigError{CurrentChecksum: checksum, BaselineChecksum: s.configChecksum}
	}
	return nil
}

// persistConfigFencingLocked 在 config.json 提交成功后原子写 sidecar（同目录 temp +
// rename，权限 0600），推进 settings/proxy generation 并刷新 checksum。失败使 Store
// 永久 unavailable（fail-closed），因为 fencing 状态无法证明。调用方必须已持有
// writeMu，并先更新 s.settingsGen/s.proxyGen/s.configChecksum。
// 错误不包含原始路径/凭据（只报告失败类别），避免把路径写入日志或审计。
func (s *Store) persistConfigFencingLocked() error {
	path := s.configGenPath
	if path == "" {
		return nil
	}
	marker := configGenerationMarker{
		SchemaVersion: configGenerationSchema,
		SettingsGen:   s.settingsGen,
		ProxyGen:      s.proxyGen,
		Checksum:      s.configChecksum,
	}
	raw, err := json.Marshal(marker)
	if err != nil {
		return errors.New("config: generation marker encode failed")
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return errors.New("config: generation marker write failed")
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return errors.New("config: generation marker commit failed")
	}
	return nil
}

// fencingPersistFailLocked 把 sidecar 提交失败标记为持久 fail-closed。调用方必须已
// 持有 writeMu。config.json 已提交但 fencing 元数据无法持久化时，Store 无法证明
// 自身状态，后续写全部拒绝直到进程重启重建。
func (s *Store) fencingPersistFailLocked(cause error) error {
	if s == nil {
		return errors.New("config: nil store")
	}
	s.unavailableErr = fmt.Errorf("config generation marker persist failed: %w", cause)
	return &ConfigUnavailableError{Err: s.unavailableErr}
}
