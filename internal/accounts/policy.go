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

// MeterView 返回白名单非敏感计量视图：严禁包含 access_token、session_token、refresh_token、
// cookie、proxy、密码、API Key 或未知原始字段。
func (a AccountSnapshot) MeterView() map[string]any {
	out := map[string]any{}
	copyScalarField(out, a.Fields, "status")
	copyScalarField(out, a.Fields, "source_type")
	if a.Status != "" {
		out["status"] = a.Status
	}
	if a.SourceType != "" {
		out["source_type"] = a.SourceType
	}
	copyScalarField(out, a.Fields, "remaining_credits")
	copyCreditObject(out, a.Fields, "credits")
	copyCreditObject(out, a.Fields, "credits_balance")
	if accountHasCredential(a) {
		out["has_credential"] = true
	}
	return out
}

func accountHasCredential(a AccountSnapshot) bool {
	if strings.TrimSpace(a.AccessToken) != "" {
		return true
	}
	if rawSessionToken(a.Fields) != "" {
		return true
	}
	if cookie := rawCookie(a.Fields); cookie != nil && nonEmptyCredentialValue(cookie) {
		return true
	}
	for _, key := range []string{"access_token", "session_token", "sessionToken", "token", "refresh_token", "cookie", "cookies"} {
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

// QuotaView 是配额计量器的非凭据视图。
// 严格以 AccountSnapshot 的类型化 Quota 与 ImageQuotaUnknown 为权威值，
// 确保已知零值（Quota == 0 && !ImageQuotaUnknown）始终保持为 0，绝不被 Fields 中的旧正数覆盖或误当成未知。
func (a AccountSnapshot) QuotaView() map[string]any {
	out := a.MeterView()
	copyScalarField(out, a.Fields, "current_quota")
	quota := a.Quota
	if quota < 0 {
		quota = 0
	}
	out["quota"] = quota
	if a.ImageQuotaUnknown {
		out["image_quota_unknown"] = true
	} else if _, hadRaw := a.Fields["image_quota_unknown"]; hadRaw {
		out["image_quota_unknown"] = false
	}
	return out
}

// ProbeView 是只读额度/可用性探活边界的私密输入。
// 安全传递探活所需的 access_token、session_token、cookie、cf_clearance、client_id、is_codex、
// chatgpt_account_id、account_id（非凭据形态）、plan_type 及账号绑定 proxy，绝不可写入日志或公开响应。
func (a AccountSnapshot) ProbeView() map[string]any {
	out := a.MeterView()
	if ChannelIDOf(a.SourceType, a.ChannelID) == "chatgpt" {
		out = a.QuotaView()
	}
	if a.ChannelID != "" {
		out["channel_id"] = a.ChannelID
	} else {
		copyScalarField(out, a.Fields, "channel_id")
	}
	for _, key := range []string{"require_proxy", "requireProxy", "group_id", "account_group_id", "group"} {
		copyScalarField(out, a.Fields, key)
	}
	for _, key := range []string{"user-agent", "user_agent", "cf_clearance"} {
		copyCredentialField(out, a.Fields, key)
	}
	attachAccountIdentityFields(out, a)
	copyPrivateCredentialField(out, a.Fields, "access_token")
	copyCredentialField(out, a.Fields, "proxy")
	if sessionTok := rawSessionToken(a.Fields); sessionTok != "" {
		out["session_token"] = sessionTok
	}
	if cookie := rawCookie(a.Fields); cookie != nil {
		if copied, ok := clonePrivateCredential(cookie); ok {
			out["cookie"] = copied
		}
	}
	if fp, ok := credentialFingerprint(a.Fields); ok {
		out["fp"] = fp
	}
	if _, ok := out["access_token"]; !ok && a.AccessToken != "" {
		out["access_token"] = a.AccessToken
	}
	return out
}

// ProviderView 是渠道 provider 的私有凭据绑定。
// 只保留保留渠道（ChatGPT / Vivify / igly）与传输层所需的凭据（access_token / session_token / cookie / refresh_token / cf_clearance）、
// 账号身份与线路元数据（client_id / is_codex / chatgpt_account_id / 非 JWT 的 account_id / plan_type）、
// 线路与代理属性及请求指纹，禁止透传未知 raw Fields 或似 JWT 的原始 account_id。
func (a AccountSnapshot) ProviderView() map[string]any {
	out := map[string]any{}
	if a.SourceType != "" {
		out["source_type"] = a.SourceType
	} else {
		copyScalarField(out, a.Fields, "source_type")
	}
	if a.ChannelID != "" {
		out["channel_id"] = a.ChannelID
	} else {
		copyScalarField(out, a.Fields, "channel_id")
	}
	for _, key := range []string{"line", "require_proxy", "requireProxy", "group_id", "account_group_id", "group"} {
		copyScalarField(out, a.Fields, key)
	}
	for _, key := range []string{
		"token", "refresh_token", "proxy", "cf_clearance",
		"user-agent", "user_agent", "impersonate", "oai-device-id", "device_id",
		"oai-session-id", "session_id", "sec-ch-ua", "sec-ch-ua-mobile", "sec-ch-ua-platform",
	} {
		copyCredentialField(out, a.Fields, key)
	}
	attachAccountIdentityFields(out, a)
	copyCredentialField(out, a.Fields, "access_token")
	if sessionTok := rawSessionToken(a.Fields); sessionTok != "" {
		out["session_token"] = sessionTok
	}
	if cookie := rawCookie(a.Fields); cookie != nil {
		if copied, ok := clonePrivateCredential(cookie); ok {
			out["cookie"] = copied
		}
	}
	if fp, ok := credentialFingerprint(a.Fields); ok {
		out["fp"] = fp
	}
	if _, ok := out["access_token"]; !ok && a.AccessToken != "" {
		out["access_token"] = a.AccessToken
	}
	return out
}

// attachAccountIdentityFields 向 ProviderView / ProbeView 显式放行安全的账号元数据：
// client_id、is_codex、chatgpt_account_id、非凭据形态的 account_id 与 plan_type。
func attachAccountIdentityFields(out map[string]any, a AccountSnapshot) {
	token := strings.TrimSpace(a.AccessToken)
	if token == "" && a.Fields != nil {
		token = strings.TrimSpace(asString(a.Fields["access_token"]))
	}
	explicitLine := strings.ToLower(strings.TrimSpace(mapString(a.Fields, "line")))
	hasExplicitLine := explicitLine == "web" || explicitLine == "codex"
	isCodex, clientID, claims, hasClaims := resolveCodexMetadata(token, a.SourceType, a.ChannelID, a.Fields)
	if !hasExplicitLine && !(hasClaims && claims.ClientID != "") {
		isCodex = a.IsCodex || isCodex
	}
	out["is_codex"] = isCodex

	if clientID != "" && !looksLikeCredentialID(clientID) {
		out["client_id"] = clientID
	} else if rawCID := strings.TrimSpace(mapString(a.Fields, "client_id")); rawCID != "" && !looksLikeCredentialID(rawCID) {
		out["client_id"] = rawCID
	}

	wsID := strings.TrimSpace(mapString(a.Fields, "chatgpt_account_id"))
	if wsID == "" && hasClaims {
		wsID = claims.ChatGPTAccountID
	}
	if wsID != "" && !looksLikeCredentialID(wsID) {
		out["chatgpt_account_id"] = wsID
	}

	if accID := strings.TrimSpace(mapString(a.Fields, "account_id")); accID != "" && !looksLikeCredentialID(accID) {
		out["account_id"] = accID
	}

	planType := firstNonEmptyTrim(
		mapString(a.Fields, "plan_type"),
		a.PlanType,
		mapString(a.Fields, "type"),
		claims.PlanType,
	)
	if planType != "" {
		out["plan_type"] = planType
	}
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
