package tasks

// 本文件实现 Track B 的任务终态 → 脱敏 usage/log 本地投影：
//   - ProjectUsageEntry 把 completed/failed 投影为 usage.Entry（cancelled 返回
//     ok=false，绝不写成功 usage 记录）；返回的 Entry 已通过 usage.Normalize 校验/脱敏。
//   - ProjectLogRecord 把任意终态投影为 Python LogService.add 兼容的
//     `{id,time,type,summary,detail}` log record map（detail 已递归脱敏）。
//   - NewLocalProjectionSink 返回一个可注入的 TerminalSink：把终态写入本地 fixture
//     文件（channel_usage.json 裸数组 + logs.jsonl），仅供本地测试/可观察性使用，
//     不接生产组合根、不获取 owner permit、不创建生产 data/ 目录。
//
// 安全边界：usage 的 account_id 必须由调用方在 UsageProjectionOptions.AccountID
// 提供已匿名化值，绝不从 credential 派生；所有落盘的 note/extra/detail 都经
// usage.Normalize / observability.SanitizeValue 脱敏后才写入。

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/usage"
)

// UsageProjectionOptions 配置 TerminalEvent → usage.Entry 的投影参数。
type UsageProjectionOptions struct {
	// Channel 是 usage 条目必需的渠道名（Python channel id）。
	Channel string
	// AccountID 是调用方提供的已匿名化账号标识；绝不由调用方从 credential 派生。
	AccountID string
	// Model 是可选的模型名。
	Model string
	// Action 是 usage 条目 action（image/video/edit/chat/refresh/circuit）；
	// 为空时按 TaskType 推断，推断失败则跳过该条投影（ok=false）。
	Action string
	// Credits / Quota / Kind 是可选的成本标量。
	Credits float64
	Quota   float64
	Kind    string
}

// LogProjectionOptions 配置 TerminalEvent → log record 的投影参数。
type LogProjectionOptions struct {
	// Endpoint 是 detail.endpoint 标量（例如 /api/tasks/{id}）。
	Endpoint string
	// KeyID / KeyName / Role 是可选的调用方身份标量。
	KeyID   string
	KeyName string
	Role    string
}

// LocalProjectionOptions 配置 NewLocalProjectionSink 的写入路径。
type LocalProjectionOptions struct {
	// UsagePath 非空时把成功/失败 usage 条目写入该裸 JSON 数组（channel_usage.json 形状）。
	UsagePath string
	// LogsPath 非空时把终态 log record 以 JSONL 追加写入该文件（logs.jsonl 形状）。
	LogsPath string
	// UsageOpts / LogOpts 是投影参数。
	UsageOpts UsageProjectionOptions
	LogOpts   LogProjectionOptions
}

// ProjectUsageEntry 把任务终态投影为脱敏 usage.Entry。
// completed → result=success；failed → result=failed；cancelled 等一律返回
// ok=false（取消不写成功 usage 记录）。返回的 Entry 已通过 usage.Normalize
// 校验/脱敏，可直接经 usage.EntryToMap 落盘。
func ProjectUsageEntry(ev TerminalEvent, opts UsageProjectionOptions) (usage.Entry, bool) {
	var result string
	switch PublicAccountStatus(ev.Status) {
	case StatusCompleted:
		result = usage.ResultSuccess
	case StatusFailed:
		result = usage.ResultFailed
	default:
		return usage.Entry{}, false
	}
	action := strings.TrimSpace(opts.Action)
	if action == "" {
		action = inferUsageAction(ev.TaskType)
	}
	if action == "" {
		return usage.Entry{}, false
	}
	raw := map[string]any{
		"credits": opts.Credits,
		"quota":   opts.Quota,
	}
	if opts.Kind != "" {
		raw["kind"] = opts.Kind
	}
	entry, ok := usage.Normalize(usage.Entry{
		ID:        "task:" + ev.TaskID,
		TS:        float64(ev.UpdatedAt.Unix()),
		TraceID:   "task:" + ev.TaskID,
		Channel:   opts.Channel,
		AccountID: opts.AccountID,
		Action:    action,
		Model:     opts.Model,
		Result:    result,
		Note:      "task terminal projection",
		Cost: usage.Cost{
			Credits: opts.Credits,
			Quota:   opts.Quota,
			Kind:    opts.Kind,
			Raw:     raw,
		},
		Extra: map[string]any{
			"task_id":   ev.TaskID,
			"task_type": ev.TaskType,
			"tier":      string(ev.Tier),
			"progress":  ev.Progress,
			"total":     ev.Total,
		},
	}, ev.UpdatedAt.Unix())
	return entry, ok
}

