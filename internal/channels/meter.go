package channels

import (
	"errors"
	"strconv"
	"strings"
)

// ErrCreditsExhausted 是硬积分渠道的本地额度耗尽哨兵。
// 渠道插件可以把上游「分不够」映射到此错误，供 IsExhausted 识别。
var ErrCreditsExhausted = errors.New("credits exhausted")

// ChannelMeter 是能力隔离的计量端口。
//
// 只回答费用/余额/耗尽分类，不得远程查询、不得改账号或号池状态。
// cost 或 balance 未知（nil）时 CanAfford 放行，对应 Python BaseMeter 退回现状。
type ChannelMeter interface {
	CostOf(request any) *int
	BalanceOf(account map[string]any) *int
	MinCost() int
	CanAfford(account map[string]any, cost *int) bool
	IsExhausted(err error) bool
}

// BaseMeter 是新渠道零配置默认实现：全部未知 → 不预筛。
type BaseMeter struct{}

func (BaseMeter) CostOf(any) *int { return nil }

func (BaseMeter) BalanceOf(map[string]any) *int { return nil }

func (BaseMeter) MinCost() int { return 1 }

func (BaseMeter) IsExhausted(error) bool { return false }

func (m BaseMeter) CanAfford(account map[string]any, cost *int) bool {
	return DefaultCanAfford(m, account, cost)
}

// DefaultCanAfford 是公共 can_afford 规则：余额或费用未知都放行。
func DefaultCanAfford(meter ChannelMeter, account map[string]any, cost *int) bool {
	if meter == nil || cost == nil {
		return true
	}
	balance := meter.BalanceOf(account)
	if balance == nil {
		return true
	}
	return *balance >= *cost
}

// CreditsMeter 是 Firefly/credits 风格的本地硬积分计量器。
// 只读账号快照上的 remaining_credits / credits.* / quota，不访问 Adobe 网络。
type CreditsMeter struct {
	minCost   int
	fixedCost *int
}

func NewCreditsMeter() CreditsMeter {
	return CreditsMeter{minCost: 1}
}

func CreditsMeterWithCost(cost int) CreditsMeter {
	value := cost
	return CreditsMeter{minCost: 1, fixedCost: &value}
}

func (m CreditsMeter) WithMinCost(minCost int) CreditsMeter {
	if minCost < 1 {
		minCost = 1
	}
	m.minCost = minCost
	return m
}

func (m CreditsMeter) CostOf(request any) *int {
	if cost, ok := requestCost(request); ok {
		return cost
	}
	if m.fixedCost == nil {
		return nil
	}
	value := *m.fixedCost
	return &value
}

func (m CreditsMeter) BalanceOf(account map[string]any) *int {
	return ReadCreditsBalance(account)
}

func (m CreditsMeter) MinCost() int {
	if m.minCost < 1 {
		return 1
	}
	return m.minCost
}

func (m CreditsMeter) IsExhausted(err error) bool {
	return IsCreditsExhausted(err)
}

func (m CreditsMeter) CanAfford(account map[string]any, cost *int) bool {
	return DefaultCanAfford(m, account, cost)
}

func ReadCreditsBalance(account map[string]any) *int {
	if account == nil {
		return nil
	}
	value := account["remaining_credits"]
	if isEmptyBalance(value) {
		credits := asObject(account["credits"])
		if credits == nil {
			credits = asObject(account["credits_balance"])
		}
		if credits != nil {
			value = credits["remaining"]
			if isEmptyBalance(value) {
				value = credits["available"]
			}
		}
	}
	if isEmptyBalance(value) {
		value = account["quota"]
	}
	n, ok := asNonNegativeInt(value)
	if !ok {
		return nil
	}
	return &n
}

func IsCreditsExhausted(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrCreditsExhausted) {
		return true
	}
	text := strings.ToLower(strings.TrimSpace(err.Error()))
	if text == "" {
		return false
	}
	return strings.Contains(text, "taste_exhausted") ||
		strings.Contains(text, "quota exhausted") ||
		strings.Contains(text, "credits exhausted") ||
		strings.Contains(text, "insufficient credits")
}

func IntPtr(value int) *int {
	return &value
}

func requestCost(request any) (*int, bool) {
	switch typed := request.(type) {
	case nil:
		return nil, false
	case int:
		return IntPtr(typed), true
	case *int:
		if typed == nil {
			return nil, false
		}
		return IntPtr(*typed), true
	case map[string]any:
		if cost, ok := asNonNegativeInt(typed["cost"]); ok {
			return &cost, true
		}
		return nil, false
	default:
		return nil, false
	}
}

func isEmptyBalance(value any) bool {
	if value == nil {
		return true
	}
	text, ok := value.(string)
	return ok && strings.TrimSpace(text) == ""
}

func asObject(value any) map[string]any {
	object, _ := value.(map[string]any)
	return object
}

func asNonNegativeInt(value any) (int, bool) {
	n, ok := asNumber(value)
	if !ok {
		return 0, false
	}
	if n < 0 {
		n = 0
	}
	return n, true
}

func asNumber(value any) (int, bool) {
	switch typed := value.(type) {
	case nil:
		return 0, false
	case int:
		return typed, true
	case int8:
		return int(typed), true
	case int16:
		return int(typed), true
	case int32:
		return int(typed), true
	case int64:
		return int(typed), true
	case uint:
		return int(typed), true
	case uint64:
		return int(typed), true
	case float32:
		return int(typed), true
	case float64:
		return int(typed), true
	case string:
		text := strings.TrimSpace(typed)
		if text == "" {
			return 0, false
		}
		parsed, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return 0, false
		}
		return int(parsed), true
	default:
		return 0, false
	}
}

var _ ChannelMeter = BaseMeter{}
var _ ChannelMeter = CreditsMeter{}
