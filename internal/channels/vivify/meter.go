package vivify

import (
	"errors"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/policy"
)

// Meter 实现 Vivify 渠道的本地积分计量接口（channels.ChannelMeter）。
// 只读模型计费表与账号快照余额，不发起任何网络请求，也不修改号池状态。
type Meter struct{}

// NewMeter 创建 Vivify 积分计量器。
func NewMeter() Meter {
	return Meter{}
}

// CostOf 计算单次文生图请求所需的积分消耗（按模型分辨率单价 × 张数 N）。
// 非 Vivify 登记模型返回 nil。
func (m Meter) CostOf(request any) *int {
	switch typed := request.(type) {
	case channels.ImageRequest:
		return m.costFor(typed.Model, typed.Size, typed.Quality, typed.N)
	case *channels.ImageRequest:
		if typed == nil {
			return nil
		}
		return m.costFor(typed.Model, typed.Size, typed.Quality, typed.N)
	case map[string]any:
		model := scalarString(typed["model"])
		size := scalarString(typed["size"])
		quality := scalarString(typed["quality"])
		n := 1
		if rawN, ok := parseFiniteFloat(typed["n"]); ok && int(rawN) > 0 {
			n = int(rawN)
		}
		return m.costFor(model, size, quality, n)
	default:
		return nil
	}
}

func (m Meter) costFor(model, size, quality string, n int) *int {
	if n <= 0 {
		n = 1
	}
	spec, ok := ResolveImageModel(model, size, quality, n)
	if !ok {
		return nil
	}
	cost := spec.TotalCredits
	return &cost
}

// BalanceOf 读取账号快照上的剩余积分余额。
func (m Meter) BalanceOf(account map[string]any) *int {
	return channels.ReadCreditsBalance(account)
}

// MinCost 返回 Vivify 登记模型中的最低单图积分消耗（5 积分，对应 vivify-wan-2.7-image）。
func (m Meter) MinCost() int {
	minCost := minRegisteredCreditCost()
	if minCost < 1 {
		return 1
	}
	return minCost
}

// CanAfford 判断账号快照当前已知余额是否足以支付给定费用；未知余额或未知费用时放行。
func (m Meter) CanAfford(account map[string]any, cost *int) bool {
	return channels.DefaultCanAfford(m, account, cost)
}

// IsExhausted 判断给定错误是否表示已确认的上游积分耗尽。
func (m Meter) IsExhausted(err error) bool {
	if err == nil {
		return false
	}
	var pe *media.ProviderError
	if errors.As(err, &pe) && pe != nil && pe.FeedbackKind == policy.FeedbackQuotaExhausted {
		return true
	}
	return channels.IsCreditsExhausted(err)
}

var _ channels.ChannelMeter = Meter{}
