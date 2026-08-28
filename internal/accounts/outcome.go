package accounts

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

type OutcomeKind string

const (
	OutcomeSuccess     OutcomeKind = "success"
	OutcomeRetryable   OutcomeKind = "retryable"
	OutcomeUnavailable OutcomeKind = "unavailable"
	OutcomeExhausted   OutcomeKind = "exhausted"
	OutcomeInvalid     OutcomeKind = "invalid"
	OutcomeCanceled    OutcomeKind = "canceled"
	OutcomeTimeout     OutcomeKind = "timeout"
)

// FailureScope 区分客户端取消/截止 与 上游超时，避免熔断把用户断开当故障。
type FailureScope string

const (
	FailureNone     FailureScope = ""
	FailureClient   FailureScope = "client"
	FailureUpstream FailureScope = "upstream"
)

type Transition struct {
	Status            string
	Quota             *int
	ImageQuotaUnknown *bool
	MarkChecked       bool
	// MarkAttempted 置位时写 last_remote_check_attempt_at（对齐 Python
	// _record_remote_check_error / _record_refresh_success 的 attempt 痕迹）。
	MarkAttempted bool
	LastEvent     string
	LastResult    string
	// LastError 非 nil 时写 last_remote_check_error（含空串=清除）与
	// last_remote_check_error_at。nil 表示不触碰 error 字段。
	LastError *string
}

func (t Transition) Noop() bool {
	return t == Transition{}
}

type Outcome struct {
	Kind       OutcomeKind
	Retryable  bool
	Rotate     bool
	Message    string
	Failure    FailureScope
	UpstreamID string
	Transition Transition
}

func (o Outcome) WithUpstreamID(id string) Outcome {
	o.UpstreamID = strings.TrimSpace(id)
	return o
}

func SuccessOutcome() Outcome {
	return Outcome{
		Kind: OutcomeSuccess,
		Transition: Transition{
			MarkChecked: true,
			LastEvent:   "attempt",
			LastResult:  "ok",
		},
	}
}

func RetryableOutcome(message string) Outcome {
	return Outcome{
		Kind:      OutcomeRetryable,
		Retryable: true,
		Rotate:    true,
		Message:   message,
		Failure:   FailureUpstream,
		Transition: Transition{
			LastEvent:  "attempt",
			LastResult: "retryable",
		},
	}
}

func UnavailableOutcome(message string) Outcome {
	return Outcome{
		Kind:      OutcomeUnavailable,
		Retryable: true,
		Rotate:    true,
		Message:   message,
		Failure:   FailureUpstream,
		Transition: Transition{
			LastEvent:  "attempt",
			LastResult: "unavailable",
		},
	}
}

func ExhaustedOutcome(message string) Outcome {
	zero := 0
	unknown := false
	return Outcome{
		Kind:    OutcomeExhausted,
		Rotate:  true,
		Message: message,
		Failure: FailureUpstream,
		Transition: Transition{
			Status:            StatusLimited,
			Quota:             &zero,
			ImageQuotaUnknown: &unknown,
			MarkChecked:       true,
			LastEvent:         "attempt",
			LastResult:        "exhausted",
		},
	}
}

func InvalidOutcome(message string) Outcome {
	zero := 0
	return Outcome{
		Kind:    OutcomeInvalid,
		Rotate:  true,
		Message: message,
		Failure: FailureUpstream,
		Transition: Transition{
			Status:      StatusAbnormal,
			Quota:       &zero,
			MarkChecked: true,
			LastEvent:   "attempt",
			LastResult:  "invalid",
		},
	}
}

func CanceledOutcome(message string) Outcome {
	return Outcome{
		Kind:    OutcomeCanceled,
		Message: message,
		Failure: FailureClient,
	}
}

func TimeoutOutcome(message string) Outcome {
	return ClientTimeoutOutcome(message)
}

func ClientTimeoutOutcome(message string) Outcome {
	return Outcome{
		Kind:      OutcomeTimeout,
		Retryable: true,
		Rotate:    true,
		Message:   message,
		Failure:   FailureClient,
	}
}

func UpstreamTimeoutOutcome(message string) Outcome {
	return Outcome{
		Kind:      OutcomeTimeout,
		Retryable: true,
		Rotate:    true,
		Message:   message,
		Failure:   FailureUpstream,
		Transition: Transition{
			LastEvent:  "attempt",
			LastResult: "timeout",
		},
	}
}

func ClassifyError(err error) Outcome {
	if err == nil {
		return SuccessOutcome()
	}
	switch {
	case errors.Is(err, context.Canceled):
		return CanceledOutcome(err.Error())
	case errors.Is(err, context.DeadlineExceeded):
		return ClientTimeoutOutcome(err.Error())
	case errors.Is(err, ErrQuotaExhausted):
		return ExhaustedOutcome(err.Error())
	case errors.Is(err, ErrNoSelectableAccount), errors.Is(err, ErrPoolClosed):
		return UnavailableOutcome(err.Error())
	default:
		return UnavailableOutcome(err.Error())
	}
}

func preferClientOutcome(ctx context.Context, outcome Outcome, execErr error) (Outcome, error) {
	if ctx == nil || ctx.Err() == nil {
		return outcome, execErr
	}
	return ClassifyError(ctx.Err()), ctx.Err()
}

func (o Outcome) CountsAsCircuitFailure() bool {
	if o.Kind == OutcomeSuccess || o.Kind == OutcomeCanceled {
		return false
	}
	if o.Failure == FailureClient {
		return false
	}
	if o.Failure == FailureUpstream {
		return true
	}
	// 未标 scope 时：timeout 默认客户端；其余失败按上游计。
	return o.Kind != OutcomeTimeout
}

func ApplyTransition(account AccountSnapshot, transition Transition, now time.Time) AccountSnapshot {
	if transition.Status != "" {
		account.Status = NormalizeStatus(transition.Status)
	}
	if transition.Quota != nil {
		account.Quota = *transition.Quota
		if account.Quota < 0 {
			account.Quota = 0
		}
	}
	if transition.ImageQuotaUnknown != nil {
		account.ImageQuotaUnknown = *transition.ImageQuotaUnknown
	}
	if transition.MarkChecked && !now.IsZero() {
		account.LastRemoteChecked = now.UTC()
	}
	if account.Fields == nil {
		account.Fields = map[string]any{}
	}
	if transition.MarkAttempted && !now.IsZero() {
		account.Fields["last_remote_check_attempt_at"] = now.UTC().Format(time.RFC3339Nano)
	}
	if transition.LastEvent != "" {
		account.Fields["last_remote_check_event"] = transition.LastEvent
	}
	if transition.LastResult != "" {
		account.Fields["last_remote_check_result"] = transition.LastResult
	}
	if transition.LastError != nil {
		account.Fields["last_remote_check_error"] = *transition.LastError
		account.Fields["last_remote_check_error_at"] = now.UTC().Format(time.RFC3339Nano)
	}
	return account
}

func shortPanicMessage(recovered any) string {
	text := fmt.Sprint(recovered)
	if len(text) > 120 {
		text = text[:120]
	}
	return "attempt panic: " + text
}
