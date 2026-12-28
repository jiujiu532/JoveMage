package igly

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/policy"
	"github.com/jiujiu532/jovemage/internal/transport"
)

// isDefiniteProxyFailure 判断传输错误是否确定在本地出口代理解析、连接或鉴权阶段失败（请求尚未到达上游）。
// 注意：若 HTTP 正向代理已将请求发往上游，但上游在处理途中直接掐断连接返回 "upstream unreachable"，
// 则不属于未出站的本地代理故障，在 StageSubmit 阶段必须标记为 UncertainAcceptance。
func isDefiniteProxyFailure(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, transport.ErrProxyRequired) {
		return true
	}
	var proxyErr *transport.ProxyError
	if errors.As(err, &proxyErr) && proxyErr != nil {
		return proxyErr.PreUpstream
	}
	return false
}

// wrapSanitizedTransportError 对底层传输错误执行敏感凭据脱敏，同时保留关键哨兵错误的 errors.Is 链路。
func wrapSanitizedTransportError(prefix string, err error, secrets []string) error {
	if err == nil {
		return nil
	}
	safeMsg := sanitizeText(err.Error(), secrets...)
	if prefix != "" {
		safeMsg = prefix + ": " + safeMsg
	}
	switch {
	case errors.Is(err, context.Canceled):
		return fmt.Errorf("%s: %w", safeMsg, context.Canceled)
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("%s: %w", safeMsg, context.DeadlineExceeded)
	case errors.Is(err, transport.ErrProxyRequired):
		return fmt.Errorf("%s: %w", safeMsg, transport.ErrProxyRequired)
	case errors.Is(err, transport.ErrProxyUnavailable):
		return fmt.Errorf("%s: %w", safeMsg, transport.ErrProxyUnavailable)
	default:
		return errors.New(safeMsg)
	}
}

// classifyTransportError 将纯 Go 传输层错误映射为带阶段、代理诊断及受理确定性标记的 *media.ProviderError。
func classifyTransportError(
	stage media.ProviderStage,
	procedure string,
	err error,
	upstreamID string,
	now time.Time,
	secrets []string,
) error {
	if err == nil {
		return nil
	}

	var statusErr *transport.StatusError
	if errors.As(err, &statusErr) && statusErr != nil {
		return classifyUpstreamFailure(stage, procedure, statusErr.Status, nil, statusErr.Message, "", upstreamID, now, secrets)
	}

	// 1. 确定性出口代理缺失或不可用（请求未送达当前跳上游）；若此前已拿到 upstreamID（如已提交任务后在轮询/下载阶段代理断开），
	// 保留 ErrProxyUnavailable 哨兵链路的同时标记 UncertainAcceptance: true，防止已扣费任务被直接判为未出站失败。
	if isDefiniteProxyFailure(err) || (stage != media.StageSubmit && errors.Is(err, transport.ErrProxyUnavailable)) {
		wrapped := wrapSanitizedTransportError("igly outbound proxy error", err, secrets)
		uncertain := strings.TrimSpace(upstreamID) != "" && (stage == media.StagePoll || stage == media.StageDownload)
		if uncertain {
			wrapped = fmt.Errorf("%w: %w", media.ErrUncertainUpstreamAcceptance, wrapped)
		}
		return &media.ProviderError{
			FeedbackKind:        policy.FeedbackNetworkTemporary,
			Stage:               media.StageConnect,
			StatusCode:          http.StatusServiceUnavailable,
			Code:                media.ErrCodeProxyUnavailable,
			Message:             wrapped.Error(),
			UncertainAcceptance: uncertain,
			UpstreamID:          upstreamID,
			Err:                 wrapped,
		}
	}

	// 2. 提交生图阶段（StageSubmit）请求发出后发生断连/EOF/超时，或已拿到 upstreamID 后在轮询/下载阶段断连/超时：
	// 无法确认上游终态或上游已受理扣费，标记 UncertainAcceptance: true（严禁内部自动重提，R7 / AC7）。
	if stage == media.StageSubmit || (strings.TrimSpace(upstreamID) != "" && (stage == media.StagePoll || stage == media.StageDownload)) {
		statusCode := 0
		if errors.Is(err, context.DeadlineExceeded) {
			statusCode = http.StatusGatewayTimeout
		} else if stage != media.StageSubmit {
			statusCode = http.StatusBadGateway
		}
		wrapped := wrapSanitizedTransportError(fmt.Sprintf("igly %s interrupted after submission", procedure), err, secrets)
		return &media.ProviderError{
			FeedbackKind:        policy.FeedbackNetworkTemporary,
			Stage:               stage,
			StatusCode:          statusCode,
			Code:                media.ErrCodeVerificationPending,
			Message:             wrapped.Error(),
			UncertainAcceptance: true,
			UpstreamID:          upstreamID,
			Err:                 fmt.Errorf("%w: %w", media.ErrUncertainUpstreamAcceptance, wrapped),
		}
	}

	// 3. 轮询或下载阶段发生取消/超时/网络中断。
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	statusCode := http.StatusBadGateway
	if errors.Is(err, context.DeadlineExceeded) {
		statusCode = http.StatusGatewayTimeout
	}
	wrapped := wrapSanitizedTransportError(fmt.Sprintf("igly %s transport error", procedure), err, secrets)
	return &media.ProviderError{
		FeedbackKind:        policy.FeedbackNetworkTemporary,
		Stage:               stage,
		StatusCode:          statusCode,
		Code:                media.ErrCodeUpstreamError,
		Message:             wrapped.Error(),
		UncertainAcceptance: false,
		UpstreamID:          upstreamID,
		Err:                 wrapped,
	}
}

