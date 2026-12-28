package vivify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/transport"
)

// QuotaProbe 实现已有 Vivify 账号的真实远端积分余额探测（channels.QuotaProbe）。
// 严格遵守出口代理策略（Proxy / RequireProxy），不修改传入账号 map，不在失败或缺字段时虚构固定余额。
type QuotaProbe struct {
	plugin *Plugin
}

// NewQuotaProbe 由 Plugin 创建绑定相同传输器与基础配置的额度探测器。
func NewQuotaProbe(plugin *Plugin) *QuotaProbe {
	if plugin == nil {
		plugin = NewPlugin(Config{})
	}
	return &QuotaProbe{plugin: plugin}
}

// Probe 请求 POST <BaseURL>/api/user/get-user-credits 并按四态契约返回余额探测结果：
//   - 正积分且足以满足最小生图消耗 → ProbeOK, Quota=&credits, ImageQuotaUnknown=&false
//   - 明确 0 积分或低于最小生图消耗 → ProbeExhausted, Quota=&0, ImageQuotaUnknown=&false
//   - 401/403（非 CF 挑战）或缺失/跨渠道非法凭据 → ProbeInvalid, Quota=nil
//   - 网络故障、代理故障、CF 挑战、5xx 或响应缺少可信余额字段 → ProbeUnreachable + 明确脱敏错误（Quota=nil，绝不虚构余额）
func (q *QuotaProbe) Probe(ctx context.Context, account map[string]any) (channels.QuotaProbeResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return channels.QuotaProbeResult{Outcome: channels.ProbeUnreachable}, err
	}
	if account == nil {
		return channels.QuotaProbeResult{Outcome: channels.ProbeInvalid}, nil
	}

	cred, credErr := extractCredential("", account)
	if credErr != nil {
		return channels.QuotaProbeResult{Outcome: channels.ProbeInvalid}, nil
	}

	p := q.effectivePlugin()
	proxyURL, requireProxy, proxySecrets := resolveOutboundProxy("", false, account, p.DefaultProxy, p.RequireProxy)
	secrets := append(append([]string(nil), cred.Secrets...), proxySecrets...)

	headers := AuthHeaders(cred.CookieHeader, p.BaseURL, "application/json")
	if cred.UserAgent != "" {
		headers["User-Agent"] = cred.UserAgent
	}

	skipSSLVerify, _ := mapBool(account, "skip_ssl_verify")
	resp, err := p.transport().Do(ctx, transport.Request{
		Method:        http.MethodPost,
		URL:           NormalizeBaseURL(p.BaseURL) + "/api/user/get-user-credits",
		Headers:       headers,
		Body:          []byte(`{}`),
		Proxy:         proxyURL,
		RequireProxy:  requireProxy,
		SkipSSLVerify: skipSSLVerify,
		Timeout:       p.probeTimeout(),
	})
	if err != nil {
		if ctx.Err() != nil {
			return channels.QuotaProbeResult{Outcome: channels.ProbeUnreachable}, ctx.Err()
		}
		var statusErr *transport.StatusError
		if errors.As(err, &statusErr) && statusErr != nil && statusErr.Status > 0 {
			return q.classifyCreditsHTTP(statusErr.Status, nil, statusErr.Message, secrets)
		}
		return channels.QuotaProbeResult{Outcome: channels.ProbeUnreachable},
			errors.New(sanitizeText(fmt.Sprintf("vivify quota probe transport error: %v", err), secrets...))
	}

	return q.classifyCreditsHTTP(resp.Status, resp.Headers, resp.Text(), secrets)
}

