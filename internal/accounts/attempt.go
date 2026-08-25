package accounts

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/observability"
)

type AttemptRequest struct {
	Select      SelectOptions
	MaxAttempts int
	TraceID     string
	Hook        func(AttemptEvent)
	// CanAfford 在选中账号后、invoke provider 前调用；返回 false 表示该账号本地余额
	// 不足以支付已知成本，直接按额度耗尽轮换，不发起 provider。nil 时跳过预筛。
	CanAfford func(account AccountSnapshot) bool
}

type AttemptEvent struct {
	Stage      string
	Attempt    int
	TraceID    string
	AccountID  string
	LeaseID    uint64
	Kind       OutcomeKind
	Message    string
	Elapsed    time.Duration
	Failure    FailureScope
	UpstreamID string
}

type AttemptResult struct {
	Reservation Reservation
	AccountID   string
	TraceID     string
	Attempts    int
	Outcome     Outcome
	Value       any
	Err         error
}

type ExecuteFunc func(ctx context.Context, res Reservation, account AccountSnapshot) (any, Outcome, error)

type invokeResult struct {
	value   any
	outcome Outcome
	err     error
}

type Runner struct {
	Pool *Pool
}

func NewRunner(pool *Pool) *Runner {
	return &Runner{Pool: pool}
}