// classifyUpstreamFailure 根据上游 HTTP 状态码、响应头与 tRPC 错误消息/错误码精确识别 5 类风控反馈。
func classifyUpstreamFailure(
	stage media.ProviderStage,
	procedure string,
	status int,
	headers map[string]string,
	rawMessage string,
	rawCode string,
	upstreamID string,
	now time.Time,
	secrets []string,
) *media.ProviderError {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	safeHeaders := sanitizeDiagnosticHeaders(headers)
	combinedRaw := strings.TrimSpace(rawMessage)
	if strings.TrimSpace(rawCode) != "" && !strings.Contains(strings.ToLower(combinedRaw), strings.ToLower(strings.TrimSpace(rawCode))) {
		if combinedRaw != "" {
			combinedRaw = rawCode + ": " + combinedRaw
		} else {
			combinedRaw = rawCode
		}
	}
	safeExcerpt := sanitizeText(combinedRaw, secrets...)
	safeMsg := formatProcedureError(procedure, status, safeExcerpt)
	lowerBlob := strings.ToLower(safeExcerpt + " " + rawCode)
	cfMitigated := strings.ToLower(transport.HeaderGet(headers, "cf-mitigated"))

	// 1. CF / Turnstile / 人机验证挑战（最高优先级，严禁换号或换出口绕过）
	if isVerificationChallenge(cfMitigated, lowerBlob) {
		codeStatus := status
		if codeStatus < 400 {
			codeStatus = http.StatusForbidden
		}
		return &media.ProviderError{
			FeedbackKind: policy.FeedbackVerificationRequired,
			Stage:        stage,
			StatusCode:   codeStatus,
			Headers:      safeHeaders,
			Code:         media.ErrCodeVerificationRequired,
			Message:      safeMsg,
			UpstreamID:   upstreamID,
		}
	}

	// 2. 已确认积分/额度耗尽
	if isCreditsExhaustedSignal(status, lowerBlob) {
		codeStatus := status
		if codeStatus < 400 {
			codeStatus = http.StatusTooManyRequests
		}
		return &media.ProviderError{
			FeedbackKind: policy.FeedbackQuotaExhausted,
			Stage:        stage,
			StatusCode:   codeStatus,
			Headers:      safeHeaders,
			Code:         media.ErrCodeInsufficientQuota,
			Message:      safeMsg,
			UpstreamID:   upstreamID,
			Err:          channels.ErrCreditsExhausted,
		}
	}

	// 3. 429 上游限流（提取 Retry-After 等待窗口）
	retryAfter, _ := policy.ParseRetryAfter(
		transport.HeaderGet(headers, "retry-after", "x-ratelimit-reset-after"),
		now,
	)
	if isRateLimitedSignal(status, lowerBlob) {
		return &media.ProviderError{
			FeedbackKind: policy.FeedbackRateLimited,
			Stage:        stage,
			StatusCode:   http.StatusTooManyRequests,
			Headers:      safeHeaders,
			Code:         media.ErrCodeRateLimitExceeded,
			Message:      safeMsg,
			RetryAfter:   retryAfter,
			UpstreamID:   upstreamID,
		}
	}

	// 4. 内容安全审核拦截、参数拒绝或凭据未授权（明确拒绝，严禁自动重提）
	if isExplicitRejectionSignal(status, lowerBlob) {
		codeStatus := status
		if codeStatus < 400 || codeStatus >= 500 || codeStatus == http.StatusTooManyRequests {
			codeStatus = http.StatusBadRequest
		}
		errCode := resolveExplicitRejectCode(codeStatus, lowerBlob)
		return &media.ProviderError{
			FeedbackKind: policy.FeedbackExplicitReject,
			Stage:        stage,
			StatusCode:   codeStatus,
			Headers:      safeHeaders,
			Code:         errCode,
			Message:      safeMsg,
			UpstreamID:   upstreamID,
		}
	}

	// 5. 上游 5xx / 408 / 未知临时故障
	codeStatus := status
	if codeStatus < 400 {
		codeStatus = http.StatusBadGateway
	}
	return &media.ProviderError{
		FeedbackKind: policy.FeedbackNetworkTemporary,
		Stage:        stage,
		StatusCode:   codeStatus,
		Headers:      safeHeaders,
		Code:         media.ErrCodeUpstreamError,
		Message:      safeMsg,
		RetryAfter:   retryAfter,
		UpstreamID:   upstreamID,
	}
}

