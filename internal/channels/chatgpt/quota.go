package chatgpt

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/jiujiu532/jovemage/internal/channels"
)

type QuotaMeter struct {
	minCost int
}

func NewQuotaMeter() QuotaMeter {
	return QuotaMeter{minCost: 1}
}

// CostOf 返回本次请求的已知成本。文本对话按 min_cost(1) 计；图片/未知形态返回
// nil（不预筛），避免把图片额度未知的账号误判为余额不足。
func (m QuotaMeter) CostOf(request any) *int {
	req, ok := request.(channels.ChatRequest)
	if !ok {
		return nil
	}
	if IsImageConversation(req) {
		return nil
	}
	cost := m.MinCost()
	return &cost
}

func (m QuotaMeter) BalanceOf(account map[string]any) *int {
	return ReadQuotaBalance(account)
}

func (m QuotaMeter) MinCost() int {
	if m.minCost < 1 {
		return 1
	}
	return m.minCost
}

// UsesQuotaView marks the meter as requiring the ChatGPT quota projection.
// The accounts package uses this optional capability to keep credits and quota separate.
func (QuotaMeter) UsesQuotaView() bool { return true }

func (m QuotaMeter) CanAfford(account map[string]any, cost *int) bool {
	return channels.DefaultCanAfford(m, account, cost)
}

func (m QuotaMeter) IsExhausted(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrQuotaExhausted) {
		return true
	}
	text := strings.ToLower(err.Error())
	return strings.Contains(text, "insufficient_quota") ||
		strings.Contains(text, "quota exhausted") ||
		(strings.Contains(text, "image quota") && strings.Contains(text, "0"))
}

func ReadQuotaBalance(account map[string]any) *int {
	if account == nil {
		return nil
	}
	if asBool(account["image_quota_unknown"]) {
		return nil
	}
	value := account["quota"]
	if isEmpty(value) {
		value = account["current_quota"]
	}
	n, ok := asNonNegInt(value)
	if !ok {
		return nil
	}
	return &n
}

type QuotaProbe struct {
	Meter     channels.ChannelMeter
	Refresher *Refresher
}

func NewQuotaProbe(meter channels.ChannelMeter) QuotaProbe {
	if meter == nil {
		meter = NewQuotaMeter()
	}
	return QuotaProbe{Meter: meter}
}

func (p QuotaProbe) Probe(ctx context.Context, account map[string]any) channels.ProbeOutcome {
	if ctx != nil && ctx.Err() != nil {
		return channels.ProbeUnreachable
	}
	if account == nil {
		return channels.ProbeInvalid
	}
	token := strings.TrimSpace(asString(account["access_token"]))
	if token == "" {
		return channels.ProbeInvalid
	}
	status := strings.TrimSpace(asString(account["status"]))
	switch status {
	case "限流":
		return channels.ProbeExhausted
	case "异常", "invalid", "disabled", "deleted":
		return channels.ProbeInvalid
	}
	if asBool(account["image_quota_unknown"]) {
		return channels.ProbeOK
	}
	meter := p.Meter
	if meter == nil {
		meter = NewQuotaMeter()
	}
	balance := meter.BalanceOf(account)
	if balance == nil {
		return channels.ProbeOK
	}
	if *balance < meter.MinCost() {
		return channels.ProbeExhausted
	}
	return channels.ProbeOK
}

func asBool(value any) bool {
	switch typed := value.(type) {
	case bool:
		return typed
	case string:
		switch strings.ToLower(strings.TrimSpace(typed)) {
		case "1", "true", "yes", "on":
			return true
		default:
			return false
		}
	case int:
		return typed != 0
	case float64:
		return typed != 0
	default:
		return false
	}
}

func isEmpty(value any) bool {
	if value == nil {
		return true
	}
	text, ok := value.(string)
	return ok && strings.TrimSpace(text) == ""
}

func asNonNegInt(value any) (int, bool) {
	switch typed := value.(type) {
	case int:
		if typed < 0 {
			typed = 0
		}
		return typed, true
	case int64:
		n := int(typed)
		if n < 0 {
			n = 0
		}
		return n, true
	case float64:
		n := int(typed)
		if n < 0 {
			n = 0
		}
		return n, true
	case string:
		text := strings.TrimSpace(typed)
		if text == "" {
			return 0, false
		}
		n, err := strconv.Atoi(text)
		if err != nil {
			f, err := strconv.ParseFloat(text, 64)
			if err != nil {
				return 0, false
			}
			n = int(f)
		}
		if n < 0 {
			n = 0
		}
		return n, true
	default:
		return 0, false
	}
}

var _ channels.ChannelMeter = QuotaMeter{}
var _ channels.ChannelProbe = QuotaProbe{}