func (r *Runner) Run(ctx context.Context, req AttemptRequest, exec ExecuteFunc) (AttemptResult, error) {
	if r == nil || r.Pool == nil {
		return AttemptResult{}, errors.New("attempt runner has no pool")
	}
	if exec == nil {
		return AttemptResult{}, errors.New("attempt callback is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	maxAttempts := req.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 8
	}
	selectOpts := req.Select
	selectOpts.Wait = true
	if selectOpts.WaitEvery <= 0 {
		selectOpts.WaitEvery = 10 * time.Millisecond
	}

	excluded := append([]string(nil), selectOpts.Filter.ExcludeIDs...)
	traceID := strings.TrimSpace(req.TraceID)
	if traceID == "" {
		traceID = observability.NewID()
	}
	var last AttemptResult
	sawExhausted := false
	sawUnavailable := false

	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			outcome := ClassifyError(err)
			r.emit(req.Hook, AttemptEvent{
				Stage:   "cancel",
				Attempt: attempt,
				TraceID: traceID,
				Kind:    outcome.Kind,
				Message: err.Error(),
				Failure: outcome.Failure,
			})
			return AttemptResult{Attempts: attempt - 1, TraceID: traceID, Outcome: outcome, Err: err}, err
		}

		selectOpts.Filter.ExcludeIDs = excluded
		res, err := r.Pool.Select(ctx, selectOpts)
		if err != nil {
			outcome := ClassifyError(err)
			switch {
			case errors.Is(err, ErrQuotaExhausted):
				sawExhausted = true
			case errors.Is(err, ErrNoSelectableAccount) && sawExhausted && !sawUnavailable:
				// 所有候选账号都已因额度耗尽被排除/标限流；保持额度耗尽语义，
				// 而不是退化成「无可用账号」的 503。
				err = ErrQuotaExhausted
				outcome = ExhaustedOutcome(err.Error())
			default:
				sawUnavailable = true
			}
			r.emit(req.Hook, AttemptEvent{
				Stage:   "select",
				Attempt: attempt,
				TraceID: traceID,
				Kind:    outcome.Kind,
				Message: err.Error(),
				Failure: outcome.Failure,
			})
			last = AttemptResult{Attempts: attempt, TraceID: traceID, Outcome: outcome, Err: err}
			break
		}

		r.emit(req.Hook, AttemptEvent{
			Stage:     "reserve",
			Attempt:   attempt,
			TraceID:   traceID,
			AccountID: res.AccountID,
			LeaseID:   res.LeaseID,
		})

		if req.CanAfford != nil {
			candidate, _ := r.Pool.repo.Get(res.AccountID)
			if !req.CanAfford(candidate) {
				outcome := ExhaustedOutcome("insufficient quota: local balance cannot afford known cost")
				// 本地余额预筛不是上游失败，不应计入熔断 failCount。
				outcome.Failure = FailureClient
				r.Pool.ApplyOutcome(res, outcome)
				r.emit(req.Hook, AttemptEvent{
					Stage:      "complete",
					Attempt:    attempt,
					TraceID:    traceID,
					AccountID:  res.AccountID,
					LeaseID:    res.LeaseID,
					Kind:       outcome.Kind,
					Message:    outcome.Message,
					Failure:    outcome.Failure,
					UpstreamID: outcome.UpstreamID,
				})
				sawExhausted = true
				last = AttemptResult{Attempts: attempt, TraceID: traceID, AccountID: res.AccountID, Outcome: outcome}
				excluded = append(excluded, res.AccountID)
				continue
			}
		}

		started := time.Now()
		invoked := r.invoke(ctx, res, exec)
		elapsed := time.Since(started)
		outcome := invoked.outcome
		if invoked.err != nil && outcome.Kind == "" {
			outcome = ClassifyError(invoked.err)
		}
		if outcome.Kind == "" {
			outcome = SuccessOutcome()
		}
		execErr := invoked.err
		if ctx.Err() != nil {
			outcome, execErr = preferClientOutcome(ctx, outcome, execErr)
		}
		if execErr == nil && outcome.Kind != OutcomeSuccess {
			execErr = outcomeError(outcome)
		}
		r.Pool.ApplyOutcome(res, outcome)
		r.emit(req.Hook, AttemptEvent{
			Stage:      "complete",
			Attempt:    attempt,
			TraceID:    traceID,
			AccountID:  res.AccountID,
			LeaseID:    res.LeaseID,
			Kind:       outcome.Kind,
			Message:    outcome.Message,
			Elapsed:    elapsed,
			Failure:    outcome.Failure,
			UpstreamID: outcome.UpstreamID,
		})

		last = AttemptResult{
			Reservation: res,
			AccountID:   res.AccountID,
			TraceID:     traceID,
			Attempts:    attempt,
			Outcome:     outcome,
			Value:       invoked.value,
			Err:         execErr,
		}
		if outcome.Kind == OutcomeSuccess {
			return last, nil
		}
		if outcome.Kind == OutcomeExhausted {
			sawExhausted = true
		} else {
			sawUnavailable = true
		}
		if outcome.Kind == OutcomeCanceled {
			return last, last.Err
		}
		if !outcome.Rotate && !outcome.Retryable {
			return last, last.Err
		}
		excluded = append(excluded, res.AccountID)
	}

	if last.Err == nil {
		if sawExhausted && !sawUnavailable {
			last.Err = ErrQuotaExhausted
			last.Outcome = ExhaustedOutcome(last.Err.Error())
		} else {
			last.Err = ErrNoSelectableAccount
			last.Outcome = UnavailableOutcome(last.Err.Error())
		}
	}
	last.TraceID = traceID
	return last, last.Err
}

func (r *Runner) invoke(ctx context.Context, res Reservation, exec ExecuteFunc) invokeResult {
	account, _ := r.Pool.repo.Get(res.AccountID)
	done := make(chan invokeResult, 1)
	go func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				err := errors.New(shortPanicMessage(recovered))
				done <- invokeResult{err: err, outcome: UnavailableOutcome(err.Error())}
			}
		}()
		value, outcome, err := exec(ctx, res, account)
		done <- invokeResult{value: value, outcome: outcome, err: err}
	}()
	return <-done
}

func (r *Runner) emit(hook func(AttemptEvent), event AttemptEvent) {
	if hook == nil {
		return
	}
	hook(event)
}

func outcomeError(outcome Outcome) error {
	if outcome.Message != "" {
		return errors.New(outcome.Message)
	}
	return errors.New(string(outcome.Kind))
}
