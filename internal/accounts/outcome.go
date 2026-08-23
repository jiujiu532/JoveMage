package accounts

import (
	"context"
	"errors"
	"fmt"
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

type Transition struct {
	Status            string
	Quota             *int
	ImageQuotaUnknown *bool
	MarkChecked       bool
	LastEvent         string
	LastResult        string
}

func (t Transition) Noop() bool {
	return t == Transition{}
}

type Outcome struct {
	Kind       OutcomeKind
	Retryable  bool
	Rotate     bool
	Message    string
	Transition Transition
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
	}
}

func TimeoutOutcome(message string) Outcome {
	return Outcome{
		Kind:      OutcomeTimeout,
		Retryable: true,
		Rotate:    true,
		Message:   message,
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
		return TimeoutOutcome(err.Error())
	case errors.Is(err, ErrQuotaExhausted):
		return ExhaustedOutcome(err.Error())
	case errors.Is(err, ErrNoSelectableAccount), errors.Is(err, ErrPoolClosed):
		return UnavailableOutcome(err.Error())
	default:
		return UnavailableOutcome(err.Error())
	}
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
	if transition.LastEvent != "" {
		account.Fields["last_remote_check_event"] = transition.LastEvent
	}
	if transition.LastResult != "" {
		account.Fields["last_remote_check_result"] = transition.LastResult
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
