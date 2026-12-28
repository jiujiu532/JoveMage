package vivify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/policy"
	"github.com/jiujiu532/jovemage/internal/transport"
)

var errInvalidDownloadURL = errors.New("vivify upstream returned invalid image download URL")

type multiUnwrapError struct {
	msg  string
	errs []error
}

func (e *multiUnwrapError) Error() string {
	return e.msg
}

func (e *multiUnwrapError) Unwrap() []error {
	return e.errs
}

// sanitizeText 先抹除当前请求已知的所有敏感凭据原值及其编码变体，再执行通用鉴权脱敏。
func sanitizeText(raw string, secrets ...string) string {
	masked := strings.TrimSpace(raw)
	if masked == "" {
		return ""
	}
	for _, secret := range secrets {
		s := strings.TrimSpace(secret)
		if s != "" {
			masked = strings.ReplaceAll(masked, s, "[REDACTED]")
		}
	}
	return observability.RedactAuth(masked, redactExcerptLimit)
}

// sanitizeHeaders 仅保留风控与限流解析所需的安全诊断头，彻底丢弃 Set-Cookie / Authorization 等敏感头。
func sanitizeHeaders(headers map[string]string) map[string]string {
	if len(headers) == 0 {
		return nil
	}
	out := make(map[string]string)
	for k, v := range headers {
		lk := strings.ToLower(strings.TrimSpace(k))
		switch lk {
		case "retry-after", "x-ratelimit-reset-after", "cf-mitigated", "content-type":
			if trimmed := strings.TrimSpace(v); trimmed != "" {
				out[k] = trimmed
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func isVerificationChallenge(status int, headers map[string]string, body string) bool {
	cfMitigated := strings.ToLower(transport.HeaderGet(headers, "cf-mitigated"))
	if strings.Contains(cfMitigated, "challenge") {
		return true
	}
	low := strings.ToLower(body)
	for _, marker := range []string{
		"turnstile",
		"arkose",
		"fun_captcha",
		"funcaptcha",
		"verification_required",
		"human verification",
		"cf-chl-bypass",
		"cf_chl_opt",
		"challenge-platform",
		"just a moment",
		"challenge_required",
		"captcha",
		"enable javascript and cookies to continue",
	} {
		if strings.Contains(low, marker) {
			return true
		}
	}
	server := strings.ToLower(transport.HeaderGet(headers, "server"))
	if strings.Contains(server, "cloudflare") && (status == http.StatusForbidden || status == http.StatusServiceUnavailable) {
		if strings.Contains(low, "<!doctype html") || strings.Contains(low, "<html") {
			return true
		}
	}
	return false
}

func isQuotaExhaustedText(text string) bool {
	low := strings.ToLower(text)
	for _, marker := range []string{
		"insufficient credit",
		"insufficient_credits",
		"not enough credit",
		"no remaining credit",
		"credits exhausted",
		"credit exhausted",
		"insufficient_quota",
		"quota_exceeded",
		"quota exhausted",
		"taste_exhausted",
		"balance is insufficient",
		"insufficient balance",
	} {
		if strings.Contains(low, marker) {
			return true
		}
	}
	return strings.Contains(low, "credits") && strings.Contains(low, "insufficient")
}

func isAuthFailureText(text string) bool {
	low := strings.ToLower(text)
	for _, marker := range []string{
		"no auth",
		"unauthorized",
		"not authenticated",
		"unauthenticated",
		"invalid session",
		"session invalid",
		"session expired",
		"login required",
		"please sign in",
		"please log in",
	} {
		if strings.Contains(low, marker) {
			return true
		}
	}
	return false
}

func isRateLimitText(text string) bool {
	low := strings.ToLower(text)
	for _, marker := range []string{
		"rate_limit_exceeded",
		"rate limit",
		"too_many_requests",
		"too many requests",
		"throttled",
	} {
		if strings.Contains(low, marker) {
			return true
		}
	}
	return false
}

func isContentOrParamRejectText(text string) bool {
	low := strings.ToLower(text)
	for _, marker := range []string{
		"content_policy",
		"content policy",
		"safety_system",
		"safety system",
		"moderation_blocked",
		"moderation",
		"nsfw",
		"prohibited",
		"sensitive content",
		"policy violation",
		"violates",
		"invalid_request",
		"invalid prompt",
		"invalid parameter",
		"unsupported_operation",
	} {
		if strings.Contains(low, marker) {
			return true
		}
	}
	return false
}

func extractRetryAfter(headers map[string]string, body string, now time.Time) time.Duration {
	rawHeader := transport.HeaderGet(headers, "retry-after", "x-ratelimit-reset-after")
	if wait, ok := policy.ParseRetryAfter(rawHeader, now); ok && wait > 0 {
		return wait
	}
	trimmed := strings.TrimSpace(body)
	if strings.HasPrefix(trimmed, "{") {
		var obj map[string]any
		if err := json.Unmarshal([]byte(trimmed), &obj); err == nil {
			for _, key := range []string{"retry_after", "retryAfter", "retry_after_seconds"} {
				if secs := parsePositiveFloat(obj[key]); secs > 0 {
					return time.Duration(secs * float64(time.Second))
				}
			}
		}
	}
	return 0
}

func parsePositiveFloat(raw any) float64 {
	switch typed := raw.(type) {
	case float64:
		if typed > 0 {
			return typed
		}
	case int:
		if typed > 0 {
			return float64(typed)
		}
	case int64:
		if typed > 0 {
			return float64(typed)
		}
	case string:
		if f, err := strconv.ParseFloat(strings.TrimSpace(typed), 64); err == nil && f > 0 {
			return f
		}
	}
	return 0
}

// classifyHTTPFailure 将非 2xx 上游响应精确映射为带阶段与 5 类 FeedbackKind 的 *media.ProviderError。
func classifyHTTPFailure(
	stage media.ProviderStage,
	status int,
	headers map[string]string,
	body string,
	upstreamID string,
	now time.Time,
	secrets []string,
) *media.ProviderError {
	safeHeaders := sanitizeHeaders(headers)
	safeBody := sanitizeText(body, secrets...)
	msg := sanitizeText(fmt.Sprintf("vivify %s status %d", stage, status), secrets...)
	if safeBody != "" {
		msg = sanitizeText(fmt.Sprintf("vivify %s status %d: %s", stage, status, safeBody), secrets...)
	}

	// 1. Cloudflare / Turnstile 人机验证挑战优先识别
	if isVerificationChallenge(status, headers, body) {
		return &media.ProviderError{
			FeedbackKind: policy.FeedbackVerificationRequired,
			Stage:        stage,
			StatusCode:   status,
			Headers:      safeHeaders,
			Body:         safeBody,
			Code:         media.ErrCodeVerificationRequired,
			Message:      msg,
			UpstreamID:   upstreamID,
		}
	}

	// 2. 明确积分耗尽
	if isQuotaExhaustedText(body) {
		return &media.ProviderError{
			FeedbackKind: policy.FeedbackQuotaExhausted,
			Stage:        stage,
			StatusCode:   status,
			Headers:      safeHeaders,
			Body:         safeBody,
			Code:         media.ErrCodeInsufficientQuota,
			Message:      msg,
			UpstreamID:   upstreamID,
			Err:          channels.ErrCreditsExhausted,
		}
	}

	retryAfter := extractRetryAfter(headers, body, now)

	// 3. 上游 429 限流（遵守 Retry-After）
	if status == http.StatusTooManyRequests || isRateLimitText(body) {
		codeStatus := status
		if codeStatus <= 0 {
			codeStatus = http.StatusTooManyRequests
		}
		return &media.ProviderError{
			FeedbackKind: policy.FeedbackRateLimited,
			Stage:        stage,
			StatusCode:   codeStatus,
			Headers:      safeHeaders,
			Body:         safeBody,
			Code:         media.ErrCodeRateLimitExceeded,
			Message:      msg,
			RetryAfter:   retryAfter,
			UpstreamID:   upstreamID,
		}
	}

	// 4. 内容安全拒绝、参数拒绝或 4xx 明确拒绝
	if isContentOrParamRejectText(body) || (status >= 400 && status < 500 && status != http.StatusRequestTimeout) {
		code := "request_rejected"
		switch {
		case isContentOrParamRejectText(body) && (strings.Contains(strings.ToLower(body), "policy") ||
			strings.Contains(strings.ToLower(body), "moderation") ||
			strings.Contains(strings.ToLower(body), "nsfw") ||
			strings.Contains(strings.ToLower(body), "safety")):
			code = "content_policy_violation"
		case status == http.StatusUnauthorized || status == http.StatusForbidden:
			code = media.ErrCodePermissionDenied
		case status == http.StatusBadRequest || status == http.StatusUnprocessableEntity:
			code = media.ErrCodeInvalidRequest
		}
		return &media.ProviderError{
			FeedbackKind: policy.FeedbackExplicitReject,
			Stage:        stage,
			StatusCode:   status,
			Headers:      safeHeaders,
			Body:         safeBody,
			Code:         code,
			Message:      msg,
			UpstreamID:   upstreamID,
		}
	}

	// 5. 上游 5xx / 408 临时故障
	return &media.ProviderError{
		FeedbackKind: policy.FeedbackNetworkTemporary,
		Stage:        stage,
		StatusCode:   status,
		Headers:      safeHeaders,
		Body:         safeBody,
		Code:         media.ErrCodeUpstreamError,
		Message:      msg,
		RetryAfter:   retryAfter,
		UpstreamID:   upstreamID,
	}
}

// classifyBizFailure 将 HTTP 200 JSON envelope 中 code != 0 的业务失败映射为 *media.ProviderError。
func classifyBizFailure(
	stage media.ProviderStage,
	bizCode int,
	bizMessage string,
	headers map[string]string,
	rawBody string,
	upstreamID string,
	now time.Time,
	secrets []string,
) *media.ProviderError {
	safeHeaders := sanitizeHeaders(headers)
	safeMsg := sanitizeText(firstNonEmpty(bizMessage, "vivify upstream business error"), secrets...)
	safeBody := sanitizeText(rawBody, secrets...)

	if isVerificationChallenge(http.StatusForbidden, headers, bizMessage) || isVerificationChallenge(http.StatusForbidden, headers, rawBody) {
		return &media.ProviderError{
			FeedbackKind: policy.FeedbackVerificationRequired,
			Stage:        stage,
			StatusCode:   http.StatusForbidden,
			Headers:      safeHeaders,
			Body:         safeBody,
			Code:         media.ErrCodeVerificationRequired,
			Message:      safeMsg,
			UpstreamID:   upstreamID,
		}
	}

	if bizCode == 1002 || isQuotaExhaustedText(bizMessage) || isQuotaExhaustedText(rawBody) {
		return &media.ProviderError{
			FeedbackKind: policy.FeedbackQuotaExhausted,
			Stage:        stage,
			StatusCode:   http.StatusTooManyRequests,
			Headers:      safeHeaders,
			Body:         safeBody,
			Code:         media.ErrCodeInsufficientQuota,
			Message:      safeMsg,
			UpstreamID:   upstreamID,
			Err:          channels.ErrCreditsExhausted,
		}
	}

	if bizCode == http.StatusTooManyRequests || isRateLimitText(bizMessage) {
		wait := extractRetryAfter(headers, rawBody, now)
		return &media.ProviderError{
			FeedbackKind: policy.FeedbackRateLimited,
			Stage:        stage,
			StatusCode:   http.StatusTooManyRequests,
			Headers:      safeHeaders,
			Body:         safeBody,
			Code:         media.ErrCodeRateLimitExceeded,
			Message:      safeMsg,
			RetryAfter:   wait,
			UpstreamID:   upstreamID,
		}
	}

	if bizCode == http.StatusUnauthorized || bizCode == http.StatusForbidden || isAuthFailureText(bizMessage) {
		return &media.ProviderError{
			FeedbackKind: policy.FeedbackExplicitReject,
			Stage:        stage,
			StatusCode:   http.StatusUnauthorized,
			Headers:      safeHeaders,
			Body:         safeBody,
			Code:         media.ErrCodePermissionDenied,
			Message:      safeMsg,
			UpstreamID:   upstreamID,
		}
	}

	if bizCode >= 500 && bizCode < 600 {
		return &media.ProviderError{
			FeedbackKind: policy.FeedbackNetworkTemporary,
			Stage:        stage,
			StatusCode:   http.StatusBadGateway,
			Headers:      safeHeaders,
			Body:         safeBody,
			Code:         media.ErrCodeUpstreamError,
			Message:      safeMsg,
			UpstreamID:   upstreamID,
		}
	}

	code := "request_rejected"
	if isContentOrParamRejectText(bizMessage) {
		code = "content_policy_violation"
	}
	return &media.ProviderError{
		FeedbackKind: policy.FeedbackExplicitReject,
		Stage:        stage,
		StatusCode:   http.StatusBadRequest,
		Headers:      safeHeaders,
		Body:         safeBody,
		Code:         code,
		Message:      safeMsg,
		UpstreamID:   upstreamID,
	}
}

// classifyTaskFailure 将终态为 failed/canceled 的异步任务原因映射为 *media.ProviderError。
func classifyTaskFailure(
	task map[string]any,
	upstreamID string,
	now time.Time,
	secrets []string,
) *media.ProviderError {
	status := strings.ToLower(strings.TrimSpace(scalarString(task["status"])))
	rawDetail := firstNonEmpty(
		scalarString(task["error"]),
		scalarString(task["failReason"]),
		scalarString(task["fail_reason"]),
		scalarString(task["message"]),
	)
	safeDetail := sanitizeText(rawDetail, secrets...)
	msg := "vivify task failed"
	if safeDetail != "" {
		msg = fmt.Sprintf("vivify task %s: %s", firstNonEmpty(status, "failed"), safeDetail)
	} else if status != "" {
		msg = fmt.Sprintf("vivify task ended with status %s", status)
	}

	if isVerificationChallenge(0, nil, rawDetail) {
		return &media.ProviderError{
			FeedbackKind: policy.FeedbackVerificationRequired,
			Stage:        media.StagePoll,
			StatusCode:   http.StatusForbidden,
			Code:         media.ErrCodeVerificationRequired,
			Message:      msg,
			UpstreamID:   upstreamID,
		}
	}
	if isQuotaExhaustedText(rawDetail) {
		return &media.ProviderError{
			FeedbackKind: policy.FeedbackQuotaExhausted,
			Stage:        media.StagePoll,
			StatusCode:   http.StatusTooManyRequests,
			Code:         media.ErrCodeInsufficientQuota,
			Message:      msg,
			UpstreamID:   upstreamID,
			Err:          channels.ErrCreditsExhausted,
		}
	}
	if isRateLimitText(rawDetail) {
		wait := extractRetryAfter(nil, rawDetail, now)
		return &media.ProviderError{
			FeedbackKind: policy.FeedbackRateLimited,
			Stage:        media.StagePoll,
			StatusCode:   http.StatusTooManyRequests,
			Code:         media.ErrCodeRateLimitExceeded,
			Message:      msg,
			RetryAfter:   wait,
			UpstreamID:   upstreamID,
		}
	}
	if isContentOrParamRejectText(rawDetail) {
		return &media.ProviderError{
			FeedbackKind: policy.FeedbackExplicitReject,
			Stage:        media.StagePoll,
			StatusCode:   http.StatusBadRequest,
			Code:         "content_policy_violation",
			Message:      msg,
			UpstreamID:   upstreamID,
		}
	}
	return &media.ProviderError{
		FeedbackKind: policy.FeedbackNetworkTemporary,
		Stage:        media.StagePoll,
		StatusCode:   http.StatusBadGateway,
		Code:         media.ErrCodeUpstreamError,
		Message:      msg,
		UpstreamID:   upstreamID,
	}
}

// classifyTransportFailure 处理传输层错误：
//   - 若为自定义传输器返回的 *transport.StatusError，转交 HTTP 状态分类；
//   - 若发生在请求发送前或明确由出口代理本身拦截（如 ErrProxyRequired、parse_proxy、代理 407、MockProxy unavailable），
//     标记为 StageConnect 且 UncertainAcceptance=false，保留代理错误链；
//   - 若发生在 StageSubmit 提交请求发出之后、收到上游确认之前断连或超时，
//     严格标记 UncertainAcceptance=true 并包装 media.ErrUncertainUpstreamAcceptance，严禁自动重提！
func classifyTransportFailure(
	stage media.ProviderStage,
	preCtxErr error,
	err error,
	upstreamID string,
	now time.Time,
	secrets []string,
) error {
	if err == nil {
		return nil
	}

	var statusErr *transport.StatusError
	if errors.As(err, &statusErr) && statusErr != nil && statusErr.Status > 0 {
		return classifyHTTPFailure(stage, statusErr.Status, nil, statusErr.Message, upstreamID, now, secrets)
	}

	safeMsg := sanitizeText(err.Error(), secrets...)

	// 1. 发送前上下文已取消或超时（尚未发包）
	if preCtxErr != nil {
		return preCtxErr
	}

	// 2. 明确未到达上游的本地/出口代理拦截
	if errors.Is(err, transport.ErrProxyRequired) || errors.Is(err, transport.ErrInvalidTargetURL) {
		return &media.ProviderError{
			FeedbackKind:        policy.FeedbackNetworkTemporary,
			Stage:               media.StageConnect,
			StatusCode:          http.StatusServiceUnavailable,
			Code:                media.ErrCodeProxyUnavailable,
			Message:             firstNonEmpty(safeMsg, "outbound proxy is required"),
			UncertainAcceptance: false,
			UpstreamID:          upstreamID,
			Err:                 err,
		}
	}

	var proxyErr *transport.ProxyError
	if errors.As(err, &proxyErr) && proxyErr != nil {
		if isPreUpstreamProxyFailure(proxyErr) {
			uncertain := strings.TrimSpace(upstreamID) != "" && (stage == media.StagePoll || stage == media.StageDownload)
			cleanProxyErr := &transport.ProxyError{
				Op:          proxyErr.Op,
				Status:      proxyErr.Status,
				Reason:      sanitizeText(proxyErr.Reason, secrets...),
				PreUpstream: proxyErr.PreUpstream,
			}
			var innerErr error = cleanProxyErr
			if uncertain {
				innerErr = &multiUnwrapError{
					msg:  cleanProxyErr.Error(),
					errs: []error{media.ErrUncertainUpstreamAcceptance, cleanProxyErr},
				}
			}
			return &media.ProviderError{
				FeedbackKind:        policy.FeedbackNetworkTemporary,
				Stage:               media.StageConnect,
				StatusCode:          http.StatusServiceUnavailable,
				Code:                media.ErrCodeProxyUnavailable,
				Message:             firstNonEmpty(safeMsg, "outbound proxy is unavailable"),
				UncertainAcceptance: uncertain,
				UpstreamID:          upstreamID,
				Err:                 innerErr,
			}
		}
	}

	// 3. StageSubmit 请求已发出，或已获 upstreamID 后在轮询/下载阶段发生断连/超时 → UncertainAcceptance: true
	if stage == media.StageSubmit || (strings.TrimSpace(upstreamID) != "" && (stage == media.StagePoll || stage == media.StageDownload)) {
		statusCode := http.StatusBadGateway
		if errors.Is(err, context.DeadlineExceeded) {
			statusCode = http.StatusGatewayTimeout
		}
		reason := firstNonEmpty(safeMsg, "connection interrupted after submit; upstream acceptance is uncertain")
		wrapped := &multiUnwrapError{
			msg:  reason,
			errs: []error{media.ErrUncertainUpstreamAcceptance, errors.New(reason)},
		}
		if errors.Is(err, context.DeadlineExceeded) {
			wrapped.errs = append(wrapped.errs, context.DeadlineExceeded)
		} else if errors.Is(err, context.Canceled) {
			wrapped.errs = append(wrapped.errs, context.Canceled)
		}
		return &media.ProviderError{
			FeedbackKind:        policy.FeedbackNetworkTemporary,
			Stage:               stage,
			StatusCode:          statusCode,
			Code:                media.ErrCodeVerificationPending,
			Message:             reason,
			UncertainAcceptance: true,
			UpstreamID:          upstreamID,
			Err:                 wrapped,
		}
	}

	// 4. StagePoll / StageDownload 阶段的上下文取消或传输临时错误
	statusCode := http.StatusBadGateway
	if errors.Is(err, context.DeadlineExceeded) {
		statusCode = http.StatusGatewayTimeout
	}
	return &media.ProviderError{
		FeedbackKind:        policy.FeedbackNetworkTemporary,
		Stage:               stage,
		StatusCode:          statusCode,
		Code:                media.ErrCodeUpstreamError,
		Message:             firstNonEmpty(safeMsg, fmt.Sprintf("vivify %s transport failure", stage)),
		UncertainAcceptance: false,
		UpstreamID:          upstreamID,
		Err:                 errors.New(firstNonEmpty(safeMsg, "transport error")),
	}
}

func isPreUpstreamProxyFailure(proxyErr *transport.ProxyError) bool {
	if proxyErr == nil {
		return false
	}
	if proxyErr.PreUpstream || proxyErr.Op == "parse_proxy" || proxyErr.Status == http.StatusProxyAuthRequired {
		return true
	}
	return false
}
