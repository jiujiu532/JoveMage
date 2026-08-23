package channels

import (
	"context"
	"fmt"
	"strings"
)

// ProbeOutcome 是探活四态。字符串便于日志/序列化，对应 Python ProbeOutcome。
type ProbeOutcome string

const (
	ProbeOK          ProbeOutcome = "ok"
	ProbeInvalid     ProbeOutcome = "invalid"
	ProbeExhausted   ProbeOutcome = "exhausted"
	ProbeUnreachable ProbeOutcome = "unreachable"
)

func (o ProbeOutcome) Valid() bool {
	switch o {
	case ProbeOK, ProbeInvalid, ProbeExhausted, ProbeUnreachable:
		return true
	default:
		return false
	}
}

func NormalizeProbeOutcome(value string) ProbeOutcome {
	switch ProbeOutcome(strings.ToLower(strings.TrimSpace(value))) {
	case ProbeOK:
		return ProbeOK
	case ProbeInvalid:
		return ProbeInvalid
	case ProbeExhausted:
		return ProbeExhausted
	default:
		return ProbeUnreachable
	}
}

// ChannelProbe 只返回四态结论，禁止删号或写 status。
type ChannelProbe interface {
	Probe(ctx context.Context, account map[string]any) ProbeOutcome
}

// BaseProbe 是未实现探活的安全兜底：一律 unreachable，避免误删。
type BaseProbe struct{}

func (BaseProbe) Probe(context.Context, map[string]any) ProbeOutcome {
	return ProbeUnreachable
}

// CreditsProbe 是 Firefly/credits 风格的本地探活。
// 只读账号快照，不刷新 IMS、不访问 Adobe 网络。
type CreditsProbe struct {
	Meter ChannelMeter
}

func NewCreditsProbe(meter ChannelMeter) CreditsProbe {
	if meter == nil {
		meter = NewCreditsMeter()
	}
	return CreditsProbe{Meter: meter}
}

func (p CreditsProbe) Probe(ctx context.Context, account map[string]any) ProbeOutcome {
	if ctx != nil && ctx.Err() != nil {
		return ProbeUnreachable
	}
	if account == nil {
		return ProbeInvalid
	}
	token := strings.TrimSpace(fieldString(account["access_token"]))
	cookie := strings.TrimSpace(fieldString(account["cookie"]))
	if token == "" && cookie == "" {
		return ProbeInvalid
	}
	meter := p.Meter
	if meter == nil {
		meter = NewCreditsMeter()
	}
	balance := meter.BalanceOf(account)
	if balance == nil {
		return ProbeUnreachable
	}
	if *balance < meter.MinCost() {
		return ProbeExhausted
	}
	return ProbeOK
}

func fieldString(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	default:
		return strings.TrimSpace(fmt.Sprint(typed))
	}
}

var _ ChannelProbe = BaseProbe{}
var _ ChannelProbe = CreditsProbe{}
