package chatgpt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/policy"
	"github.com/jiujiu532/jovemage/internal/transport"
)

// RecoverableAsset 描述上游已受理生成并产出资产引用、等待使用刷新后凭据恢复下载的单张图片。
type RecoverableAsset struct {
	AssetID       string
	DownloadURL   string
	RevisedPrompt string
}

// AssetDownloadAuthError 表示上游已明确受理生成并产出会话/响应或资产引用，
// 仅在后续拉取会话详情、下载元数据或图片字节时返回 HTTP 401。
// 外层桥接器刷新 OAuth access_token 后只允许按已获资产信息恢复下载，严禁重新提交 Generate/Edit。
type AssetDownloadAuthError struct {
	LineID                 string
	CanonicalModel         string
	Operation              string
	UpstreamID             string
	ConversationID         string
	Accepted               bool
	PartialOutputs         []channels.GeneratedImage
	FirstExt               string
	PendingAssets          []RecoverableAsset
	NeedsConversationFetch bool
	ExcludedAssetIDs       []string
	ExpectedTotal          int
	Cause                  error
}

func (e *AssetDownloadAuthError) Error() string {
	if e == nil {
		return ""
	}
	if e.Cause != nil {
		return "upstream accepted image generation but asset download returned 401: " + e.Cause.Error()
	}
	return "upstream accepted image generation but asset download returned 401"
}

