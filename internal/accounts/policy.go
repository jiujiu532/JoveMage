package accounts

import (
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
	return h.Meter.CanAfford(account.MeterView(), h.Meter.CostOf(request))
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
	out := cloneMap(a.Fields)
	if out == nil {
		out = map[string]any{}
	}
	if _, ok := out["access_token"]; !ok && a.AccessToken != "" {
		out["access_token"] = a.AccessToken
	}
	if _, ok := out["status"]; !ok && a.Status != "" {
		out["status"] = a.Status
	}
	if _, ok := out["source_type"]; !ok && a.SourceType != "" {
		out["source_type"] = a.SourceType
	}
	// 只暴露 credits 明确字段。ChatGPT quota 不得伪装成 credits。
	delete(out, "quota")
	return out
}
