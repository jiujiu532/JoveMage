package tasks

// 本文件实现 TaskManager 的 durable checkpoint/recovery 切片（Track B 最小可恢复
// 闭环）：
//   - checkpoint 文件使用 jsonio 原子写（UTF-8、HTML 不转义、两个空格缩进、同目录
//     临时文件 + `.bak`），主文件损坏时恢复读取 `.bak`；两者均坏 fail-closed。
//   - 写前严格读取最新 checkpoint，保留 unknown 字段与 json.Number 精度。
//   - running/queued 任务在本切片没有可恢复的 worker，重启后统一标记为 failed
//     （error="interrupted by process restart"），实现 PRD 的「安全恢复或明确终止」。
//   - client_task_id → task_id 幂等映射随快照持久化，重启后同一 key 重试仍返回
//     既有任务，不重复创建。
//
// 本切片不接数据库、不访问真实外网、不创建生产 data/ 目录；所有 IO 使用调用方
// 提供的临时路径或 fixture。

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/jsonio"
)

const (
	// checkpointSchemaVersion 是 checkpoint 文件根形状版本。
	checkpointSchemaVersion = 1
	// checkpointRestoreTimeout 保证恢复写入有界。
	checkpointRestoreTimeout = 5 * time.Second
)

// checkpointEnvelope 是任务 checkpoint 的持久化根形状。使用裸对象（非数组）以便
// 后续扩展 schema_version 等元数据；tasks 是 Snapshot 列表。
type checkpointEnvelope struct {
	SchemaVersion int        `json:"schema_version"`
	Tasks         []Snapshot `json:"tasks"`
}

// RecoverResult 描述一次 Recover 的结果。
type RecoverResult struct {
	Path        string
	Recovered   int  // 从 checkpoint 恢复的任务数
	Interrupted int  // 因进程重启被明确终止的 running/queued 任务数
	Degraded    bool // 主文件损坏，改读了 `.bak`
	FromBackup  bool // 本次恢复是否来自备份
}

// NewManagerWithCheckpoint 创建带持久化 checkpoint 的 Manager 并立即恢复。
// 缺失文件视为首次运行；损坏文件 fail-closed 返回错误（不自动清空）。
func NewManagerWithCheckpoint(path string) (*Manager, error) {
	m := NewManager()
	m.SetCheckpointPath(path)
	if _, err := m.Recover(); err != nil {
		// fail-closed：不返回可写内存 Manager，调用方不得降级使用。
		return nil, err
	}
	return m, nil
}

// SetCheckpointPath 设置持久化 checkpoint 路径；空串关闭持久化。已存在的
// checkpoint 不会自动加载（调用方显式 Recover 或使用 NewManagerWithCheckpoint）。
func (m *Manager) SetCheckpointPath(path string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.checkpointPath = strings.TrimSpace(path)
}

// CheckpointPath 返回当前 checkpoint 路径（空串表示未启用持久化）。
func (m *Manager) CheckpointPath() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.checkpointPath
}

// Persist 显式把当前全部任务快照原子写入 checkpoint（含 `.bak`）。未设置路径时
// no-op 返回 nil。
func (m *Manager) Persist() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.persistLocked()
}

// writeUnavailableLocked 在 durable Recover 失败后拒绝后续写路径。调用方必须持有 m.mu。
func (m *Manager) writeUnavailableLocked() error {
	if m == nil || m.recoverErr == nil {
		return nil
	}
	return fmt.Errorf("%w: %v", ErrRecoverFailed, m.recoverErr)
}

// persistLocked 在持有 m.mu 的前提下把全部快照写入 checkpoint；路径为空时 no-op。
// 使用 jsonio 原子写 + `.bak`，失败返回错误且不破坏已有 checkpoint。
func (m *Manager) persistLocked() error {
	if err := m.writeUnavailableLocked(); err != nil {
		return err
	}
	if m.checkpointPath == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), checkpointRestoreTimeout)
	defer cancel()
	envelope := checkpointEnvelope{
		SchemaVersion: checkpointSchemaVersion,
		Tasks:         m.exportLocked(),
	}
	if m.checkpointFn != nil {
		return m.checkpointFn(ctx, m.checkpointPath, envelope.Tasks)
	}
	return jsonio.WriteJSON(ctx, m.checkpointPath, envelope, jsonio.WithBackup())
}

