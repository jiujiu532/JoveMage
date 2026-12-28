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
	OutcomeSuccess              OutcomeKind = "success"
	OutcomeRetryable            OutcomeKind = "retryable"
	OutcomeUnavailable          OutcomeKind = "unavailable"
	OutcomeExhausted            OutcomeKind = "exhausted"
	OutcomeInvalid              OutcomeKind = "invalid"
	OutcomeCanceled             OutcomeKind = "canceled"
	OutcomeTimeout              OutcomeKind = "timeout"
	OutcomeRejected             OutcomeKind = "rejected"
	OutcomeVerificationRequired OutcomeKind = "verification_required"
	OutcomeRateLimited          OutcomeKind = "rate_limited"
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
	// MarkAttempted 置位时写 last_remote_check_attempt_at。
	MarkAttempted bool
	LastEvent     string
	LastResult    string
	// LastError 非 nil 时写 last_remote_check_error（含空串=清除）与 last_remote_check_error_at。
	LastError *string
	// RestoreAt 非空时写入 restore_at（如额度耗尽后的预计重置时间）。
	RestoreAt string

	// 运行时分级限制（与持久 Status 解耦）
	ImageCooldown        time.Duration
	UploadCooldown       time.Duration
	VerificationRequired *bool
	VerificationReason   string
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

// RejectedOutcome 表示上游明确拒绝请求（如内容安全拦截、参数非法、未授权能力）：
// 严禁自动重试或换号重提（Retryable=false, Rotate=false），且不计入渠道传输熔断器。
func RejectedOutcome(message string) Outcome {
	safe := SanitizeReason(firstNonEmptyTrim(message, "request rejected by upstream"))
	return Outcome{
		Kind:      OutcomeRejected,
		Retryable: false,
		Rotate:    false,
		Message:   safe,
		Failure:   FailureClient,
		Transition: Transition{
			LastEvent:  "attempt",
			LastResult: "rejected",
		},
	}
}

// VerificationRequiredOutcome 表示上游要求人工验证（如 Turnstile / Arkose / 403 challenge）：
// 严禁自动重试或换号绕过（Retryable=false, Rotate=false），并将该账号置入待人工验证暂停状态（不篡改持久禁用状态）。
func VerificationRequiredOutcome(message string) Outcome {
	paused := true
	safe := SanitizeReason(firstNonEmptyTrim(message, "human verification required"))
	return Outcome{
		Kind:      OutcomeVerificationRequired,
		Retryable: false,
		Rotate:    false,
		Message:   safe,
		Failure:   FailureUpstream,
		Transition: Transition{
			LastEvent:            "attempt",
			LastResult:           "verification_required",
			VerificationRequired: &paused,
			VerificationReason:   safe,
		},
	}
}

// RateLimitedOutcome 表示上游返回明确限流：必须遵守等待时间，严禁自动换号或重提绕过（Retryable=false, Rotate=false）。
func RateLimitedOutcome(message string, retryAfter time.Duration) Outcome {
	if retryAfter <= 0 {
		retryAfter = 30 * time.Second
	}
	safe := SanitizeReason(firstNonEmptyTrim(message, "upstream rate limit exceeded"))
	return Outcome{
		Kind:      OutcomeRateLimited,
		Retryable: false,
		Rotate:    false,
		Message:   safe,
		Failure:   FailureUpstream,
		Transition: Transition{
			LastEvent:     "attempt",
			LastResult:    "rate_limited",
			ImageCooldown: retryAfter,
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

// CountsAsCircuitFailure 判断一次执行结果是否应计入渠道级传输熔断器连续失败次数。
// 单个账号额度耗尽（Exhausted）、明确拒绝（Rejected）、要求人工验证（VerificationRequired）及限流（RateLimited）
// 均属于业务或单号策略反馈，不得误触发整个渠道熔断跳闸（R7）。
func (o Outcome) CountsAsCircuitFailure() bool {
	switch o.Kind {
	case OutcomeSuccess, OutcomeCanceled, OutcomeExhausted,
		OutcomeRejected, OutcomeVerificationRequired, OutcomeRateLimited:
		return false
	}
	if o.Failure == FailureClient {
		return false
	}
	if o.Failure == FailureUpstream {
		return true
	}
	return o.Kind != OutcomeTimeout
}

func ApplyTransition(account AccountSnapshot, transition Transition, now time.Time) AccountSnapshot {
	if !now.IsZero() {
		now = now.UTC()
	}
	if transition.Status != "" {
		account.Status = NormalizeStatus(transition.Status)
	}
	if transition.Quota != nil {
		account.Quota = *transition.Quota
		if account.Quota < 0 {
			account.Quota = 0
		}
		if account.Fields != nil {
			if _, hasCredits := account.Fields["remaining_credits"]; hasCredits {
				account.Fields["remaining_credits"] = account.Quota
			}
		}
	}
	if transition.ImageQuotaUnknown != nil {
		account.ImageQuotaUnknown = *transition.ImageQuotaUnknown
	}
	if transition.MarkChecked && !now.IsZero() {
		account.LastRemoteChecked = now
	}
	if transition.ImageCooldown > 0 && !now.IsZero() {
		until := now.Add(transition.ImageCooldown)
		if until.After(account.ImageCooldownUntil) {
			account.ImageCooldownUntil = until
		}
		account.ImageCooldownSetAt = now
	}
	if transition.UploadCooldown > 0 && !now.IsZero() {
		until := now.Add(transition.UploadCooldown)
		if until.After(account.UploadCooldownUntil) {
			account.UploadCooldownUntil = until
		}
		account.UploadCooldownSetAt = now
	}
	if account.Fields == nil {
		account.Fields = map[string]any{}
	}
	if transition.VerificationRequired != nil {
		if *transition.VerificationRequired {
			account.VerificationRequired = true
			account.VerificationReason = SanitizeReason(firstNonEmptyTrim(transition.VerificationReason, "human verification required"))
			if !now.IsZero() {
				account.VerificationSetAt = now
			}
			account.Fields["verification_required"] = true
			account.Fields["verification_reason"] = account.VerificationReason
			if !account.VerificationSetAt.IsZero() {
				account.Fields["verification_set_at"] = account.VerificationSetAt.UTC().Format(time.RFC3339Nano)
			}
		} else {
			account.VerificationRequired = false
			account.VerificationReason = ""
			account.VerificationSetAt = time.Time{}
			delete(account.Fields, "verification_required")
			delete(account.Fields, "verification_reason")
			delete(account.Fields, "verification_set_at")
		}
	}
	if strings.TrimSpace(transition.RestoreAt) != "" {
		account.Fields["restore_at"] = strings.TrimSpace(transition.RestoreAt)
	} else if transition.LastResult == "ok" && IsNormalStatus(account.Status) {
		delete(account.Fields, "restore_at")
		delete(account.Fields, "quota_reset_at")
		delete(account.Fields, "rate_limited_until")
		delete(account.Fields, "cooldown_until")
	}
	if transition.MarkAttempted && !now.IsZero() {
		account.Fields["last_remote_check_attempt_at"] = now.Format(time.RFC3339Nano)
	}
	if transition.LastEvent != "" {
		account.Fields["last_remote_check_event"] = transition.LastEvent
	}
	if transition.LastResult != "" {
		account.Fields["last_remote_check_result"] = transition.LastResult
	}
	if transition.LastError != nil {
		account.Fields["last_remote_check_error"] = *transition.LastError
		if !now.IsZero() {
			account.Fields["last_remote_check_error_at"] = now.Format(time.RFC3339Nano)
		}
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
