package accounts

import (
	"encoding/json"
	"strings"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/policy"
	"github.com/jiujiu532/jovemage/internal/usage"
)

// PolicyHooks 把 meter/probe/circuit/ledger 接到 AttemptRunner 的 typed hook。
// 只观察 AttemptEvent、写进程内 circuit/ledger，不得改号池或账号 status。
// Runner 尚未接 Circuit.Allow；未来接线时 cancel 必须走 ReleaseProbe，避免永久 probeHeld。
type PolicyHooks struct {
	Channel  string
	Resource string
	Action   string
	Meter    channels.ChannelMeter
	Probe    channels.ChannelProbe
	Circuit  *policy.CircuitBreaker
	Ledger   *usage.Ledger
}

func (h PolicyHooks) OnEvent(event AttemptEvent) {
	if event.Stage != "complete" && event.Stage != "cancel" {
		return
	}
	if h.Circuit != nil {
		switch {
		case event.Kind == OutcomeSuccess:
			h.Circuit.RecordSuccess(h.Channel, h.Resource)
		case countsAsCircuitFailure(event):
			snap := h.Circuit.RecordFailure(h.Channel, h.Resource)
			if snap.OpenedNow && h.Ledger != nil {
				h.append(event, usage.ActionCircuit, usage.ResultOpen)
			}
		case event.Failure == FailureClient || event.Kind == OutcomeCanceled:
			h.Circuit.ReleaseProbe(h.Channel, h.Resource)
		}
	}
	if h.Ledger == nil || event.Stage != "complete" {
		return
	}
	if event.Kind == OutcomeCanceled {
		return
	}
	action := h.Action
	if action == "" {
		action = usage.ActionChat
	}
	result := usage.ResultFailed
	if event.Kind == OutcomeSuccess {
		result = usage.ResultSuccess
	}
	h.append(event, action, result)
}

func countsAsCircuitFailure(event AttemptEvent) bool {
	return Outcome{Kind: event.Kind, Failure: event.Failure}.CountsAsCircuitFailure()
}

func (h PolicyHooks) append(event AttemptEvent, action, result string) {
	accountID := event.AccountID
	if accountID == "" {
		accountID = "system"
	}
	traceID := event.TraceID
	if traceID == "" {
		traceID = observability.NewID()
	}
	seq := event.Attempt
	ms := int(event.Elapsed.Milliseconds())
	if event.Elapsed > 0 && ms == 0 {
		ms = 1
	}
	entry := usage.Entry{
		TraceID:    traceID,
		Channel:    h.Channel,
		AccountID:  accountID,
		Action:     action,
		Result:     result,
		UpstreamID: event.UpstreamID,
		AttemptSeq: &seq,
		ElapsedMS:  &ms,
	}
	h.Ledger.Append(entry)
}

func (h PolicyHooks) CanAfford(account AccountSnapshot, request any) bool {
	if h.Meter == nil {
		return true
	}
	view := account.MeterView()
	if quotaMeter, ok := h.Meter.(interface{ UsesQuotaView() bool }); ok && quotaMeter.UsesQuotaView() {
		view = account.QuotaView()
	}
	return h.Meter.CanAfford(view, h.Meter.CostOf(request))
}

func (h PolicyHooks) CircuitOpen() bool {
	if h.Circuit == nil {
		return false
	}
	snap := h.Circuit.Status(h.Channel, h.Resource)
	return snap.State == policy.StateOpen
}

func ClassifyMeterError(meter channels.ChannelMeter, err error) Outcome {
	if err == nil {
		return SuccessOutcome()
	}
	if meter != nil && meter.IsExhausted(err) {
		return ExhaustedOutcome(err.Error())
	}
	return ClassifyError(err)
}

func OutcomeFromProbe(outcome channels.ProbeOutcome, message string) Outcome {
	switch outcome {
	case channels.ProbeOK:
		return SuccessOutcome()
	case channels.ProbeExhausted:
		return ExhaustedOutcome(message)
	case channels.ProbeInvalid:
		return InvalidOutcome(message)
	default:
		return UnavailableOutcome(message)
	}
}

func (a AccountSnapshot) MeterView() map[string]any {
	out := map[string]any{}
	copyScalarField(out, a.Fields, "status")
	copyScalarField(out, a.Fields, "source_type")
	if _, ok := out["status"]; !ok && a.Status != "" {
		out["status"] = a.Status
	}
	if _, ok := out["source_type"]; !ok && a.SourceType != "" {
		out["source_type"] = a.SourceType
	}
	copyScalarField(out, a.Fields, "remaining_credits")
	copyCreditObject(out, a.Fields, "credits")
	copyCreditObject(out, a.Fields, "credits_balance")
	if accountHasCredential(a) {
		out["has_credential"] = true
	}
	// quota 是 ChatGPT 专用余额，不能伪装成 credits。
	return out
}

func accountHasCredential(a AccountSnapshot) bool {
	if a.AccessToken != "" {
		return true
	}
	for _, key := range []string{"access_token", "token", "refresh_token", "cookie"} {
		if value, ok := a.Fields[key]; ok && nonEmptyCredentialValue(value) {
			return true
		}
	}
	return false
}

