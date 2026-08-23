package firefly

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/observability"
)

type Kind string

const (
	KindAuth       Kind = "auth"
	KindQuota      Kind = "quota"
	KindTemporary  Kind = "temporary"
	KindRequest    Kind = "request"
	KindValidation Kind = "validation"
)

type Error struct {
	Kind       Kind
	Status     int
	Message    string
	UpstreamID string
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	msg := strings.TrimSpace(e.Message)
	if msg == "" {
		msg = string(e.Kind)
	}
	return msg
}

func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	switch e.Kind {
	case KindQuota:
		return channels.ErrCreditsExhausted
	default:
		return nil
	}
}

func NewError(kind Kind, status int, message string) *Error {
	return &Error{
		Kind:    kind,
		Status:  status,
		Message: redactDiagnostic(message),
	}
}

func (e *Error) WithUpstreamID(id string) *Error {
	if e == nil {
		return nil
	}
	e.UpstreamID = strings.TrimSpace(id)
	return e
}

func AuthError(message string, status int) *Error {
	if status == 0 {
		status = http.StatusUnauthorized
	}
	return NewError(KindAuth, status, message)
}

func QuotaError(message string, status int) *Error {
	if status == 0 {
		status = http.StatusTooManyRequests
	}
	return NewError(KindQuota, status, message)
}

func TemporaryError(message string, status int) *Error {
	if status == 0 {
		status = http.StatusServiceUnavailable
	}
	return NewError(KindTemporary, status, message)
}

func RequestError(message string, status int) *Error {
	if status == 0 {
		status = http.StatusBadRequest
	}
	return NewError(KindRequest, status, message)
}

func ValidationError(message string) *Error {
	return NewError(KindValidation, http.StatusBadRequest, message)
}

func IsRetryableStatus(status int) bool {
	switch status {
	case 429, 451, 500, 502, 503, 504:
		return true
	default:
		return status >= 500
	}
}

func HeaderGet(headers map[string]string, names ...string) string {
	if headers == nil {
		return ""
	}
	lookup := map[string]string{}
	for key, value := range headers {
		lookup[strings.ToLower(strings.TrimSpace(key))] = strings.TrimSpace(value)
	}
	for _, name := range names {
		if value := lookup[strings.ToLower(strings.TrimSpace(name))]; value != "" {
			return value
		}
	}
	return ""
}

func ClassifyHTTP(status int, headers map[string]string, body, context string) *Error {
	safe := redactDiagnostic(fmt.Sprintf("%s: %d %s", context, status, trimBody(body)))
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		if strings.EqualFold(HeaderGet(headers, "x-access-error"), "taste_exhausted") {
			return QuotaError("Adobe quota exhausted for this account", http.StatusTooManyRequests)
		}
		return AuthError(context+": token invalid or expired", status)
	}
	if IsRetryableStatus(status) {
		return TemporaryError(safe, http.StatusServiceUnavailable)
	}
	return RequestError(safe, status)
}

func Classify(err error) accounts.Outcome {
	if err == nil {
		return accounts.SuccessOutcome()
	}
	if errors.Is(err, context.Canceled) {
		return accounts.CanceledOutcome(err.Error())
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return accounts.ClientTimeoutOutcome(err.Error())
	}
	var ferr *Error
	if errors.As(err, &ferr) {
		outcome := accounts.Outcome{Message: ferr.Error(), Failure: accounts.FailureUpstream, UpstreamID: ferr.UpstreamID}
		switch ferr.Kind {
		case KindAuth:
			return accounts.InvalidOutcome(ferr.Error()).WithUpstreamID(ferr.UpstreamID)
		case KindQuota:
			return accounts.ExhaustedOutcome(ferr.Error()).WithUpstreamID(ferr.UpstreamID)
		case KindTemporary:
			return accounts.UnavailableOutcome(ferr.Error()).WithUpstreamID(ferr.UpstreamID)
		case KindRequest, KindValidation:
			outcome.Kind = accounts.OutcomeUnavailable
			outcome.Retryable = false
			outcome.Rotate = false
			outcome.Transition = accounts.Transition{LastEvent: "attempt", LastResult: "request"}
			return outcome
		}
	}
	if channels.IsCreditsExhausted(err) {
		return accounts.ExhaustedOutcome(err.Error())
	}
	return accounts.ClassifyError(err)
}

func ProbeFromError(err error) channels.ProbeOutcome {
	if err == nil {
		return channels.ProbeOK
	}
	var ferr *Error
	if errors.As(err, &ferr) {
		switch ferr.Kind {
		case KindAuth, KindValidation:
			return channels.ProbeInvalid
		case KindQuota:
			return channels.ProbeExhausted
		default:
			return channels.ProbeUnreachable
		}
	}
	text := strings.ToLower(err.Error())
	if strings.Contains(text, "cookie is required") ||
		strings.Contains(text, "empty access token") ||
		strings.Contains(text, "missing account id") ||
		strings.Contains(text, "missing access_token") {
		return channels.ProbeInvalid
	}
	if strings.Contains(text, "taste_exhausted") || strings.Contains(text, "quota exhausted") {
		return channels.ProbeExhausted
	}
	return channels.ProbeUnreachable
}

func HTTPStatus(err error) int {
	var ferr *Error
	if errors.As(err, &ferr) {
		switch ferr.Kind {
		case KindQuota:
			return http.StatusTooManyRequests
		case KindAuth:
			return http.StatusUnauthorized
		case KindTemporary:
			return http.StatusServiceUnavailable
		case KindRequest, KindValidation:
			if ferr.Status > 0 {
				return ferr.Status
			}
			return http.StatusBadRequest
		}
		if ferr.Status > 0 {
			return ferr.Status
		}
	}
	outcome := Classify(err)
	switch outcome.Kind {
	case accounts.OutcomeExhausted:
		return http.StatusTooManyRequests
	case accounts.OutcomeInvalid:
		return http.StatusUnauthorized
	case accounts.OutcomeUnavailable, accounts.OutcomeRetryable, accounts.OutcomeTimeout:
		return http.StatusServiceUnavailable
	default:
		return http.StatusBadGateway
	}
}

func redactDiagnostic(value string) string {
	return observability.RedactAuth(value, 300)
}

func trimBody(body string) string {
	text := strings.TrimSpace(body)
	if len(text) > 300 {
		text = text[:300]
	}
	return text
}
