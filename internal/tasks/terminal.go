package tasks

// 本文件实现 Track B 的任务终态投影回调（terminal sink）：
//   - TerminalSink 是可注入的可选回调；默认 nil（不接管生产），只在组合根/测试
//     显式注入时启用。
//   - Manager 在任务首次从非终态进入终态（completed/failed/cancelled）时，在锁外
//     同步调用一次 sink；事件已脱敏（Result 递归 SanitizeValue、Error RedactAuth），
//     可直接用于本地 usage/log 投影而不会泄漏凭据。
//   - sink 只用于本地可观察性/投影（例如把任务终态投影为脱敏 usage/log 记录），
//     不参与 owner gate、不写生产 data/ 路径、不影响任务 checkpoint 与恢复语义。

import (
	"time"

	"github.com/jiujiu532/jovemage/internal/observability"
)

// TerminalEvent 是一个任务首次进入终态时的脱敏投影。
// Result 已递归脱敏（observability.SanitizeValue），Error 已 redact
// （observability.RedactAuth）。
type TerminalEvent struct {
	TaskID    string         `json:"task_id"`
	TaskType  string         `json:"task_type"`
	Tier      Tier           `json:"tier"`
	Status    Status         `json:"status"`
	Progress  int            `json:"progress"`
	Total     int            `json:"total"`
	Result    map[string]any `json:"result"`
	Error     string         `json:"error,omitempty"`
	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
}

// TerminalSink 是任务终态投影的可选回调。nil 时不发送事件。
// 回调在 Manager 锁外同步调用，必须快速返回；允许调用 Manager 的只读/写入方法，
// 但长耗时投影应由调用方自行异步化，避免阻塞任务收尾。
type TerminalSink func(TerminalEvent)

// SetTerminalSink 绑定可选终态回调。默认 nil（不接管生产）。传 nil 可取消。
// 可在任务运行期间调用，但回调只在后续新进入终态的任务上触发；已终态的任务
// 不会重放。
func (m *Manager) SetTerminalSink(fn TerminalSink) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.terminalSink = fn
	m.mu.Unlock()
}

// emitTerminal 在锁外调用可选终态回调；status 非终态时不发送。
func (m *Manager) emitTerminal(ev TerminalEvent) {
	if m == nil {
		return
	}
	switch PublicAccountStatus(ev.Status) {
	case StatusCompleted, StatusFailed, StatusCancelled:
	default:
		return
	}
	m.mu.Lock()
	fn := m.terminalSink
	m.mu.Unlock()
	if fn != nil {
		fn(ev)
	}
}

// terminalEventFromSnapshot 构造脱敏 TerminalEvent。Result 走 SanitizeValue（递归），
// Error 走 RedactAuth；两者都不会携带 access_token/cookie/Bearer 等凭据。
func terminalEventFromSnapshot(snapshot Snapshot) TerminalEvent {
	result := map[string]any{}
	if snapshot.Result != nil {
		if sanitized := observability.SanitizeValue(snapshot.Result); sanitized != nil {
			if object, ok := sanitized.(map[string]any); ok {
				result = object
			}
		}
	}
	return TerminalEvent{
		TaskID:    snapshot.TaskID,
		TaskType:  snapshot.Type,
		Tier:      snapshot.Tier,
		Status:    PublicAccountStatus(snapshot.Status),
		Progress:  snapshot.Progress,
		Total:     snapshot.Total,
		Result:    result,
		Error:     observability.RedactAuth(snapshot.Error, 1000),
		CreatedAt: snapshot.CreatedAt,
		UpdatedAt: snapshot.UpdatedAt,
	}
}
