package channels

import (
	"context"
	"time"
)

// RecoveryMode 标识渠道已受理原任务在断连或重启后允许的恢复边界。
type RecoveryMode string

const (
	RecoveryModeNone       RecoveryMode = "none"
	RecoveryModeLocalOnly  RecoveryMode = "local_only"
	RecoveryModeVivifyTask RecoveryMode = "vivify_task"
	RecoveryModeIglyQueued RecoveryMode = "igly_queued"
)

// AcceptanceCheckpoint 是渠道在成功解析可信上游受理号后、进入等待轮询前同步上报的不可伪造检查点。
// 严禁由最终结果、错误文本或单一 UpstreamID 事后推断。
type AcceptanceCheckpoint struct {
	ChannelID       string
	LineID          string
	Mode            RecoveryMode
	ExpectedCount   int
	TaskIDs         []string
	Complete        bool
	ProviderBaseURL string
}

// AcceptanceSink 由媒体引擎注入，用于在收到上游受理号后立即以短事务落盘检查点。
type AcceptanceSink func(ctx context.Context, cp AcceptanceCheckpoint) error

// UpstreamPollStatus 表示单次只读原任务查询的明确语义分类。
type UpstreamPollStatus string

const (
	// UpstreamPollPending 原任务仍在处理中，按退避计划继续查询。
	UpstreamPollPending UpstreamPollStatus = "pending"
	// UpstreamPollSucceeded 原任务全部预期输出已就绪并通过真实图像下载与校验。
	UpstreamPollSucceeded UpstreamPollStatus = "succeeded"
	// UpstreamPollFailed 原任务明确整单终态失败且无任何成功结果。
	UpstreamPollFailed UpstreamPollStatus = "failed"
	// UpstreamPollUncertain 网络异常、401/403/404/429、空结果、张数不符或部分冲突，绝不可据此判失败。
	UpstreamPollUncertain UpstreamPollStatus = "uncertain"
)

// UpstreamRecoveryRequest 是单次只读原任务查询入参。
// 严格禁止包含 prompt、参考图或任何生成参数，确保只读查询绝不触发重复生图。
type UpstreamRecoveryRequest struct {
	ChannelID     string
	LineID        string
	Mode          RecoveryMode
	ExpectedCount int
	TaskIDs       []string
	AccessToken   string
	Account       map[string]any
	Proxy         string
	RequireProxy  bool
	SkipSSLVerify bool
}

// UpstreamRecoveryResult 是单次只读原任务查询的结构化结果。
type UpstreamRecoveryResult struct {
	Status     UpstreamPollStatus
	Images     []GeneratedImage
	UpstreamID string
	ReasonCode string
	RetryAfter time.Duration
	Err        error
}

// UpstreamTaskRecoveryProvider 是渠道可选实现的单次只读原任务回查能力（绝无 Generate/Edit/StartQueued）。
type UpstreamTaskRecoveryProvider interface {
	PollAcceptedTask(ctx context.Context, req UpstreamRecoveryRequest) (UpstreamRecoveryResult, error)
}
