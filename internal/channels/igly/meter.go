package igly

import "github.com/jiujiu532/jovemage/internal/channels"

// Meter 实现 igly 渠道的本地硬积分计量器（channels.ChannelMeter）。
type Meter struct{}

// NewMeter 创建 igly 积分计量器实例。
func NewMeter() Meter {
	return Meter{}
}

func (m Meter) CostOf(request any) *int {
	switch typed := request.(type) {
	case channels.ImageRequest:
		return m.costOfRequest(typed.Model, typed.Size, typed.Quality, typed.N)
	case *channels.ImageRequest:
		if typed == nil {
			return nil
		}
		return m.costOfRequest(typed.Model, typed.Size, typed.Quality, typed.N)
	case map[string]any:
		model, _ := typed["model"].(string)
		size, _ := typed["size"].(string)
		quality, _ := typed["quality"].(string)
		n, _ := parseStrictNumber(typed["n"])
		return m.costOfRequest(model, size, quality, n)
	default:
		return nil
	}
}

func (m Meter) costOfRequest(model, size, quality string, n int) *int {
	resolved := ResolveImageModel(model, size, quality)
	if resolved == nil {
		return nil
	}
	count := n
	if count <= 0 {
		count = 1
	}
	cost := resolved.Credits * count
	return &cost
}

func (m Meter) BalanceOf(account map[string]any) *int {
	return channels.ReadCreditsBalance(account)
}

func (m Meter) MinCost() int {
	return MinGenerateCredits
}

func (m Meter) IsExhausted(err error) bool {
	return channels.IsCreditsExhausted(err)
}

func (m Meter) CanAfford(account map[string]any, cost *int) bool {
	return channels.DefaultCanAfford(m, account, cost)
}

var _ channels.ChannelMeter = Meter{}
