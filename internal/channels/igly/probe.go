package igly

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/transport"
)

// QuotaProbe 实现 channels.QuotaProbe，供管理端与后台 ProbeRefresher 经纯 Go Transport 探测 igly 账号远端积分余额。
// 严格透传 account["proxy"] 与 account["require_proxy"]，绝不用任何本地固定常量伪造余额或掩盖探测失败（R13 / AC13）。
type QuotaProbe struct {
	Client Client
	Meter  channels.ChannelMeter
}

// NewQuotaProbe 以给定的 Client 与可选 ChannelMeter 构造远端额度探测器。
func NewQuotaProbe(client Client, meter channels.ChannelMeter) QuotaProbe {
	if meter == nil {
		meter = NewMeter()
	}
	return QuotaProbe{
		Client: client,
		Meter:  meter,
	}
}

// Probe 请求 igly 上游 credits.getBalance 并返回四态额度结论：
//   - 正可用余额（>= MinCost）：ProbeOK, Quota=&credits, ImageQuotaUnknown=&false
//   - 已确认 0 积分或低于最小生图门槛（< MinCost）：ProbeExhausted, Quota=&zero, ImageQuotaUnknown=&false
//   - 401/403 凭据无效（非 CF 挑战）或账号缺失凭据：ProbeInvalid
//   - 网络/代理故障、5xx、429、CF 挑战或 JSON 缺失余额字段：ProbeUnreachable + 明确脱敏错误（Quota=nil）
func (p QuotaProbe) Probe(ctx context.Context, account map[string]any) (channels.QuotaProbeResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return channels.QuotaProbeResult{Outcome: channels.ProbeUnreachable}, err
	}
	if len(account) == 0 {
		return channels.QuotaProbeResult{Outcome: channels.ProbeInvalid}, nil
	}

	auth := ExtractAuthMaterial(account, "")
	if auth.Cookie == "" {
		return channels.QuotaProbeResult{Outcome: channels.ProbeInvalid}, nil
	}

	egress := ResolveEgress("", false, account)
	secrets := mergeSecrets(auth.Secrets, egress.Secrets)

	res, err := p.Client.QueryBalance(ctx, auth, egress)
	if err != nil {
		return channels.QuotaProbeResult{Outcome: channels.ProbeUnreachable}, err
	}

	lowerBlob := strings.ToLower(res.TRPCMsg + " " + res.TRPCCode + " " + res.RawBody)
	cfMitigated := strings.ToLower(transport.HeaderGet(res.Headers, "cf-mitigated"))

	if res.HTTPStatus < 200 || res.HTTPStatus >= 300 || res.TRPCMsg != "" || res.TRPCCode != "" {
		// 1. 401/403 凭据无效（排除 Cloudflare / Turnstile 人机验证挑战，避免风控挑战被误判为死号）
		if isAuthInvalidSignal(res.HTTPStatus, cfMitigated, lowerBlob) {
			return channels.QuotaProbeResult{Outcome: channels.ProbeInvalid}, nil
		}
		// 2. 上游显式报告积分耗尽（如 HTTP 402 或 insufficient credits）
		if isCreditsExhaustedSignal(res.HTTPStatus, lowerBlob) {
			zero := 0
			known := false
			return channels.QuotaProbeResult{
				Outcome:           channels.ProbeExhausted,
				Quota:             &zero,
				ImageQuotaUnknown: &known,
			}, nil
		}
		// 3. 5xx、429、CF 挑战或其他未知错误 → ProbeUnreachable + 明确脱敏错误
		rawReason := firstNonEmpty(res.TRPCMsg, res.TRPCCode, res.RawBody)
		safeReason := sanitizeText(rawReason, secrets...)
		return channels.QuotaProbeResult{Outcome: channels.ProbeUnreachable},
			fmt.Errorf("igly quota probe upstream error (status %d): %s", res.HTTPStatus, safeReason)
	}

	// HTTP 200 但返回 JSON 缺失明确数值余额字段：严禁静默当成 0 或回退固定常量！
	if !res.FoundField {
		return channels.QuotaProbeResult{Outcome: channels.ProbeUnreachable},
			errors.New("igly quota probe response missing numeric balance field")
	}

	minCost := MinGenerateCredits
	if p.Meter != nil && p.Meter.MinCost() > 0 {
		minCost = p.Meter.MinCost()
	}

	known := false
	if res.Credits < minCost {
		zero := 0
		return channels.QuotaProbeResult{
			Outcome:           channels.ProbeExhausted,
			Quota:             &zero,
			ImageQuotaUnknown: &known,
		}, nil
	}

	credits := res.Credits
	return channels.QuotaProbeResult{
		Outcome:           channels.ProbeOK,
		Quota:             &credits,
		ImageQuotaUnknown: &known,
	}, nil
}

// ChannelProbe 实现 channels.ChannelProbe，只返回四态 ProbeOutcome 结论。
type ChannelProbe struct {
	Quota QuotaProbe
}

// NewChannelProbe 构造基于远端额度探测器的四态探活器。
func NewChannelProbe(client Client, meter channels.ChannelMeter) ChannelProbe {
	return ChannelProbe{Quota: NewQuotaProbe(client, meter)}
}

func (p ChannelProbe) Probe(ctx context.Context, account map[string]any) channels.ProbeOutcome {
	res, err := p.Quota.Probe(ctx, account)
	if err != nil {
		return channels.ProbeUnreachable
	}
	if !res.Outcome.Valid() {
		return channels.ProbeUnreachable
	}
	return res.Outcome
}

var (
	_ channels.QuotaProbe   = QuotaProbe{}
	_ channels.QuotaProbe   = (*QuotaProbe)(nil)
	_ channels.ChannelProbe = ChannelProbe{}
	_ channels.ChannelProbe = (*ChannelProbe)(nil)
)