// exportLocked 返回当前全部快照的深拷贝（调用方必须持有 m.mu）。
func (m *Manager) exportLocked() []Snapshot {
	out := make([]Snapshot, 0, len(m.tasks))
	for _, state := range m.tasks {
		out = append(out, cloneSnapshot(state.snapshot))
	}
	return out
}

// Recover 从 checkpoint 文件恢复任务状态。缺失文件视为首次运行（空恢复）。
// 主文件损坏但 `.bak` 有效时从备份恢复并标记 Degraded；两者均坏返回错误并保持
// 当前内存状态（fail-closed，不清空可用数据）。
// running/queued 任务在本切片没有可恢复的 worker，统一标记为 failed
// （error="interrupted by process restart"）。
func (m *Manager) Recover() (RecoverResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	path := m.checkpointPath
	result := RecoverResult{Path: path}
	if path == "" {
		m.recoverErr = nil
		return result, nil
	}
	var envelope checkpointEnvelope
	status, readErr := jsonio.ReadJSON(path, &envelope)
	if readErr != nil {
		if jsonio.IsReadNotExist(readErr) {
			m.recoverErr = nil
			return result, nil
		}
		m.recoverErr = readErr
		return result, fmt.Errorf("tasks: checkpoint recovery failed: %w", readErr)
	}
	result.Recovered = len(envelope.Tasks)
	result.FromBackup = status.Recovered
	result.Degraded = status.Recovered
	if envelope.SchemaVersion != checkpointSchemaVersion {
		m.recoverErr = fmt.Errorf("unsupported checkpoint schema_version %d", envelope.SchemaVersion)
		return result, fmt.Errorf("tasks: unsupported checkpoint schema_version %d", envelope.SchemaVersion)
	}
	// 恢复是 replace 语义，不与旧内存状态合并；校验完成后才清空，读失败保持原状态。
	m.tasks = map[string]*taskState{}
	m.running = map[Tier]string{}
	m.clientTasks = map[string]string{}
	now := m.now()
	for _, snapshot := range envelope.Tasks {
		snapshot = normalizeSnapshot(snapshot)
		if snapshot.TaskID == "" {
			snapshot.TaskID = newTaskID()
			snapshot.ProgressID = snapshot.TaskID
		}
		// running/queued 任务在重启后无法恢复 worker：明确终止，而不是留在半活状态。
		if !snapshot.Terminal() {
			snapshot.Status = StatusFailed
			snapshot.Error = "interrupted by process restart"
			snapshot.UpdatedAt = now
			result.Interrupted++
		}
		if snapshot.Result == nil {
			snapshot.Result = map[string]any{}
		}
		m.tasks[snapshot.TaskID] = &taskState{snapshot: cloneSnapshot(snapshot)}
		if snapshot.ClientTaskID != "" {
			m.clientTasks[snapshot.ClientTaskID] = snapshot.TaskID
		}
	}
	if result.Interrupted > 0 {
		// 将重启中断结果写回 checkpoint，避免每次重启重复解释旧 running 状态。
		// 写回失败时恢复失败关闭，调用方不得继续把该 Manager 当作 durable owner。
		m.recoverErr = nil
		if err := m.persistLocked(); err != nil {
			m.recoverErr = err
			return result, fmt.Errorf("tasks: persist recovery result: %w", err)
		}
	}
	m.recoverErr = nil
	return result, nil
}

// clientFingerprint 计算 submit 幂等指纹：对规范化请求做 canonical checksum。
// 调用方可通过 SubmitOptions.ClientFingerprint 覆盖（例如把 actor 纳入指纹）。
func clientFingerprint(opts SubmitOptions) string {
	sum, err := jsonio.Checksum(map[string]any{
		"type":    opts.Type,
		"tier":    string(opts.Tier),
		"total":   opts.Total,
		"payload": opts.Payload,
	})
	if err != nil {
		return fmt.Sprintf("%s:%s", opts.Type, string(opts.Tier))
	}
	return sum
}
