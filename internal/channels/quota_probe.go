package channels

import "context"

// QuotaProbeResult 是配额探活的富结果：除四态结论外还携带可回写的余额/未知标记。
// 相比 ChannelProbe（只返回 ProbeOutcome），QuotaProbe 让入口能把远端额度写回账号。
type QuotaProbeResult struct {
	Outcome           ProbeOutcome
	Quota             *int   // 剩余额度（nil 表示不写）
	ImageQuotaUnknown *bool  // image_gen 额度未知（nil 表示不写）
	RestoreAt         string // reset_after 恢复时间（可空）
}

// QuotaProbe 是网络后端的配额探活接口。实现必须只读账号 map 并返回结论，
// 禁止直接改账号 status / 写 storage / 持久化任何凭据。
// 本 slice 只用 fake transport / httptest 验证，不访问真实上游。
type QuotaProbe interface {
	Probe(ctx context.Context, account map[string]any) (QuotaProbeResult, error)
}