func nonEmptyCredentialValue(value any) bool {
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed) != ""
	case []any:
		return len(typed) > 0
	case map[string]any:
		return len(typed) > 0
	default:
		return false
	}
}

// QuotaView 是 ChatGPT quota meter 的非凭据视图。
// 它保留 quota 字段，但不携带 access/refresh token、cookie 或其他凭据。
func (a AccountSnapshot) QuotaView() map[string]any {
	out := a.MeterView()
	copyScalarField(out, a.Fields, "quota")
	copyScalarField(out, a.Fields, "current_quota")
	copyScalarField(out, a.Fields, "image_quota_unknown")
	if _, ok := out["quota"]; !ok {
		out["quota"] = a.Quota
	}
	if a.ImageQuotaUnknown {
		out["image_quota_unknown"] = true
	}
	return out
}

// ProbeView 是只读探活边界的私有输入。
// 它只补探活实现所需的 token/cookie，不应写入 ledger、trace 或公共响应。
func (a AccountSnapshot) ProbeView() map[string]any {
	out := a.MeterView()
	if ChannelIDOf(a.SourceType, a.ChannelID) == "chatgpt" {
		out = a.QuotaView()
	}
	copyPrivateCredentialField(out, a.Fields, "access_token")
	copyPrivateCredentialField(out, a.Fields, "cookie")
	if _, ok := out["access_token"]; !ok && a.AccessToken != "" {
		out["access_token"] = a.AccessToken
	}
	return out
}

// ProviderView 是渠道 provider 的私有凭据绑定。
// 只保留 ChatGPT/transport 需要的凭据、代理、指纹和 Firefly cookie，禁止透传未知 raw Fields。
func (a AccountSnapshot) ProviderView() map[string]any {
	out := map[string]any{}
	for _, key := range []string{
		"token", "refresh_token", "proxy",
		"user-agent", "user_agent", "impersonate", "oai-device-id", "device_id",
		"oai-session-id", "session_id", "sec-ch-ua", "sec-ch-ua-mobile", "sec-ch-ua-platform",
	} {
		copyCredentialField(out, a.Fields, key)
	}
	copyCredentialField(out, a.Fields, "access_token")
	copyPrivateCredentialField(out, a.Fields, "cookie")
	if fp, ok := credentialFingerprint(a.Fields); ok {
		out["fp"] = fp
	}
	if _, ok := out["access_token"]; !ok && a.AccessToken != "" {
		out["access_token"] = a.AccessToken
	}
	return out
}

func copyScalarField(out, fields map[string]any, key string) {
	value, ok := fields[key]
	if !ok {
		return
	}
	if value, ok := publicScalar(value); ok {
		out[key] = value
	}
}

func copyCredentialField(out, fields map[string]any, key string) {
	value, ok := fields[key].(string)
	if ok && strings.TrimSpace(value) != "" {
		out[key] = value
	}
}

func copyPrivateCredentialField(out, fields map[string]any, key string) {
	value, ok := fields[key]
	if !ok {
		return
	}
	if key != "cookie" {
		copyCredentialField(out, fields, key)
		return
	}
	if copied, ok := clonePrivateCredential(value); ok {
		out[key] = copied
	}
}

func clonePrivateCredential(value any) (any, bool) {
	switch typed := value.(type) {
	case string:
		if strings.TrimSpace(typed) == "" {
			return nil, false
		}
		return typed, true
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			copied, ok := clonePrivateCredential(item)
			if !ok {
				return nil, false
			}
			out[i] = copied
		}
		return out, len(out) > 0
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			if key != "cookies" && key != "cookie" && key != "name" && key != "value" {
				continue
			}
			copied, ok := clonePrivateCredential(item)
			if !ok {
				continue
			}
			out[key] = copied
		}
		return out, len(out) > 0
	default:
		return nil, false
	}
}

func publicScalar(value any) (any, bool) {
	switch value.(type) {
	case string, bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64, json.Number:
		return value, true
	default:
		return nil, false
	}
}

func copyCreditObject(out, fields map[string]any, key string) {
	value, ok := fields[key].(map[string]any)
	if !ok {
		return
	}
	credit := map[string]any{}
	for _, child := range []string{"remaining", "available"} {
		if item, exists := value[child]; exists {
			if item, ok := publicScalar(item); ok {
				credit[child] = item
			}
		}
	}
	if len(credit) > 0 {
		out[key] = credit
	}
}

func credentialFingerprint(fields map[string]any) (map[string]any, bool) {
	value, ok := fields["fp"].(map[string]any)
	if !ok {
		return nil, false
	}
	out := map[string]any{}
	for _, key := range []string{
		"user-agent", "user_agent", "impersonate", "oai-device-id", "device_id",
		"oai-session-id", "session_id", "sec-ch-ua", "sec-ch-ua-mobile", "sec-ch-ua-platform",
	} {
		if item, exists := value[key]; exists {
			if item, ok := publicScalar(item); ok {
				out[key] = item
			}
		}
	}
	return out, len(out) > 0
}
