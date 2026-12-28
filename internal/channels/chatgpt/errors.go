package chatgpt

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/transport"
)

type Kind string

const (
	KindAuth       Kind = "auth"
	KindQuota      Kind = "quota"
	KindTemporary  Kind = "temporary"
	KindRequest    Kind = "request"
	KindValidation Kind = "validation"
	KindBlocked    Kind = "blocked"
	KindRefresh    Kind = "refresh"
)

type Error struct {
	Kind       Kind
	Status     int
	Code       string
	Message    string
	UpstreamID string
	Terminal   bool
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
	if e.Kind == KindQuota {
		return ErrQuotaExhausted
	}
	return nil
}

func (e *Error) StatusCode() int {
	return HTTPStatus(e)
}

func NewError(kind Kind, status int, message string) *Error {
	return &Error{Kind: kind, Status: status, Message: redactDiagnostic(message)}
}

func (e *Error) WithUpstreamID(id string) *Error {
	if e == nil {
		return nil
	}
	e.UpstreamID = strings.TrimSpace(id)
	return e
}

func (e *Error) WithCode(code string) *Error {
	if e == nil {
		return nil
	}
	e.Code = strings.TrimSpace(code)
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

func BlockedError(message string) *Error {
	return NewError(KindBlocked, http.StatusBadRequest, message)
}

func RefreshError(message string, status int, code string, terminal bool) *Error {
	if status == 0 {
		status = http.StatusUnauthorized
	}
	kind := KindRefresh
	if terminal {
		kind = KindAuth
	}
	err := NewError(kind, status, message).WithCode(code)
	err.Terminal = terminal
	return err
}

var (
	ErrQuotaExhausted     = errors.New("quota exhausted")
	ErrRefreshTokenEnded  = errors.New("refresh token is terminal")
	ErrMissingAccessToken = errors.New("access_token is required")
)

var terminalRefreshCodes = map[string]struct{}{
	"invalid_grant":             {},
	"invalid_refresh_token":     {},
	"refresh_token_invalidated": {},
}

func IsRetryableRefreshStatus(status int) bool {
	return status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status >= 500
}

func IsTerminalRefresh(status int, code, description string) bool {
	if IsRetryableRefreshStatus(status) {
		return false
	}
	normalized := strings.ToLower(strings.TrimSpace(code))
	if _, ok := terminalRefreshCodes[normalized]; ok {
		return true
	}
	text := strings.ToLower(description)
	if status >= 400 && status < 500 && strings.Contains(text, "session has ended") {
		return true
	}
	return false
}

func ClassifyHTTP(status int, headers map[string]string, body, context string) *Error {
	// 必须先对完整未截断 body 执行脱敏再截断，避免长错误体在第 300 字节边界劈断 token/JWT 逃脱脱敏。
	safe := redactDiagnostic(fmt.Sprintf("%s: %d %s", context, status, strings.TrimSpace(body)))
	lower := strings.ToLower(body + " " + context)
	if status == http.StatusTooManyRequests || strings.Contains(lower, "insufficient_quota") || strings.Contains(lower, "quota exhausted") {
		return QuotaError(safe, http.StatusTooManyRequests)
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return AuthError(context+": token invalid or expired", status)
	}
	if status == 0 || status >= 500 {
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
	var statusErr *transport.StatusError
	if errors.As(err, &statusErr) {
		// 迁移期 bridge 保留的上游 HTTP 状态：429→额度耗尽、401→invalid、
		// 5xx→暂时不可用。classifyHTTP 返回类型化 *Error 后按既有规则映射。
		classified := ClassifyHTTP(statusErr.StatusCode(), nil, statusErr.Message, "upstream")
		return Classify(classified)
	}
	var cerr *Error
	if errors.As(err, &cerr) {
		switch cerr.Kind {
		case KindAuth, KindRefresh:
			if cerr.Terminal {
				return accounts.InvalidOutcome(cerr.Error()).WithUpstreamID(cerr.UpstreamID)
			}
			if cerr.Kind == KindRefresh {
				return accounts.UnavailableOutcome(cerr.Error()).WithUpstreamID(cerr.UpstreamID)
			}
			return accounts.InvalidOutcome(cerr.Error()).WithUpstreamID(cerr.UpstreamID)
		case KindQuota:
			return accounts.ExhaustedOutcome(cerr.Error()).WithUpstreamID(cerr.UpstreamID)
		case KindTemporary:
			return accounts.UnavailableOutcome(cerr.Error()).WithUpstreamID(cerr.UpstreamID)
		case KindBlocked, KindRequest, KindValidation:
			outcome := accounts.Outcome{
				Kind:       accounts.OutcomeUnavailable,
				Message:    cerr.Error(),
				Failure:    accounts.FailureUpstream,
				UpstreamID: cerr.UpstreamID,
				Transition: accounts.Transition{LastEvent: "attempt", LastResult: "request"},
			}
			return outcome
		}
	}
	if errors.Is(err, ErrQuotaExhausted) {
		return accounts.ExhaustedOutcome(err.Error())
	}
	return accounts.ClassifyError(err)
}

func ProbeFromError(err error) channels.ProbeOutcome {
	if err == nil {
		return channels.ProbeOK
	}
	if statusErr := asStatusError(err); statusErr != nil {
		return ProbeFromError(ClassifyHTTP(statusErr.StatusCode(), nil, statusErr.Message, "probe"))
	}
	var cerr *Error
	if errors.As(err, &cerr) {
		switch cerr.Kind {
		case KindAuth, KindValidation:
			return channels.ProbeInvalid
		case KindQuota:
			return channels.ProbeExhausted
		default:
			return channels.ProbeUnreachable
		}
	}
	text := strings.ToLower(err.Error())
	if strings.Contains(text, "access_token is required") || strings.Contains(text, "missing access_token") {
		return channels.ProbeInvalid
	}
	if strings.Contains(text, "quota exhausted") || strings.Contains(text, "insufficient_quota") {
		return channels.ProbeExhausted
	}
	return channels.ProbeUnreachable
}

func HTTPStatus(err error) int {
	var cerr *Error
	if errors.As(err, &cerr) {
		switch cerr.Kind {
		case KindQuota:
			return http.StatusTooManyRequests
		case KindAuth:
			return http.StatusUnauthorized
		case KindTemporary, KindRefresh:
			if cerr.Terminal {
				return http.StatusUnauthorized
			}
			return http.StatusServiceUnavailable
		case KindBlocked, KindRequest, KindValidation:
			if cerr.Status > 0 {
				return cerr.Status
			}
			return http.StatusBadRequest
		}
		if cerr.Status > 0 {
			return cerr.Status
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
	if len(text) <= 300 {
		return text
	}
	cut := 300
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut]
}