func isVerificationChallenge(cfMitigated, lowerBlob string) bool {
	if strings.Contains(cfMitigated, "challenge") {
		return true
	}
	for _, token := range []string{
		"turnstile",
		"cf-chl-bypass",
		"cf_chl_",
		"just a moment",
		"attention required",
		"challenge_required",
		"challenge_failed",
		"verification_required",
		"human verification",
		"verify you are human",
		"arkose",
		"funcaptcha",
		"fun_captcha",
		"captcha",
	} {
		if strings.Contains(lowerBlob, token) {
			return true
		}
	}
	return false
}

func isCreditsExhaustedSignal(status int, lowerBlob string) bool {
	if status == http.StatusPaymentRequired {
		return true
	}
	for _, token := range []string{
		"insufficient credit",
		"insufficient_credits",
		"insufficient_quota",
		"not enough credit",
		"credits exhausted",
		"no remaining credits",
		"out of credits",
		"quota exhausted",
		"quota_exceeded",
		"taste_exhausted",
		"billing_hard_limit_reached",
		"balance is insufficient",
	} {
		if strings.Contains(lowerBlob, token) {
			return true
		}
	}
	return false
}

func isRateLimitedSignal(status int, lowerBlob string) bool {
	if status == http.StatusTooManyRequests {
		return true
	}
	for _, token := range []string{
		"too_many_requests",
		"too many requests",
		"rate_limit_exceeded",
		"rate_limited",
		"rate limit",
	} {
		if strings.Contains(lowerBlob, token) {
			return true
		}
	}
	return false
}

func isExplicitRejectionSignal(status int, lowerBlob string) bool {
	for _, token := range []string{
		"content_policy",
		"safety_system",
		"safety policy",
		"moderation",
		"nsfw",
		"prohibited",
		"sensitive content",
		"prompt rejected",
		"violates",
		"policy violation",
		"invalid_request",
		"bad_request",
		"invalid parameter",
		"invalid prompt",
		"unsupported_operation",
		"unauthorized",
		"forbidden",
	} {
		if strings.Contains(lowerBlob, token) {
			return true
		}
	}
	return status >= 400 && status < 500 &&
		status != http.StatusRequestTimeout &&
		status != http.StatusTooManyRequests &&
		status != http.StatusPaymentRequired
}

func isAuthInvalidSignal(status int, cfMitigated, lowerBlob string) bool {
	if isVerificationChallenge(cfMitigated, lowerBlob) {
		return false
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return true
	}
	for _, token := range []string{
		"unauthorized",
		"unauthenticated",
		"invalid session",
		"session expired",
		"forbidden",
	} {
		if strings.Contains(lowerBlob, token) {
			return true
		}
	}
	return false
}

func resolveExplicitRejectCode(status int, lowerBlob string) string {
	switch {
	case strings.Contains(lowerBlob, "moderation") ||
		strings.Contains(lowerBlob, "content_policy") ||
		strings.Contains(lowerBlob, "nsfw") ||
		strings.Contains(lowerBlob, "safety") ||
		strings.Contains(lowerBlob, "policy violation") ||
		strings.Contains(lowerBlob, "prohibited"):
		return "content_policy_violation"
	case status == http.StatusUnauthorized || status == http.StatusForbidden || strings.Contains(lowerBlob, "unauthorized"):
		return media.ErrCodePermissionDenied
	default:
		return media.ErrCodeInvalidRequest
	}
}

func formatProcedureError(procedure string, status int, excerpt string) string {
	switch {
	case status > 0 && excerpt != "":
		return fmt.Sprintf("igly %s (status %d): %s", procedure, status, excerpt)
	case status > 0:
		return fmt.Sprintf("igly %s failed with status %d", procedure, status)
	case excerpt != "":
		return fmt.Sprintf("igly %s: %s", procedure, excerpt)
	default:
		return fmt.Sprintf("igly %s failed", procedure)
	}
}