func (e *AssetDownloadAuthError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// AssetDownloadRecoveryProvider 是支持在取图/元数据阶段 401 后使用刷新凭据恢复下载而不重提生成的扩展接口。
type AssetDownloadRecoveryProvider interface {
	DownloadRecoveredAssets(ctx context.Context, req channels.ImageRequest, authErr *AssetDownloadAuthError) (channels.MediaResult, error)
}

func isHTTPUnauthorizedError(err error) bool {
	if err == nil {
		return false
	}
	var pe *media.ProviderError
	if errors.As(err, &pe) && pe != nil {
		return pe.StatusCode == http.StatusUnauthorized
	}
	if statusErr := asStatusError(err); statusErr != nil {
		return statusErr.StatusCode() == http.StatusUnauthorized
	}
	return false
}

// PromoteAcceptedDownloadFailure 在上游已受理生成但无法通过 OAuth 刷新恢复下载时，
// 将错误提升为 UncertainAcceptance: true + Accepted: true，确保任务转入 pending_verification 而不重提生成。
func PromoteAcceptedDownloadFailure(authErr *AssetDownloadAuthError, cause error) *media.ProviderError {
	upstreamID := ""
	if authErr != nil {
		upstreamID = firstNonEmpty(authErr.UpstreamID, authErr.ConversationID)
		if cause == nil {
			cause = authErr.Cause
		}
	}
	msg := "upstream accepted image generation but downloading generated asset failed after auth error"
	if cause != nil && strings.TrimSpace(cause.Error()) != "" {
		msg = cause.Error()
	}
	wrapped := media.ErrUncertainUpstreamAcceptance
	if cause != nil {
		wrapped = fmt.Errorf("%w: %w", media.ErrUncertainUpstreamAcceptance, cause)
	}
	return &media.ProviderError{
		FeedbackKind:        policy.FeedbackNetworkTemporary,
		Stage:               media.StageDownload,
		StatusCode:          http.StatusBadGateway,
		Code:                media.ErrCodeVerificationPending,
		Message:             msg,
		Accepted:            true,
		UncertainAcceptance: true,
		UpstreamID:          upstreamID,
		Err:                 wrapped,
	}
}

var (
	reContentPolicyRefusal = regexp.MustCompile(`(?i)(内容政策|安全政策|使用政策|安全规范|内容规范|内容安全|违反.*政策|不符合.*政策|不当内容|版权|未成年|content_policy_violation|moderation_blocked|safety_system|content\s+policy|usage\s+polic|safety\s+(?:polic|guideline)|violat(?:es?|ing)\s+(?:our\s+)?(?:content|usage|safety)?\s*polic)`)
	reQuotaExhaustedText   = regexp.MustCompile(`(?i)(insufficient_quota|billing_hard_limit_reached|quota_exceeded|quota\s+exhausted|taste_exhausted|no\s+remaining\s+credits|credits\s+exhausted|image_quota_exhausted|out\s+of\s+image\s+(?:generation\s+)?(?:credits|quota)|reached.*image.*(?:limit|cap|quota)|plan\s+limit.*image|(?:图像|图片|生图)(?:生成)?(?:额度|配额)(?:已)?(?:用完|耗尽|不足)|套餐.*?(?:额度|配额)不足)`)
	reRateLimitedText      = regexp.MustCompile(`(?i)(rate_limit_exceeded|too_many_requests|upload_protection_limit_exceeded|rate\s*limit|too\s+many\s+requests|generating\s+images\s+too\s+quickly|slow\s+down|频率限制|请求过于频繁|生成.*?过于频繁|文件上传上限|file\s+upload\s+limit)`)
	reVerificationText     = regexp.MustCompile(`(?i)(turnstile|arkose|fun_captcha|funcaptcha|verification_required|human\s+verification|cf-chl-bypass|cf_chl_opt|just\s+a\s+moment|challenge_required|captcha)`)
	reTechnicalErrorText     = regexp.MustCompile(`(?i)(遇到技术错误|技术故障|生图服务.*?(?:异常|故障)|technical\s+(?:error|issue))`)
	reRelativeWaitText       = regexp.MustCompile(`(?i)(?:in|wait(?:\s+about)?|after|for|等待约?|等约?|约)\s*(\d+)\s*(hours?|hrs?|minutes?|mins?|seconds?|secs?|小时|分钟|秒)`)
	reStructuredResetSeconds = regexp.MustCompile(`(?i)"(?:resets_in_seconds|clears_in|retry_after|retry_after_seconds|reset_after_seconds)"\s*:\s*"?([0-9]+(?:\.[0-9]+)?)"?`)
	reStructuredResetAt      = regexp.MustCompile(`(?i)"(?:reset_after|resets_at|reset_at)"\s*:\s*"?([^",\s}]+)"?`)
)

// sanitizeDiagnosticHeaders 仅保留风控与限流解析所需的安全诊断头，彻底剔除 Set-Cookie / Authorization 等敏感头。
func sanitizeDiagnosticHeaders(headers map[string]string) map[string]string {
	if len(headers) == 0 {
		return nil
	}
	out := make(map[string]string)
	for k, v := range headers {
		switch strings.ToLower(strings.TrimSpace(k)) {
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

// isDefinitePreUpstreamProxyError 报告错误是否确定发生在到达上游之前（本地代理缺失、解析、拨号、CONNECT/SOCKS5 握手或 407 鉴权失败）。
func isDefinitePreUpstreamProxyError(err error) bool {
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

// promoteAcceptedExecutionError 在上游已受理生成（已分配 upstreamID 或前序轮次已成功出图扣费）后，
// 强制标记 Accepted: true 阻止外层任何重提；并将网络/下载/轮询中断及已受理后的 401 标记为 UncertainAcceptance: true，确保进入 pending_verification。
// 对于保留原风控分类（如 429/403/404/CF 挑战）的已受理错误，携带 Accepted: true 交由 ImageService 在照常执行冷却/验证/账号状态更新后强制转入 pending_verification。
func promoteAcceptedExecutionError(err error, upstreamID string) error {
	if err == nil {
		return nil
	}
	var dlAuthErr *AssetDownloadAuthError
	if errors.As(err, &dlAuthErr) && dlAuthErr != nil {
		dlAuthErr.Accepted = true
		if dlAuthErr.UpstreamID == "" && upstreamID != "" {
			dlAuthErr.UpstreamID = upstreamID
		}
		return dlAuthErr
	}
	var pe *media.ProviderError
	if errors.As(err, &pe) && pe != nil {
		pe.Accepted = true
		if pe.UpstreamID == "" && upstreamID != "" {
			pe.UpstreamID = upstreamID
		}
		if pe.UncertainAcceptance {
			return pe
		}
		// 已受理后遇到 401（例如多图第 2 轮或取图鉴权失败）绝不能当作未受理重提，也绝不能丢失已受理事实，须转入 pending_verification。
		if pe.StatusCode != http.StatusUnauthorized &&
			(pe.FeedbackKind == policy.FeedbackExplicitReject ||
				pe.FeedbackKind == policy.FeedbackQuotaExhausted ||
				pe.FeedbackKind == policy.FeedbackRateLimited ||
				pe.FeedbackKind == policy.FeedbackVerificationRequired) {
			return pe
		}
		pe.FeedbackKind = policy.FeedbackNetworkTemporary
		pe.UncertainAcceptance = true
		pe.Code = media.ErrCodeVerificationPending
		if pe.Err != nil {
			pe.Err = fmt.Errorf("%w: %w", media.ErrUncertainUpstreamAcceptance, pe.Err)
		} else {
			pe.Err = media.ErrUncertainUpstreamAcceptance
		}
		return pe
	}
	return &media.ProviderError{
		FeedbackKind:        policy.FeedbackNetworkTemporary,
		Stage:               media.StageSubmit,
		StatusCode:          http.StatusBadGateway,
		Code:                media.ErrCodeVerificationPending,
		Message:             err.Error(),
		Accepted:            true,
		UncertainAcceptance: true,
		UpstreamID:          upstreamID,
		Err:                 fmt.Errorf("%w: %w", media.ErrUncertainUpstreamAcceptance, err),
	}
}

// classifyStageHTTPError 将上游非 2xx HTTP 响应按所处阶段（upload/submit/download）精确映射为 5 类 *media.ProviderError。
func classifyStageHTTPError(
	stage media.ProviderStage,
	status int,
	headers map[string]string,
	body string,
	upstreamID string,
	now time.Time,
	secrets ...string,
) *media.ProviderError {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	// 先对完整未截断文本做凭据脱敏再截断，且仅保留白名单安全诊断头（彻底丢弃 Set-Cookie）。
	safeBody := sanitizeWithSecrets(body, secrets...)
	safeHeaders := sanitizeDiagnosticHeaders(headers)
	retryAfter := parseUpstreamRetryAfter(headers, body, now)
	cfMitigated := strings.ToLower(transport.HeaderGet(headers, "cf-mitigated"))

	// 1. 要求人工/Arkose/Turnstile/CF 验证
	if strings.Contains(cfMitigated, "challenge") || reVerificationText.MatchString(body) {
		codeStatus := status
		if codeStatus != http.StatusForbidden && codeStatus != http.StatusServiceUnavailable {
			codeStatus = http.StatusForbidden
		}
		return &media.ProviderError{
			FeedbackKind: policy.FeedbackVerificationRequired,
			Stage:        stage,
			StatusCode:   codeStatus,
			Headers:      safeHeaders,
			Body:         safeBody,
			Code:         media.ErrCodeVerificationRequired,
			Message:      firstNonEmpty(safeBody, "upstream human verification required"),
			UpstreamID:   upstreamID,
		}
	}

	// 2. 上传阶段遇到 HTTP 429：除非明确声明总额度耗尽，一律映射为 StageUpload + FeedbackRateLimited，
	// 使上层仅记录 UploadCooldown 而不误杀同账号纯文生图能力（R7 / AC7）。
	if stage == media.StageUpload && status == http.StatusTooManyRequests {
		if reQuotaExhaustedText.MatchString(body) && !strings.Contains(strings.ToLower(body), "upload") {
			return &media.ProviderError{
				FeedbackKind: policy.FeedbackQuotaExhausted,
				Stage:        stage,
				StatusCode:   http.StatusTooManyRequests,
				Headers:      safeHeaders,
				Body:         safeBody,
				Code:         media.ErrCodeInsufficientQuota,
				Message:      firstNonEmpty(safeBody, "confirmed upstream image quota exhausted"),
				UpstreamID:   upstreamID,
			}
		}
		return &media.ProviderError{
			FeedbackKind: policy.FeedbackRateLimited,
			Stage:        media.StageUpload,
			StatusCode:   http.StatusTooManyRequests,
			Headers:      safeHeaders,
			Body:         safeBody,
			Code:         media.ErrCodeRateLimitExceeded,
			RetryAfter:   retryAfter,
			Message:      firstNonEmpty(safeBody, "upstream reference image upload rate limit exceeded"),
			UpstreamID:   upstreamID,
		}
	}

	// 3. 明确额度耗尽
	if reQuotaExhaustedText.MatchString(body) {
		return &media.ProviderError{
			FeedbackKind: policy.FeedbackQuotaExhausted,
			Stage:        stage,
			StatusCode:   http.StatusTooManyRequests,
			Headers:      safeHeaders,
			Body:         safeBody,
			Code:         media.ErrCodeInsufficientQuota,
			Message:      firstNonEmpty(safeBody, "confirmed upstream image quota exhausted"),
			UpstreamID:   upstreamID,
		}
	}

	// 4. 上游限流（HTTP 429 或响应体明确提示频率受限）
	if status == http.StatusTooManyRequests || reRateLimitedText.MatchString(body) {
		return &media.ProviderError{
			FeedbackKind: policy.FeedbackRateLimited,
			Stage:        stage,
			StatusCode:   http.StatusTooManyRequests,
			Headers:      safeHeaders,
			Body:         safeBody,
			Code:         media.ErrCodeRateLimitExceeded,
			RetryAfter:   retryAfter,
			Message:      firstNonEmpty(safeBody, "upstream image generation rate limit exceeded"),
			UpstreamID:   upstreamID,
		}
	}

	// 5. 内容安全拦截或 4xx 明确拒绝
	if reContentPolicyRefusal.MatchString(body) {
		rejectStatus := status
		if rejectStatus < 400 || rejectStatus >= 500 {
			rejectStatus = http.StatusBadRequest
		}
		return &media.ProviderError{
			FeedbackKind: policy.FeedbackExplicitReject,
			Stage:        stage,
			StatusCode:   rejectStatus,
			Headers:      safeHeaders,
			Body:         safeBody,
			Code:         "content_policy_violation",
			Message:      firstNonEmpty(safeBody, "request rejected by upstream content moderation"),
			UpstreamID:   upstreamID,
		}
	}
	if status >= 400 && status < 500 && status != http.StatusRequestTimeout {
		code := extractUpstreamErrorCode(body)
		if code == "" {
			code = "request_rejected"
		}
		return &media.ProviderError{
			FeedbackKind: policy.FeedbackExplicitReject,
			Stage:        stage,
			StatusCode:   status,
			Headers:      safeHeaders,
			Body:         safeBody,
			Code:         code,
			Message:      firstNonEmpty(safeBody, fmt.Sprintf("upstream rejected request with status %d", status)),
			UpstreamID:   upstreamID,
		}
	}

	// 6. 5xx / 408 / 传输临时故障
	return &media.ProviderError{
		FeedbackKind: policy.FeedbackNetworkTemporary,
		Stage:        stage,
		StatusCode:   status,
		Headers:      safeHeaders,
		Body:         safeBody,
		Code:         media.ErrCodeUpstreamError,
		RetryAfter:   retryAfter,
		Message:      firstNonEmpty(safeBody, fmt.Sprintf("upstream temporary failure (status %d)", status)),
		UpstreamID:   upstreamID,
	}
}

// classifyRequirementsError 将 Sentinel / PoW / Turnstile / Arkose 预检阶段的失败转换为 *media.ProviderError。
func classifyRequirementsError(ctx context.Context, err error, now time.Time, secrets ...string) error {
	if err == nil {
		return nil
	}
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, transport.ErrProxyRequired) || errors.Is(err, transport.ErrProxyUnavailable) {
		return &media.ProviderError{
			FeedbackKind: policy.FeedbackNetworkTemporary,
			Stage:        media.StageConnect,
			StatusCode:   http.StatusServiceUnavailable,
			Code:         media.ErrCodeProxyUnavailable,
			Message:      sanitizeWithSecrets(err.Error(), secrets...),
			Err:          err,
		}
	}
	if errors.Is(err, ErrArkoseRequired) || errors.Is(err, ErrTurnstileUnavailable) {
		return &media.ProviderError{
			FeedbackKind: policy.FeedbackVerificationRequired,
			Stage:        media.StageConnect,
			StatusCode:   http.StatusForbidden,
			Code:         media.ErrCodeVerificationRequired,
			Message:      sanitizeWithSecrets(err.Error(), secrets...),
			Err:          err,
		}
	}
	if statusErr := asStatusError(err); statusErr != nil {
		return classifyTransportStatusError(media.StageConnect, statusErr, "", now, secrets...)
	}
	var cerr *Error
	if errors.As(err, &cerr) {
		return classifyStageHTTPError(media.StageConnect, cerr.StatusCode(), nil, cerr.Message, cerr.UpstreamID, now, secrets...)
	}
	return &media.ProviderError{
		FeedbackKind: policy.FeedbackNetworkTemporary,
		Stage:        media.StageConnect,
		StatusCode:   http.StatusBadGateway,
		Code:         media.ErrCodeUpstreamError,
		Message:      sanitizeWithSecrets(err.Error(), secrets...),
		Err:          err,
	}
}

// classifyTransportError 处理 Transport.Do / Stream / Upload / Download 返回的底层错误。
//   - 代理缺失/故障（ErrProxyRequired / ErrProxyUnavailable）绝不标记为 UncertainAcceptance；
//   - 确定性 HTTP 状态错误（*transport.StatusError）按状态码与 body 精确映射 5 类风控；
//   - 当 submitted == true（生图请求已发出）且在收到明确终态前发生连接断开、EOF 或超时，
//     标记 UncertainAcceptance: true 以触发上层 pending_verification（严禁内部重试！）。
func classifyTransportError(
	ctx context.Context,
	stage media.ProviderStage,
	err error,
	upstreamID string,
	submitted bool,
	now time.Time,
	secrets ...string,
) error {
	if err == nil {
		return nil
	}
	if isDefinitePreUpstreamProxyError(err) || (stage != media.StageSubmit && errors.Is(err, transport.ErrProxyUnavailable)) {
		uncertain := strings.TrimSpace(upstreamID) != "" && (stage == media.StagePoll || stage == media.StageDownload)
		wrappedErr := err
		if uncertain {
			wrappedErr = fmt.Errorf("%w: %w", media.ErrUncertainUpstreamAcceptance, err)
		}
		return &media.ProviderError{
			FeedbackKind:        policy.FeedbackNetworkTemporary,
			Stage:               media.StageConnect,
			StatusCode:          http.StatusServiceUnavailable,
			Code:                media.ErrCodeProxyUnavailable,
			Message:             sanitizeWithSecrets(err.Error(), secrets...),
			UncertainAcceptance: uncertain,
			UpstreamID:          upstreamID,
			Err:                 wrappedErr,
		}
	}
	if statusErr := asStatusError(err); statusErr != nil {
		return classifyTransportStatusError(stage, statusErr, upstreamID, now, secrets...)
	}

	// 生图提交请求已经发出，收到明确终态前连接中断或超时（包含客户端取消请求上下文，因上游请求已发出不能假设未受理）
	if (submitted && stage == media.StageSubmit) || (strings.TrimSpace(upstreamID) != "" && (stage == media.StagePoll || stage == media.StageDownload)) {
		if !isPreSendDialFailure(err) {
			statusCode := http.StatusBadGateway
			if errors.Is(err, context.DeadlineExceeded) {
				statusCode = http.StatusGatewayTimeout
			}
			return &media.ProviderError{
				FeedbackKind:        policy.FeedbackNetworkTemporary,
				Stage:               stage,
				StatusCode:          statusCode,
				Code:                media.ErrCodeVerificationPending,
				Message:             sanitizeWithSecrets("connection interrupted before upstream terminal confirmation: "+err.Error(), secrets...),
				UncertainAcceptance: true,
				UpstreamID:          upstreamID,
				Err:                 fmt.Errorf("%w: %v", media.ErrUncertainUpstreamAcceptance, sanitizeWithSecrets(err.Error(), secrets...)),
			}
		}
	}

	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}

	return &media.ProviderError{
		FeedbackKind: policy.FeedbackNetworkTemporary,
		Stage:        stage,
		StatusCode:   http.StatusBadGateway,
		Code:         media.ErrCodeUpstreamError,
		Message:      sanitizeWithSecrets(err.Error(), secrets...),
		UpstreamID:   upstreamID,
		Err:          err,
	}
}

// classifyTransportStatusError 将 *transport.StatusError 映射为 *media.ProviderError，
// 同时透传底层错误携带的响应头与 Retry-After（避免流式 429 冷却窗口被压平为默认 30s）。
func classifyTransportStatusError(
	stage media.ProviderStage,
	statusErr *transport.StatusError,
	upstreamID string,
	now time.Time,
	secrets ...string,
) *media.ProviderError {
	if statusErr == nil {
		return classifyStageHTTPError(stage, http.StatusBadGateway, nil, "", upstreamID, now, secrets...)
	}
	pe := classifyStageHTTPError(stage, statusErr.StatusCode(), statusErr.Headers, statusErr.Message, upstreamID, now, secrets...)
	if explicitWait := statusErr.RetryAfterDuration(); explicitWait > 0 && pe.RetryAfter <= 0 {
		pe.RetryAfter = explicitWait
	}
	return pe
}

func isPreSendDialFailure(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, transport.ErrInvalidTargetURL) {
		return true
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "connection refused") ||
		strings.Contains(lower, "actively refused") ||
		strings.Contains(lower, "no such host") ||
		strings.Contains(lower, "network is unreachable")
}

// classifyAssistantNoImage 将 Web 会话完成但未产出任何图片的结果分类为明确的失败（绝不把纯文本拒答当成成功）。
func classifyAssistantNoImage(
	assistantText string,
	blocked bool,
	streamError string,
	conversationID string,
	now time.Time,
	secrets ...string,
) *media.ProviderError {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if blocked {
		return &media.ProviderError{
			FeedbackKind: policy.FeedbackExplicitReject,
			Stage:        media.StageSubmit,
			StatusCode:   http.StatusBadRequest,
			Code:         "content_policy_violation",
			Message:      "image generation blocked by upstream moderation",
			UpstreamID:   conversationID,
		}
	}

	combined := strings.TrimSpace(firstNonEmpty(streamError, assistantText))
	safeMsg := sanitizeWithSecrets(combined, secrets...)

	if combined != "" {
		if reVerificationText.MatchString(combined) {
			return &media.ProviderError{
				FeedbackKind: policy.FeedbackVerificationRequired,
				Stage:        media.StageSubmit,
				StatusCode:   http.StatusForbidden,
				Code:         media.ErrCodeVerificationRequired,
				Message:      firstNonEmpty(safeMsg, "upstream human verification required"),
				UpstreamID:   conversationID,
			}
		}
		if reContentPolicyRefusal.MatchString(combined) {
			return &media.ProviderError{
				FeedbackKind: policy.FeedbackExplicitReject,
				Stage:        media.StageSubmit,
				StatusCode:   http.StatusBadRequest,
				Code:         "content_policy_violation",
				Message:      firstNonEmpty(safeMsg, "image request rejected by content policy"),
				UpstreamID:   conversationID,
			}
		}
		if reQuotaExhaustedText.MatchString(combined) {
			return &media.ProviderError{
				FeedbackKind: policy.FeedbackQuotaExhausted,
				Stage:        media.StageSubmit,
				StatusCode:   http.StatusTooManyRequests,
				Code:         media.ErrCodeInsufficientQuota,
				Message:      firstNonEmpty(safeMsg, "confirmed upstream image quota exhausted"),
				UpstreamID:   conversationID,
			}
		}
		if reRateLimitedText.MatchString(combined) {
			wait := parseUpstreamRetryAfter(nil, combined, now)
			return &media.ProviderError{
				FeedbackKind: policy.FeedbackRateLimited,
				Stage:        media.StageSubmit,
				StatusCode:   http.StatusTooManyRequests,
				Code:         media.ErrCodeRateLimitExceeded,
				RetryAfter:   wait,
				Message:      firstNonEmpty(safeMsg, "upstream image rate limit exceeded"),
				UpstreamID:   conversationID,
			}
		}
		if reTechnicalErrorText.MatchString(combined) {
			return &media.ProviderError{
				FeedbackKind: policy.FeedbackNetworkTemporary,
				Stage:        media.StageSubmit,
				StatusCode:   http.StatusBadGateway,
				Code:         media.ErrCodeUpstreamError,
				Message:      firstNonEmpty(safeMsg, "upstream reported technical error without image output"),
				UpstreamID:   conversationID,
			}
		}
	}

	// 纯文本回复无图或空输出：明确拒绝，禁止当成生图成功
	return &media.ProviderError{
		FeedbackKind: policy.FeedbackExplicitReject,
		Stage:        media.StageSubmit,
		StatusCode:   http.StatusBadRequest,
		Code:         "no_image_generated",
		Message:      firstNonEmpty(safeMsg, "upstream completed response without generating an image"),
		UpstreamID:   conversationID,
	}
}

// classifyCodexStreamError 将 Codex Responses SSE 流中的结构化错误映射为 5 类 *media.ProviderError。
func classifyCodexStreamError(
	code string,
	message string,
	resetsAt int64,
	resetsInSeconds int,
	upstreamID string,
	now time.Time,
	secrets ...string,
) *media.ProviderError {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	combined := strings.TrimSpace(code + " " + message)
	safeMsg := sanitizeWithSecrets(firstNonEmpty(message, code, "codex image generation error"), secrets...)

	var wait time.Duration
	if resetsInSeconds > 0 {
		wait = time.Duration(resetsInSeconds) * time.Second
	} else if resetsAt > now.Unix() {
		wait = time.Duration(resetsAt-now.Unix()) * time.Second
	}
	if wait <= 0 {
		wait = parseUpstreamRetryAfter(nil, combined, now)
	}

	if reVerificationText.MatchString(combined) {
		return &media.ProviderError{
			FeedbackKind: policy.FeedbackVerificationRequired,
			Stage:        media.StageSubmit,
			StatusCode:   http.StatusForbidden,
			Code:         media.ErrCodeVerificationRequired,
			Message:      safeMsg,
			UpstreamID:   upstreamID,
		}
	}
	if reContentPolicyRefusal.MatchString(combined) {
		return &media.ProviderError{
			FeedbackKind: policy.FeedbackExplicitReject,
			Stage:        media.StageSubmit,
			StatusCode:   http.StatusBadRequest,
			Code:         "content_policy_violation",
			Message:      safeMsg,
			UpstreamID:   upstreamID,
		}
	}
	if reQuotaExhaustedText.MatchString(combined) {
		return &media.ProviderError{
			FeedbackKind: policy.FeedbackQuotaExhausted,
			Stage:        media.StageSubmit,
			StatusCode:   http.StatusTooManyRequests,
			Code:         media.ErrCodeInsufficientQuota,
			Message:      safeMsg,
			UpstreamID:   upstreamID,
		}
	}
	lower := strings.ToLower(combined)
	if reRateLimitedText.MatchString(combined) ||
		strings.Contains(lower, "rate_limit") ||
		strings.Contains(lower, "usage_cap") ||
		strings.Contains(lower, "too_many") ||
		wait > 0 {
		return &media.ProviderError{
			FeedbackKind: policy.FeedbackRateLimited,
			Stage:        media.StageSubmit,
			StatusCode:   http.StatusTooManyRequests,
			Code:         media.ErrCodeRateLimitExceeded,
			RetryAfter:   wait,
			Message:      safeMsg,
			UpstreamID:   upstreamID,
		}
	}
	if strings.Contains(lower, "invalid_request") || strings.Contains(lower, "bad_request") || strings.Contains(lower, "unsupported") {
		return &media.ProviderError{
			FeedbackKind: policy.FeedbackExplicitReject,
			Stage:        media.StageSubmit,
			StatusCode:   http.StatusBadRequest,
			Code:         firstNonEmpty(strings.TrimSpace(code), "request_rejected"),
			Message:      safeMsg,
			UpstreamID:   upstreamID,
		}
	}

	return &media.ProviderError{
		FeedbackKind: policy.FeedbackNetworkTemporary,
		Stage:        media.StageSubmit,
		StatusCode:   http.StatusBadGateway,
		Code:         media.ErrCodeUpstreamError,
		Message:      safeMsg,
		UpstreamID:   upstreamID,
	}
}

// parseUpstreamRetryAfter 从响应头（Retry-After / X-RateLimit-Reset-After）与 JSON/文本响应体
// （reset_after / resets_at / resets_in_seconds / clears_in / retry_after）提取等待时间。
func parseUpstreamRetryAfter(headers map[string]string, body string, now time.Time) time.Duration {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if rawHeader := transport.HeaderGet(headers, "retry-after", "x-ratelimit-reset-after"); rawHeader != "" {
		if d, ok := policy.ParseRetryAfter(rawHeader, now); ok && d > 0 {
			return d
		}
	}

	trimmed := strings.TrimSpace(body)
	if strings.HasPrefix(trimmed, "{") {
		var raw map[string]any
		if json.Unmarshal([]byte(trimmed), &raw) == nil {
			for _, candidate := range []map[string]any{
				raw,
				asMap(raw["error"]),
				asMap(raw["detail"]),
			} {
				if d, ok := extractResetDurationFromMap(candidate, now); ok && d > 0 {
					return d
				}
			}
		}
	}

	// 兜底从被脱敏改写过的 JSON 片段中直接匹配重置秒数或目标时间戳
	if m := reStructuredResetSeconds.FindStringSubmatch(trimmed); len(m) == 2 {
		if secs, err := strconv.ParseFloat(m[1], 64); err == nil && secs > 0 {
			return time.Duration(secs * float64(time.Second))
		}
	}
	if m := reStructuredResetAt.FindStringSubmatch(trimmed); len(m) == 2 {
		if d, ok := extractResetDurationFromMap(map[string]any{"reset_after": m[1]}, now); ok && d > 0 {
			return d
		}
	}

	if m := reRelativeWaitText.FindStringSubmatch(trimmed); len(m) == 3 {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
			unit := strings.ToLower(m[2])
			switch {
			case strings.HasPrefix(unit, "h") || unit == "小时":
				return time.Duration(n) * time.Hour
			case strings.HasPrefix(unit, "m") || unit == "分钟":
				return time.Duration(n) * time.Minute
			case strings.HasPrefix(unit, "s") || unit == "秒":
				return time.Duration(n) * time.Second
			}
		}
	}
	return 0
}

func extractResetDurationFromMap(obj map[string]any, now time.Time) (time.Duration, bool) {
	if len(obj) == 0 {
		return 0, false
	}
	for _, key := range []string{"resets_in_seconds", "clears_in", "retry_after", "retry_after_seconds", "reset_after_seconds"} {
		if secs, ok := asPositiveFloat(obj[key]); ok {
			return time.Duration(secs * float64(time.Second)), true
		}
	}
	for _, key := range []string{"reset_after", "resets_at", "reset_at"} {
		val := obj[key]
		switch typed := val.(type) {
		case string:
			s := strings.TrimSpace(typed)
			if s == "" {
				continue
			}
			if secs, err := strconv.ParseFloat(s, 64); err == nil && secs > 0 {
				// 区分相对秒数与 Unix 时间戳
				if secs > 1_000_000_000 {
					if int64(secs) > now.Unix() {
						return time.Duration(int64(secs)-now.Unix()) * time.Second, true
					}
				} else {
					return time.Duration(secs * float64(time.Second)), true
				}
			}
			if parsed, err := time.Parse(time.RFC3339Nano, s); err == nil && parsed.After(now) {
				return parsed.Sub(now), true
			}
			if d, ok := policy.ParseRetryAfter(s, now); ok && d > 0 {
				return d, true
			}
		default:
			if num, ok := asPositiveFloat(val); ok && int64(num) > now.Unix() {
				return time.Duration(int64(num)-now.Unix()) * time.Second, true
			}
		}
	}
	return 0, false
}

func extractUpstreamErrorCode(body string) string {
	trimmed := strings.TrimSpace(body)
	if !strings.HasPrefix(trimmed, "{") {
		return ""
	}
	var raw map[string]any
	if json.Unmarshal([]byte(trimmed), &raw) != nil {
		return ""
	}
	for _, candidate := range []map[string]any{asMap(raw["error"]), asMap(raw["detail"]), raw} {
		if candidate == nil {
			continue
		}
		if code := strings.TrimSpace(asString(candidate["code"])); code != "" {
			return code
		}
		if errStr := strings.TrimSpace(asString(candidate["error"])); errStr != "" && !strings.Contains(errStr, " ") {
			return errStr
		}
	}
	return ""
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func asPositiveFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, n > 0
	case int:
		return float64(n), n > 0
	case int64:
		return float64(n), n > 0
	case json.Number:
		f, err := n.Float64()
		return f, err == nil && f > 0
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(n), 64)
		return f, err == nil && f > 0
	default:
		return 0, false
	}
}