func (q *QuotaProbe) classifyCreditsHTTP(
	status int,
	headers map[string]string,
	body string,
	secrets []string,
) (channels.QuotaProbeResult, error) {
	// 1. Cloudflare / Turnstile 挑战属于上游风控阻断，不误标为账号失效，更不虚构余额。
	if isVerificationChallenge(status, headers, body) {
		return channels.QuotaProbeResult{Outcome: channels.ProbeUnreachable},
			errors.New("vivify quota probe blocked by upstream verification challenge")
	}

	// 2. 401 / 403 明确鉴权失效
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return channels.QuotaProbeResult{Outcome: channels.ProbeInvalid}, nil
	}

	// 3. 其它非 2xx（如 429 / 500 / 502 / 503）
	if status < 200 || status >= 300 {
		return channels.QuotaProbeResult{Outcome: channels.ProbeUnreachable},
			errors.New(sanitizeText(fmt.Sprintf("vivify quota probe status %d: %s", status, body), secrets...))
	}

	trimmed := strings.TrimSpace(body)
	if trimmed == "" || trimmed == "null" {
		return channels.QuotaProbeResult{Outcome: channels.ProbeUnreachable},
			errors.New("vivify quota probe returned empty body")
	}

	var rawObj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &rawObj); err != nil {
		return channels.QuotaProbeResult{Outcome: channels.ProbeUnreachable},
			errors.New("vivify quota probe returned invalid JSON")
	}

	// 4. 处理 Vivify 业务 envelope {code, message, data}
	if rawCode, hasCode := rawObj["code"]; hasCode && rawCode != nil {
		codeFloat, codeOK := parseFiniteFloat(rawCode)
		if !codeOK {
			return channels.QuotaProbeResult{Outcome: channels.ProbeUnreachable},
				errors.New("vivify quota probe returned malformed envelope code")
		}
		bizCode := int(codeFloat)
		if bizCode != 0 {
			bizMsg := scalarString(rawObj["message"])
			if bizCode == http.StatusUnauthorized || bizCode == http.StatusForbidden || isAuthFailureText(bizMsg) {
				return channels.QuotaProbeResult{Outcome: channels.ProbeInvalid}, nil
			}
			if bizCode == 1002 || isQuotaExhaustedText(bizMsg) {
				zero := 0
				known := false
				return channels.QuotaProbeResult{
					Outcome:           channels.ProbeExhausted,
					Quota:             &zero,
					ImageQuotaUnknown: &known,
				}, nil
			}
			return channels.QuotaProbeResult{Outcome: channels.ProbeUnreachable},
				errors.New(sanitizeText(fmt.Sprintf("vivify quota probe business error (%d): %s", bizCode, bizMsg), secrets...))
		}
	}

	// 5. 严格解析可信积分字段（缺失或类型非法一律失败，严禁虚构固定余额）
	credits, ok := parseTrustedCredits(rawObj)
	if !ok {
		return channels.QuotaProbeResult{Outcome: channels.ProbeUnreachable},
			errors.New("vivify quota probe response missing trusted credits field")
	}
	if credits < 0 {
		credits = 0
	}

	minCost := q.effectivePlugin().minCreditsRequired()
	known := false
	if credits == 0 || credits < minCost {
		zero := 0
		return channels.QuotaProbeResult{
			Outcome:           channels.ProbeExhausted,
			Quota:             &zero,
			ImageQuotaUnknown: &known,
		}, nil
	}

	return channels.QuotaProbeResult{
		Outcome:           channels.ProbeOK,
		Quota:             &credits,
		ImageQuotaUnknown: &known,
	}, nil
}

func (q *QuotaProbe) effectivePlugin() *Plugin {
	if q != nil && q.plugin != nil {
		return q.plugin
	}
	return NewPlugin(Config{})
}

func parseTrustedCredits(envelope map[string]any) (int, bool) {
	if len(envelope) == 0 {
		return 0, false
	}

	if rawData, hasData := envelope["data"]; hasData {
		if rawData == nil {
			return 0, false
		}
		if dataMap, isMap := rawData.(map[string]any); isMap {
			return extractCreditsFromObject(dataMap)
		}
		if val, ok := parseFiniteFloat(rawData); ok {
			return int(math.Floor(val)), true
		}
		return 0, false
	}

	// 若存在 code 但缺少 data，说明不是无包装扁平对象，拒绝无中生有。
	if _, hasCode := envelope["code"]; hasCode {
		return 0, false
	}
	return extractCreditsFromObject(envelope)
}

func extractCreditsFromObject(obj map[string]any) (int, bool) {
	if len(obj) == 0 {
		return 0, false
	}
	for _, key := range []string{"remainingCredits", "remaining_credits", "credits", "available"} {
		raw, present := obj[key]
		if !present || raw == nil {
			continue
		}
		if nested, isMap := raw.(map[string]any); isMap {
			for _, subKey := range []string{"remaining", "available", "remainingCredits", "remaining_credits"} {
				if subRaw, subOK := nested[subKey]; subOK && subRaw != nil {
					if val, ok := parseFiniteFloat(subRaw); ok {
						return int(math.Floor(val)), true
					}
				}
			}
			continue
		}
		if val, ok := parseFiniteFloat(raw); ok {
			return int(math.Floor(val)), true
		}
		return 0, false
	}
	return 0, false
}

func parseFiniteFloat(raw any) (float64, bool) {
	switch typed := raw.(type) {
	case nil, bool:
		return 0, false
	case float64:
		if math.IsNaN(typed) || math.IsInf(typed, 0) {
			return 0, false
		}
		return typed, true
	case float32:
		f := float64(typed)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	case int:
		return float64(typed), true
	case int8:
		return float64(typed), true
	case int16:
		return float64(typed), true
	case int32:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case uint:
		return float64(typed), true
	case uint64:
		return float64(typed), true
	case json.Number:
		f, err := typed.Float64()
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	case string:
		trimmed := strings.TrimSpace(typed)
		if trimmed == "" {
			return 0, false
		}
		f, err := strconv.ParseFloat(trimmed, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	default:
		return 0, false
	}
}

// ChannelProbe 将 QuotaProbe 适配为只返回四态结论的 channels.ChannelProbe。
type ChannelProbe struct {
	quota *QuotaProbe
}

// Probe 执行远端余额探活并返回四态结论；发生传输/解析错误时保守返回 ProbeUnreachable。
func (c *ChannelProbe) Probe(ctx context.Context, account map[string]any) channels.ProbeOutcome {
	if c == nil || c.quota == nil {
		return channels.ProbeUnreachable
	}
	res, err := c.quota.Probe(ctx, account)
	if err != nil {
		return channels.ProbeUnreachable
	}
	if !res.Outcome.Valid() {
		return channels.ProbeUnreachable
	}
	return res.Outcome
}

var (
	_ channels.QuotaProbe   = (*QuotaProbe)(nil)
	_ channels.ChannelProbe = (*ChannelProbe)(nil)
)