// inferUsageAction 按任务类型推断 usage action；无法推断返回空串。
func inferUsageAction(taskType string) string {
	lower := strings.ToLower(taskType)
	switch {
	case strings.Contains(lower, "video"):
		return usage.ActionVideo
	case strings.Contains(lower, "media"), strings.Contains(lower, "image"), strings.Contains(lower, "generate"):
		return usage.ActionImage
	case strings.Contains(lower, "chat"), strings.Contains(lower, "completion"), strings.Contains(lower, "message"):
		return usage.ActionChat
	case strings.Contains(lower, "edit"):
		return usage.ActionEdit
	default:
		return ""
	}
}

// ProjectLogRecord 把任务终态投影为脱敏 log record map（Python LogService.add 的
// `{id,time,type,summary,detail}` 形状）。cancelled 也生成记录，但 status=cancelled，
// 绝不是 success。detail 已递归脱敏。
func ProjectLogRecord(ev TerminalEvent, opts LogProjectionOptions) map[string]any {
	status := PublicAccountStatus(ev.Status)
	summary := "任务完成"
	switch status {
	case StatusFailed:
		summary = "任务失败"
	case StatusCancelled:
		summary = "任务取消"
	}
	detail := map[string]any{
		"key_id":     opts.KeyID,
		"key_name":   opts.KeyName,
		"role":       opts.Role,
		"endpoint":   opts.Endpoint,
		"task_id":    ev.TaskID,
		"task_type":  ev.TaskType,
		"tier":       string(ev.Tier),
		"status":     string(status),
		"progress":   ev.Progress,
		"total":      ev.Total,
		"started_at": formatLogTime(ev.CreatedAt),
		"ended_at":   formatLogTime(ev.UpdatedAt),
	}
	if (status == StatusFailed || status == StatusCancelled) && ev.Error != "" {
		detail["error"] = ev.Error
	}
	if len(ev.Result) > 0 {
		detail["result"] = ev.Result
	}
	return map[string]any{
		"id":      newTaskID(),
		"time":    formatLogTime(ev.UpdatedAt),
		"type":    "task",
		"summary": summary,
		"detail":  observability.SanitizeValue(detail),
	}
}

// formatLogTime 与 Python utils.timezone.beijing_now_str 对齐（Asia/Shanghai,
// "2006-01-02 15:04:05"），保证 logs.jsonl 的 time/started_at/ended_at 可被
// 只读 reader 的 _timestamp 解析。
func formatLogTime(t time.Time) string {
	if t.IsZero() {
		t = time.Now().UTC()
	}
	return t.In(time.FixedZone("Asia/Shanghai", 8*3600)).Format("2006-01-02 15:04:05")
}

// NewLocalProjectionSink 返回一个把任务终态投影为本地脱敏 usage/log 记录的可注入
// TerminalSink。UsagePath/LogsPath 为空时对应写入被跳过。写入失败只影响本地可观察
// 性，不阻塞任务收尾。仅供本地 fixture/测试使用，不接生产组合根。
func NewLocalProjectionSink(opts LocalProjectionOptions) TerminalSink {
	var mu sync.Mutex
	return func(ev TerminalEvent) {
		mu.Lock()
		defer mu.Unlock()
		if strings.TrimSpace(opts.UsagePath) != "" {
			if entry, ok := ProjectUsageEntry(ev, opts.UsageOpts); ok {
				_ = appendUsageProjection(opts.UsagePath, usage.EntryToMap(entry))
			}
		}
		if strings.TrimSpace(opts.LogsPath) != "" {
			_ = appendLogProjection(opts.LogsPath, ProjectLogRecord(ev, opts.LogOpts))
		}
	}
}

// appendUsageProjection 把单条脱敏 usage map 追加到本地 channel_usage.json 形状的
// 裸 JSON 数组（原子写 + `.bak`）。文件不存在/不可解码时从空数组开始；本地投影
// 不做损坏数据的 fail-closed 覆盖语义（那属于 UsageDomain 的职责）。
func appendUsageProjection(path string, item map[string]any) error {
	items := make([]map[string]any, 0)
	if raw, err := os.ReadFile(path); err == nil {
		var existing []map[string]any
		if err := jsonio.Unmarshal(raw, &existing); err == nil && existing != nil {
			items = existing
		}
	}
	items = append(items, item)
	return jsonio.WriteJSON(context.Background(), path, items, jsonio.WithBackup())
}

// appendLogProjection 把单条 log record 以紧凑 JSON + 换行追加写入 logs.jsonl
// （UTF-8、HTML 不转义，与 Python _serialize_item 的 separators=(",",":") 对齐）。
func appendLogProjection(path string, record map[string]any) error {
	payload, err := marshalLogLine(record)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer file.Close()
	_, err = file.Write(payload)
	return err
}

// marshalLogLine 序列化一条 JSONL 记录：紧凑、HTML 不转义、末尾换行。
func marshalLogLine(record map[string]any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(record); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
