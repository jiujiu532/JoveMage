package vivify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/policy"
	"github.com/jiujiu532/jovemage/internal/transport"
)

func emitVivifySubStage(fn channels.SubStageSink, subStage, status, reason string) {
	if fn != nil {
		fn(subStage, status, reason)
	}
}

var sharedDefaultTransport = sync.OnceValue(func() transport.Transport {
	return transport.NewGoTransport()
})

// ConfigView 抽象渠道配置读取接口（*config.Store 天然满足）。
type ConfigView interface {
	ChannelValue(channelID, key string) (any, bool)
}

// Config 定义 Vivify 纯 Go 插件的构造配置。
type Config struct {
	// BaseURL 自定义上游基础地址（为空时默认 https://vivify.video，便于本地 MockUpstream 离线测试）。
	BaseURL string
	// Transport 自定义纯 Go 传输器（为空时默认 transport.NewGoTransport()）。
	Transport transport.Transport
	// RequestTimeout 单次提交、轮询查询与下载图片的超时时间（<=0 时默认 60s）。
	RequestTimeout time.Duration
	// ProbeTimeout 额度探测与已有会话核验请求超时时间（<=0 时默认 30s）。
	ProbeTimeout time.Duration
	// PollInterval 异步生图任务状态轮询间隔（<=0 时默认 2s）。
	PollInterval time.Duration
	// PollTimeout 异步生图任务轮询总超时（<=0 时默认 180s）。
	PollTimeout time.Duration
	// DefaultProxy 缺省出口代理地址（请求与账号未覆盖时生效）。
	DefaultProxy string
	// RequireProxy 是否默认强制要求所有出站请求经过代理（代理失效时严禁直连）。
	RequireProxy bool
	// MinCredits 判定账号可用的最小积分阈值（<=0 时默认使用 Meter.MinCost() 即 5）。
	MinCredits int
	// Now 可选注入时钟函数（用于 Retry-After 与超时测试）。
	Now func() time.Time
}

// LoadConfig 从配置视图读取 channels.vivify 运行时参数并填充安全默认值。
func LoadConfig(view ConfigView) Config {
	cfg := Config{
		BaseURL:        DefaultBaseURL,
		RequestTimeout: DefaultRequestTimeout,
		ProbeTimeout:   DefaultProbeTimeout,
		PollInterval:   DefaultPollInterval,
		PollTimeout:    DefaultPollTimeout,
	}
	if view == nil {
		return cfg
	}
	if v, ok := view.ChannelValue(ChannelID, "base_url"); ok {
		if text := scalarString(v); text != "" {
			cfg.BaseURL = NormalizeBaseURL(text)
		}
	}
	if v, ok := view.ChannelValue(ChannelID, "poll_interval_sec"); ok {
		if secs, okNum := parseFiniteFloat(v); okNum && secs > 0 {
			cfg.PollInterval = time.Duration(secs * float64(time.Second))
		}
	}
	if v, ok := view.ChannelValue(ChannelID, "gen_timeout_sec"); ok {
		if secs, okNum := parseFiniteFloat(v); okNum && secs > 0 {
			cfg.PollTimeout = time.Duration(secs * float64(time.Second))
		}
	}
	if v, ok := view.ChannelValue(ChannelID, "timeout"); ok {
		if secs, okNum := parseFiniteFloat(v); okNum && secs > 0 {
			cfg.RequestTimeout = time.Duration(secs * float64(time.Second))
		}
	}
	return cfg
}

// Plugin 是 Vivify 渠道纯 Go 适配器，实现 channels.ImageProvider，
// 并暴露 QuotaProbe()、ChannelProbe()、Refresher() 与 Meter() 能力。
type Plugin struct {
	BaseURL        string
	Transport      transport.Transport
	RequestTimeout time.Duration
	ProbeTimeout   time.Duration
	PollInterval   time.Duration
	PollTimeout    time.Duration
	DefaultProxy   string
	RequireProxy   bool
	MinCredits     int
	Now            func() time.Time
}

// NewPlugin 使用显式 Config 创建 Vivify 纯 Go 插件实例。
// 未注入 Transport 时默认使用纯 Go 标准库 transport.NewGoTransport()。
func NewPlugin(cfg Config) *Plugin {
	tr := cfg.Transport
	if tr == nil {
		tr = transport.NewGoTransport()
	}
	reqTimeout := cfg.RequestTimeout
	if reqTimeout <= 0 {
		reqTimeout = DefaultRequestTimeout
	}
	probeTimeout := cfg.ProbeTimeout
	if probeTimeout <= 0 {
		probeTimeout = DefaultProbeTimeout
	}
	pollInterval := cfg.PollInterval
	if pollInterval <= 0 {
		pollInterval = DefaultPollInterval
	} else if pollInterval < MinPollInterval {
		pollInterval = MinPollInterval
	}
	pollTimeout := cfg.PollTimeout
	if pollTimeout <= 0 {
		pollTimeout = DefaultPollTimeout
	} else if pollTimeout < MinPollTimeout {
		pollTimeout = MinPollTimeout
	}
	return &Plugin{
		BaseURL:        NormalizeBaseURL(cfg.BaseURL),
		Transport:      tr,
		RequestTimeout: reqTimeout,
		ProbeTimeout:   probeTimeout,
		PollInterval:   pollInterval,
		PollTimeout:    pollTimeout,
		DefaultProxy:   strings.TrimSpace(cfg.DefaultProxy),
		RequireProxy:   cfg.RequireProxy,
		MinCredits:     cfg.MinCredits,
		Now:            cfg.Now,
	}
}

// New 是面向组合根装配的便捷构造函数：接收可选 Transport 与可选 ConfigView（如 *config.Store）。
func New(tr transport.Transport, views ...ConfigView) *Plugin {
	var view ConfigView
	if len(views) > 0 {
		view = views[0]
	}
	cfg := LoadConfig(view)
	cfg.Transport = tr
	return NewPlugin(cfg)
}

// QuotaProbe 返回绑定当前插件传输器与代理配置的 channels.QuotaProbe。
func (p *Plugin) QuotaProbe() channels.QuotaProbe {
	if p == nil {
		return NewQuotaProbe(nil)
	}
	return NewQuotaProbe(p)
}

// ChannelProbe 返回只产出四态结论的 channels.ChannelProbe。
func (p *Plugin) ChannelProbe() channels.ChannelProbe {
	if p == nil {
		return &ChannelProbe{quota: NewQuotaProbe(nil)}
	}
	return &ChannelProbe{quota: NewQuotaProbe(p)}
}

// Refresher 返回已有账号会话校验与续期器 channels.CredentialRefresher。
func (p *Plugin) Refresher() channels.CredentialRefresher {
	if p == nil {
		return &Refresher{plugin: NewPlugin(Config{})}
	}
	return &Refresher{plugin: p}
}

// Meter 返回 Vivify 本地硬积分计量器 channels.ChannelMeter。
func (p *Plugin) Meter() channels.ChannelMeter {
	return NewMeter()
}

// Edit 严格拒绝任何图片编辑或参考图请求（R13 / AC13）：在发起任何网络请求前直接返回 400 unsupported_operation（0 出站）。
func (p Plugin) Edit(_ context.Context, _ channels.EditRequest) (channels.MediaResult, error) {
	return channels.MediaResult{}, &media.ServiceError{
		HTTPStatus: http.StatusBadRequest,
		Code:       media.ErrCodeUnsupportedOperation,
		Type:       media.ErrTypeInvalidRequest,
		Message:    "vivify channel does not support image editing or reference images",
	}
}

// Generate 执行 Vivify 纯 Go 文生图全链路：
//  1. 严格前置校验 8 个注册模型 ID、Prompt、N（1..4）与已有账号凭据（拒绝非 vivify 渠道凭据）；
//  2. 解析出口代理与 RequireProxy，全阶段（提交、轮询、图片下载）统一透传；
//  3. 提交文生图任务，按需异步轮询终态，下载并校验真实图像字节（PNG/JPEG/GIF/WebP）；
//  4. 遇到限流、积分耗尽、CF 验证挑战、内容拒绝或提交断连时精确映射 *media.ProviderError。
func (p Plugin) Generate(ctx context.Context, req channels.ImageRequest) (channels.MediaResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return channels.MediaResult{}, err
	}

	// 1. 校验张数 N（默认 1，允许 1..4）
	n := req.N
	if n == 0 {
		n = 1
	}
	if n < MinGenerateCount || n > MaxGenerateCount {
		return channels.MediaResult{}, &media.ServiceError{
			HTTPStatus: http.StatusBadRequest,
			Code:       media.ErrCodeInvalidRequest,
			Type:       media.ErrTypeInvalidRequest,
			Message:    fmt.Sprintf("n must be between %d and %d", MinGenerateCount, MaxGenerateCount),
		}
	}

	// 2. 校验提示词
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		return channels.MediaResult{}, &media.ServiceError{
			HTTPStatus: http.StatusBadRequest,
			Code:       media.ErrCodeInvalidRequest,
			Type:       media.ErrTypeInvalidRequest,
			Message:    "prompt is required",
		}
	}

	// 3. 严格匹配 8 个已注册的 vivify-* 模型（未知模型 0 出站拒绝）
	spec, ok := ResolveImageModel(req.Model, req.Size, req.Quality, n)
	if !ok {
		return channels.MediaResult{}, &media.ServiceError{
			HTTPStatus: http.StatusBadRequest,
			Code:       media.ErrCodeUnknownModel,
			Type:       media.ErrTypeInvalidRequest,
			Message:    fmt.Sprintf("unknown or unsupported vivify image model %q", sanitizeText(req.Model)),
		}
	}

	// 4. 提取已有账号凭据与出口代理
	cred, credErr := extractCredential(req.AccessToken, req.Account)
	proxyURL, requireProxy, proxySecrets := resolveOutboundProxy(req.Proxy, req.RequireProxy, req.Account, p.DefaultProxy, p.RequireProxy)
	secrets := append(append([]string(nil), cred.Secrets...), proxySecrets...)

	if credErr != nil {
		return channels.MediaResult{}, &media.ProviderError{
			FeedbackKind: policy.FeedbackExplicitReject,
			Stage:        media.StageConnect,
			StatusCode:   http.StatusUnauthorized,
			Code:         media.ErrCodePermissionDenied,
			Message:      sanitizeText(credErr.Error(), secrets...),
		}
	}

	payload, payloadErr := BuildGeneratePayload(spec, prompt, n)
	if payloadErr != nil {
		return channels.MediaResult{}, &media.ServiceError{
			HTTPStatus: http.StatusBadRequest,
			Code:       media.ErrCodeInvalidRequest,
			Type:       media.ErrTypeInvalidRequest,
			Message:    sanitizeText(payloadErr.Error(), secrets...),
		}
	}

	accSkipSSL, _ := mapBool(req.Account, "skip_ssl_verify")
	skipSSLVerify := req.SkipSSLVerify || accSkipSSL

	// 5. 提交生图任务（StageSubmit）
	emitVivifySubStage(req.OnSubStage, observability.SubStageSubmit, observability.StageStatusStarted, "")
	submitted, submitErr := p.postBiz(ctx, media.StageSubmit, "/api/ai/generate", payload, cred, proxyURL, requireProxy, skipSSLVerify, "", secrets)
	if submitErr != nil {
		emitVivifySubStage(req.OnSubStage, observability.SubStageSubmit, observability.StageStatusFailed, "")
		return channels.MediaResult{}, submitErr
	}
	emitVivifySubStage(req.OnSubStage, observability.SubStageSubmit, observability.StageStatusOK, "")

	taskID, taskIDConflict := extractConsistentTaskID(submitted)
	if taskIDConflict {
		return channels.MediaResult{}, &media.ProviderError{
			FeedbackKind:        policy.FeedbackNetworkTemporary,
			Stage:               media.StageSubmit,
			StatusCode:          http.StatusBadGateway,
			Code:                media.ErrCodeVerificationPending,
			Message:             "vivify generate response returned conflicting id and taskId",
			Accepted:            true,
			UncertainAcceptance: true,
			Err:                 media.ErrUncertainUpstreamAcceptance,
		}
	}
	status := strings.ToLower(strings.TrimSpace(scalarString(submitted["status"])))
	initialURLs := ExtractImageURLs(submitted)

	// 收到可信异步受理 taskID（且非即时终态失败）后，立即同步触发受理检查点通知；
	// 通知失败绝不包装为可重试的生成错误重提，容错后继续后续轮询/取图流程。
	if taskID != "" && !(isTerminalStatus(status) && !isSuccessStatus(status)) && req.OnAccepted != nil {
		_ = req.OnAccepted(ctx, channels.AcceptanceCheckpoint{
			ChannelID:       ChannelID,
			LineID:          LineID,
			Mode:            channels.RecoveryModeVivifyTask,
			ExpectedCount:   n,
			TaskIDs:         []string{taskID},
			Complete:        true,
			ProviderBaseURL: NormalizeBaseURL(p.BaseURL),
		})
	}

	// 6. 判断直返终态或进入异步轮询（StagePoll）
	var finalTask map[string]any
	switch {
	case isTerminalStatus(status):
		finalTask = submitted
	case status == "" && len(initialURLs) > 0:
		finalTask = submitted
		status = "success"
	case taskID != "":
		polled, pollErr := p.waitTask(ctx, taskID, cred, proxyURL, requireProxy, skipSSLVerify, secrets, req.OnSubStage)
		if pollErr != nil {
			return channels.MediaResult{}, promoteVivifyAcceptedError(pollErr, taskID)
		}
		finalTask = polled
		status = strings.ToLower(strings.TrimSpace(scalarString(finalTask["status"])))
	default:
		return channels.MediaResult{}, &media.ProviderError{
			FeedbackKind:        policy.FeedbackNetworkTemporary,
			Stage:               media.StageSubmit,
			StatusCode:          http.StatusBadGateway,
			Code:                media.ErrCodeVerificationPending,
			Message:             "vivify generate response missing task id and output images",
			Accepted:            true,
			UncertainAcceptance: true,
			Err:                 media.ErrUncertainUpstreamAcceptance,
		}
	}

	upstreamID := firstNonEmpty(taskID, scalarString(finalTask["id"]), scalarString(finalTask["taskId"]))
	if !isSuccessStatus(status) {
		// 若终态标为失败但仍携带输出 URL，结果矛盾，不得直接判失败释放防重。
		if len(ExtractImageURLs(finalTask)) > 0 {
			return channels.MediaResult{}, &media.ProviderError{
				FeedbackKind:        policy.FeedbackNetworkTemporary,
				Stage:               media.StagePoll,
				StatusCode:          http.StatusBadGateway,
				Code:                media.ErrCodeVerificationPending,
				Message:             "vivify task reported failed status with output image URLs",
				Accepted:            true,
				UncertainAcceptance: true,
				UpstreamID:          upstreamID,
				Err:                 media.ErrUncertainUpstreamAcceptance,
			}
		}
		failErr := classifyTaskFailure(finalTask, upstreamID, p.clockNow(), secrets)
		if failErr != nil {
			failErr.TerminalFailed = true
		}
		return channels.MediaResult{}, failErr
	}

	rawURLs := ExtractImageURLs(finalTask)
	if len(rawURLs) != n {
		return channels.MediaResult{}, &media.ProviderError{
			FeedbackKind:        policy.FeedbackNetworkTemporary,
			Stage:               media.StagePoll,
			StatusCode:          http.StatusBadGateway,
			Code:                media.ErrCodeVerificationPending,
			Message:             fmt.Sprintf("vivify task output image count mismatch: got %d, expected %d", len(rawURLs), n),
			Accepted:            true,
			UncertainAcceptance: true,
			UpstreamID:          upstreamID,
			Err:                 media.ErrUncertainUpstreamAcceptance,
		}
	}

	// 7. 下载并严格校验每张结果图片的真实图像字节（StageDownload）
	images := make([]channels.GeneratedImage, 0, len(rawURLs))
	var firstExt string
	for idx, rawImgURL := range rawURLs {
		emitVivifySubStage(req.OnSubStage, observability.SubStageDownload, observability.StageStatusStarted, "")
		imgBytes, mimeType, ext, resolvedURL, dlErr := p.downloadAndValidateImage(
			ctx,
			rawImgURL,
			idx,
			upstreamID,
			proxyURL,
			requireProxy,
			skipSSLVerify,
			secrets,
		)
		if dlErr != nil {
			emitVivifySubStage(req.OnSubStage, observability.SubStageDownload, observability.StageStatusFailed, "")
			return channels.MediaResult{}, promoteVivifyAcceptedError(dlErr, upstreamID)
		}
		emitVivifySubStage(req.OnSubStage, observability.SubStageDownload, observability.StageStatusOK, "")
		if idx == 0 {
			firstExt = ext
		}
		images = append(images, channels.GeneratedImage{
			Bytes:       imgBytes,
			ContentType: mimeType,
			URL:         resolvedURL,
		})
	}

	return channels.MediaResult{
		Bytes:      images[0].Bytes,
		URL:        images[0].URL,
		Ext:        strings.TrimPrefix(firstExt, "."),
		UpstreamID: upstreamID,
		Model:      spec.ChannelModel,
		Operation:  string(media.OpGenerate),
		ChannelID:  ChannelID,
		LineID:     LineID,
		Images:     images,
	}, nil
}

// PollAcceptedTask 实现 channels.UpstreamTaskRecoveryProvider：
// 对已持久化的 Vivify 原任务执行单次只读 /api/ai/query 查询（不嵌套轮询、绝不调用 /api/ai/generate），
// 并在终态成功且输出张数精确等于 ExpectedCount 时按原序下载并校验全部真实图像字节。
func (p Plugin) PollAcceptedTask(ctx context.Context, req channels.UpstreamRecoveryRequest) (channels.UpstreamRecoveryResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if req.Mode != channels.RecoveryModeVivifyTask || len(req.TaskIDs) != 1 || req.ExpectedCount <= 0 {
		return channels.UpstreamRecoveryResult{
			Status:     channels.UpstreamPollUncertain,
			ReasonCode: "invalid_recovery_request",
			Err:        errors.New("vivify poll request requires mode=vivify_task, single task_id and expected_count > 0"),
		}, nil
	}
	taskID := strings.TrimSpace(req.TaskIDs[0])
	if taskID == "" {
		return channels.UpstreamRecoveryResult{
			Status:     channels.UpstreamPollUncertain,
			ReasonCode: "invalid_recovery_request",
			Err:        errors.New("vivify poll request task_id must not be empty"),
		}, nil
	}
	if err := ctx.Err(); err != nil {
		return channels.UpstreamRecoveryResult{
			Status:     channels.UpstreamPollUncertain,
			UpstreamID: taskID,
			ReasonCode: "poll_interrupted",
			Err:        err,
		}, nil
	}

	cred, credErr := extractCredential(req.AccessToken, req.Account)
	proxyURL, requireProxy, proxySecrets := resolveOutboundProxy(req.Proxy, req.RequireProxy, req.Account, p.DefaultProxy, p.RequireProxy)
	secrets := append(append([]string(nil), cred.Secrets...), proxySecrets...)
	if credErr != nil {
		return channels.UpstreamRecoveryResult{
			Status:     channels.UpstreamPollUncertain,
			UpstreamID: taskID,
			ReasonCode: "credential_invalid",
			Err:        errors.New(sanitizeText(credErr.Error(), secrets...)),
		}, nil
	}

	accSkipSSL, _ := mapBool(req.Account, "skip_ssl_verify")
	skipSSLVerify := req.SkipSSLVerify || accSkipSSL

	// 单次只读查询原任务状态，单次查询保持有界超时，下载阶段使用外层 ctx 预算，绝不嵌套循环或发起生成。
	statusTimeout := media.DefaultRecoveryPollTimeout
	if p.RequestTimeout > 0 && p.RequestTimeout < statusTimeout {
		statusTimeout = p.RequestTimeout
	}
	statusCtx, cancelStatus := context.WithTimeout(ctx, statusTimeout)
	task, pollErr := p.postBiz(
		statusCtx,
		media.StagePoll,
		"/api/ai/query",
		map[string]any{"taskId": taskID},
		cred,
		proxyURL,
		requireProxy,
		skipSSLVerify,
		taskID,
		secrets,
	)
	cancelStatus()
	if pollErr != nil {
		return classifyVivifyRecoveryPollError(taskID, pollErr), nil
	}

	if !matchesRequestedTaskID(task, taskID) {
		return channels.UpstreamRecoveryResult{
			Status:     channels.UpstreamPollUncertain,
			UpstreamID: taskID,
			ReasonCode: "upstream_task_id_mismatch",
			Err:        errors.New("vivify query response task id does not match requested taskId"),
		}, nil
	}

	status := strings.ToLower(strings.TrimSpace(scalarString(task["status"])))
	rawURLs := ExtractImageURLs(task)
	if status == "" {
		return channels.UpstreamRecoveryResult{
			Status:     channels.UpstreamPollUncertain,
			UpstreamID: taskID,
			ReasonCode: "empty_poll_result",
			Err:        errors.New("vivify query response missing status"),
		}, nil
	}
	if !isTerminalStatus(status) {
		return channels.UpstreamRecoveryResult{
			Status:     channels.UpstreamPollPending,
			UpstreamID: taskID,
			ReasonCode: "upstream_pending",
		}, nil
	}

	if !isSuccessStatus(status) {
		if len(rawURLs) > 0 {
			return channels.UpstreamRecoveryResult{
				Status:     channels.UpstreamPollUncertain,
				UpstreamID: taskID,
				ReasonCode: "status_output_conflict",
				Err:        errors.New("vivify task reported failed status with output image URLs"),
			}, nil
		}
		failErr := classifyTaskFailure(task, taskID, p.clockNow(), secrets)
		if failErr != nil {
			failErr.TerminalFailed = true
		}
		return channels.UpstreamRecoveryResult{
			Status:     channels.UpstreamPollFailed,
			UpstreamID: taskID,
			ReasonCode: "upstream_task_failed",
			Err:        failErr,
		}, nil
	}

	if len(rawURLs) != req.ExpectedCount {
		return channels.UpstreamRecoveryResult{
			Status:     channels.UpstreamPollUncertain,
			UpstreamID: taskID,
			ReasonCode: "output_count_mismatch",
			Err:        fmt.Errorf("vivify poll output image count mismatch: got %d, expected %d", len(rawURLs), req.ExpectedCount),
		}, nil
	}

	images := make([]channels.GeneratedImage, 0, len(rawURLs))
	for idx, rawImgURL := range rawURLs {
		imgBytes, mimeType, _, resolvedURL, dlErr := p.downloadAndValidateImage(
			ctx,
			rawImgURL,
			idx,
			taskID,
			proxyURL,
			requireProxy,
			skipSSLVerify,
			secrets,
		)
		if dlErr != nil {
			return classifyVivifyRecoveryDownloadError(taskID, dlErr), nil
		}
		images = append(images, channels.GeneratedImage{
			Bytes:       imgBytes,
			ContentType: mimeType,
			URL:         resolvedURL,
		})
	}

	return channels.UpstreamRecoveryResult{
		Status:     channels.UpstreamPollSucceeded,
		Images:     images,
		UpstreamID: taskID,
		ReasonCode: "succeeded",
	}, nil
}

func extractConsistentTaskID(obj map[string]any) (string, bool) {
	if len(obj) == 0 {
		return "", false
	}
	id := strings.TrimSpace(scalarString(obj["id"]))
	taskID := strings.TrimSpace(scalarString(obj["taskId"]))
	if id != "" && taskID != "" && id != taskID {
		return "", true
	}
	return firstNonEmpty(taskID, id), false
}

func matchesRequestedTaskID(obj map[string]any, wantTaskID string) bool {
	want := strings.TrimSpace(wantTaskID)
	if want == "" || len(obj) == 0 {
		return true
	}
	id := strings.TrimSpace(scalarString(obj["id"]))
	taskID := strings.TrimSpace(scalarString(obj["taskId"]))
	if id != "" && id != want {
		return false
	}
	if taskID != "" && taskID != want {
		return false
	}
	return true
}

// promoteVivifyAcceptedError 在 Vivify 任务已受理（已取得 taskID 或终态结果）后的轮询/下载错误上强制标记 Accepted=true；
// 对非风控冷却类错误（或 401）同步标记 UncertainAcceptance=true 并包装 ErrUncertainUpstreamAcceptance，杜绝错误转 failed 或释放防重。
func promoteVivifyAcceptedError(err error, upstreamID string) error {
	if err == nil {
		return nil
	}
	var pe *media.ProviderError
	if errors.As(err, &pe) && pe != nil {
		pe.Accepted = true
		pe.TerminalFailed = false
		if pe.UpstreamID == "" && upstreamID != "" {
			pe.UpstreamID = upstreamID
		}
		if pe.UncertainAcceptance {
			return pe
		}
		if pe.StatusCode != http.StatusUnauthorized &&
			(pe.FeedbackKind == policy.FeedbackRateLimited ||
				pe.FeedbackKind == policy.FeedbackVerificationRequired ||
				pe.FeedbackKind == policy.FeedbackQuotaExhausted) {
			return pe
		}
		pe.UncertainAcceptance = true
		if pe.Code == "" || pe.Code == media.ErrCodeUpstreamError {
			pe.Code = media.ErrCodeVerificationPending
		}
		if pe.Err != nil {
			if !errors.Is(pe.Err, media.ErrUncertainUpstreamAcceptance) {
				pe.Err = &multiUnwrapError{
					msg:  firstNonEmpty(pe.Message, pe.Err.Error()),
					errs: []error{media.ErrUncertainUpstreamAcceptance, pe.Err},
				}
			}
		} else {
			pe.Err = media.ErrUncertainUpstreamAcceptance
		}
		return pe
	}
	return &media.ProviderError{
		FeedbackKind:        policy.FeedbackNetworkTemporary,
		Stage:               media.StagePoll,
		StatusCode:          http.StatusBadGateway,
		Code:                media.ErrCodeVerificationPending,
		Message:             err.Error(),
		Accepted:            true,
		UncertainAcceptance: true,
		UpstreamID:          upstreamID,
		Err:                 &multiUnwrapError{msg: err.Error(), errs: []error{media.ErrUncertainUpstreamAcceptance, err}},
	}
}

func classifyVivifyRecoveryPollError(taskID string, err error) channels.UpstreamRecoveryResult {
	res := channels.UpstreamRecoveryResult{
		Status:     channels.UpstreamPollUncertain,
		UpstreamID: taskID,
		ReasonCode: "upstream_poll_uncertain",
		Err:        err,
	}
	if errors.Is(err, transport.ErrProxyRequired) || errors.Is(err, transport.ErrProxyUnavailable) {
		res.ReasonCode = "proxy_unavailable"
		return res
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		res.ReasonCode = "poll_interrupted"
		return res
	}
	var pe *media.ProviderError
	if errors.As(err, &pe) && pe != nil {
		if pe.RetryAfter > 0 {
			res.RetryAfter = pe.RetryAfter
		}
		switch {
		case pe.Code == media.ErrCodeProxyUnavailable:
			res.ReasonCode = "proxy_unavailable"
		case pe.StatusCode == http.StatusTooManyRequests || pe.FeedbackKind == policy.FeedbackRateLimited:
			res.ReasonCode = "upstream_rate_limited"
		case pe.FeedbackKind == policy.FeedbackVerificationRequired:
			res.ReasonCode = "upstream_verification_required"
		case pe.StatusCode == http.StatusUnauthorized || pe.StatusCode == http.StatusForbidden:
			res.ReasonCode = "upstream_auth_rejected"
		case pe.StatusCode == http.StatusNotFound:
			res.ReasonCode = "upstream_task_not_found"
		}
	}
	return res
}

func classifyVivifyRecoveryDownloadError(taskID string, err error) channels.UpstreamRecoveryResult {
	res := classifyVivifyRecoveryPollError(taskID, err)
	if res.ReasonCode == "upstream_poll_uncertain" {
		res.ReasonCode = "download_or_validate_failed"
	}
	return res
}

func (p Plugin) postBiz(
	ctx context.Context,
	stage media.ProviderStage,
	apiPath string,
	payload map[string]any,
	cred authCredential,
	proxyURL string,
	requireProxy bool,
	skipSSLVerify bool,
	upstreamID string,
	secrets []string,
) (map[string]any, error) {
	headers := AuthHeaders(cred.CookieHeader, p.BaseURL, "application/json")
	if cred.UserAgent != "" {
		headers["User-Agent"] = cred.UserAgent
	}

	preCtxErr := ctx.Err()
	resp, err := p.transport().Do(ctx, transport.Request{
		Method:        http.MethodPost,
		URL:           NormalizeBaseURL(p.BaseURL) + apiPath,
		Headers:       headers,
		Body:          transport.JSONBody(payload),
		Proxy:         proxyURL,
		RequireProxy:  requireProxy,
		SkipSSLVerify: skipSSLVerify,
		Timeout:       p.requestTimeout(),
	})
	now := p.clockNow()
	if err != nil {
		classified := classifyTransportFailure(stage, preCtxErr, err, upstreamID, now, secrets)
		if stage != media.StageSubmit && (errors.Is(err, transport.ErrProxyRequired) || errors.Is(err, transport.ErrProxyUnavailable)) {
			var pe *media.ProviderError
			if errors.As(classified, &pe) && pe != nil {
				pe.Code = media.ErrCodeProxyUnavailable
				if !errors.Is(pe.Err, transport.ErrProxyUnavailable) && errors.Is(err, transport.ErrProxyUnavailable) {
					pe.Err = &multiUnwrapError{msg: pe.Message, errs: []error{pe.Err, transport.ErrProxyUnavailable}}
				}
			}
		}
		return nil, classified
	}

	rawBody := resp.Text()
	if resp.Status < 200 || resp.Status >= 300 {
		return nil, classifyHTTPFailure(stage, resp.Status, resp.Headers, rawBody, upstreamID, now, secrets)
	}

	// 即使 HTTP 200，若上游被网关替换为 HTML 挑战页或空文本，也绝不伪装成功。
	if isVerificationChallenge(resp.Status, resp.Headers, rawBody) {
		return nil, classifyHTTPFailure(stage, http.StatusForbidden, resp.Headers, rawBody, upstreamID, now, secrets)
	}
	trimmed := strings.TrimSpace(rawBody)
	if trimmed == "" || trimmed == "null" {
		return nil, newVivifyAmbiguousBodyError(stage, upstreamID, fmt.Sprintf("vivify %s returned empty body", stage))
	}

	var envelope map[string]any
	if err := json.Unmarshal([]byte(trimmed), &envelope); err != nil {
		return nil, newVivifyAmbiguousBodyError(stage, upstreamID, sanitizeText(fmt.Sprintf("vivify %s returned non-JSON body: %s", stage, trimmed), secrets...))
	}

	if rawCode, hasCode := envelope["code"]; hasCode && rawCode != nil {
		codeFloat, ok := parseFiniteFloat(rawCode)
		if !ok {
			return nil, newVivifyAmbiguousBodyError(stage, upstreamID, fmt.Sprintf("vivify %s returned invalid business code", stage))
		}
		bizCode := int(codeFloat)
		if bizCode != 0 {
			bizMsg := scalarString(envelope["message"])
			return nil, classifyBizFailure(stage, bizCode, bizMsg, resp.Headers, trimmed, upstreamID, now, secrets)
		}
		dataMap, ok := envelope["data"].(map[string]any)
		if !ok || len(dataMap) == 0 {
			return nil, newVivifyAmbiguousBodyError(stage, upstreamID, fmt.Sprintf("vivify %s returned empty data payload", stage))
		}
		return dataMap, nil
	}

	if len(envelope) == 0 {
		return nil, newVivifyAmbiguousBodyError(stage, upstreamID, fmt.Sprintf("vivify %s returned empty JSON object", stage))
	}
	if dataMap, ok := envelope["data"].(map[string]any); ok && len(dataMap) > 0 {
		return dataMap, nil
	}
	return envelope, nil
}

// newVivifyAmbiguousBodyError 处理上游已返回 HTTP 200 但响应体为空、截断非 JSON 或 code=0 缺 data 的模糊场景：
// 当处于提交阶段（StageSubmit）时，上游可能已实际受理扣费，必须标记 Accepted/UncertainAcceptance 并包装 ErrUncertainUpstreamAcceptance，
// 严禁直接判 failed 释放幂等防重。
func newVivifyAmbiguousBodyError(stage media.ProviderStage, upstreamID, message string) *media.ProviderError {
	pe := &media.ProviderError{
		FeedbackKind: policy.FeedbackNetworkTemporary,
		Stage:        stage,
		StatusCode:   http.StatusBadGateway,
		Code:         media.ErrCodeUpstreamError,
		Message:      message,
		UpstreamID:   upstreamID,
	}
	if stage == media.StageSubmit {
		pe.Code = media.ErrCodeVerificationPending
		pe.Accepted = true
		pe.UncertainAcceptance = true
		pe.Err = media.ErrUncertainUpstreamAcceptance
	}
	return pe
}

func (p Plugin) waitTask(
	ctx context.Context,
	taskID string,
	cred authCredential,
	proxyURL string,
	requireProxy bool,
	skipSSLVerify bool,
	secrets []string,
	onSubStage channels.SubStageSink,
) (map[string]any, error) {
	interval := p.pollInterval()
	timeout := p.pollTimeout()
	deadline := p.clockNow().Add(timeout)

	for {
		if err := ctx.Err(); err != nil {
			return nil, &media.ProviderError{
				FeedbackKind:        policy.FeedbackNetworkTemporary,
				Stage:               media.StagePoll,
				StatusCode:          http.StatusGatewayTimeout,
				Code:                media.ErrCodeVerificationPending,
				Message:             sanitizeText(err.Error(), secrets...),
				UncertainAcceptance: strings.TrimSpace(taskID) != "",
				UpstreamID:          taskID,
				Err:                 &multiUnwrapError{msg: sanitizeText(err.Error(), secrets...), errs: []error{media.ErrUncertainUpstreamAcceptance, err}},
			}
		}

		emitVivifySubStage(onSubStage, observability.SubStagePoll, observability.StageStatusStarted, "")
		task, err := p.postBiz(
			ctx,
			media.StagePoll,
			"/api/ai/query",
			map[string]any{"taskId": taskID},
			cred,
			proxyURL,
			requireProxy,
			skipSSLVerify,
			taskID,
			secrets,
		)
		if err != nil {
			emitVivifySubStage(onSubStage, observability.SubStagePoll, observability.StageStatusFailed, "")
			return nil, err
		}
		emitVivifySubStage(onSubStage, observability.SubStagePoll, observability.StageStatusOK, "")

		if !matchesRequestedTaskID(task, taskID) {
			return nil, &media.ProviderError{
				FeedbackKind:        policy.FeedbackNetworkTemporary,
				Stage:               media.StagePoll,
				StatusCode:          http.StatusBadGateway,
				Code:                media.ErrCodeVerificationPending,
				Message:             "vivify query response task id does not match requested taskId",
				Accepted:            true,
				UncertainAcceptance: true,
				UpstreamID:          taskID,
				Err:                 media.ErrUncertainUpstreamAcceptance,
			}
		}

		status := strings.ToLower(strings.TrimSpace(scalarString(task["status"])))
		if isTerminalStatus(status) {
			return task, nil
		}

		if !p.clockNow().Before(deadline) {
			return nil, &media.ProviderError{
				FeedbackKind:        policy.FeedbackNetworkTemporary,
				Stage:               media.StagePoll,
				StatusCode:          http.StatusGatewayTimeout,
				Code:                media.ErrCodeVerificationPending,
				Message:             fmt.Sprintf("vivify poll timed out after %s (last status=%s)", timeout, firstNonEmpty(status, "pending")),
				UncertainAcceptance: strings.TrimSpace(taskID) != "",
				UpstreamID:          taskID,
				Err:                 media.ErrUncertainUpstreamAcceptance,
			}
		}

		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, &media.ProviderError{
				FeedbackKind:        policy.FeedbackNetworkTemporary,
				Stage:               media.StagePoll,
				StatusCode:          http.StatusGatewayTimeout,
				Code:                media.ErrCodeVerificationPending,
				Message:             sanitizeText(ctx.Err().Error(), secrets...),
				UncertainAcceptance: strings.TrimSpace(taskID) != "",
				UpstreamID:          taskID,
				Err:                 &multiUnwrapError{msg: sanitizeText(ctx.Err().Error(), secrets...), errs: []error{media.ErrUncertainUpstreamAcceptance, ctx.Err()}},
			}
		case <-timer.C:
		}
	}
}

func (p Plugin) downloadAndValidateImage(
	ctx context.Context,
	rawImgURL string,
	index int,
	upstreamID string,
	proxyURL string,
	requireProxy bool,
	skipSSLVerify bool,
	secrets []string,
) (imgBytes []byte, mimeType string, ext string, resolvedURL string, err error) {
	resolvedURL, urlErr := resolveDownloadURL(p.BaseURL, rawImgURL)
	if urlErr != nil {
		return nil, "", "", "", &media.ProviderError{
			FeedbackKind: policy.FeedbackNetworkTemporary,
			Stage:        media.StageDownload,
			StatusCode:   http.StatusBadGateway,
			Code:         media.ErrCodeUpstreamError,
			Message:      fmt.Sprintf("vivify output image[%d] has invalid download URL", index),
			UpstreamID:   upstreamID,
		}
	}

	preCtxErr := ctx.Err()
	resp, dlErr := p.transport().Download(ctx, transport.Request{
		Method:        http.MethodGet,
		URL:           resolvedURL,
		Headers:       DownloadHeaders(p.BaseURL),
		Proxy:         proxyURL,
		RequireProxy:  requireProxy,
		SkipSSLVerify: skipSSLVerify,
		Timeout:       p.requestTimeout(),
	})
	now := p.clockNow()
	if dlErr != nil {
		classified := classifyTransportFailure(media.StageDownload, preCtxErr, dlErr, upstreamID, now, secrets)
		if errors.Is(dlErr, transport.ErrProxyRequired) || errors.Is(dlErr, transport.ErrProxyUnavailable) {
			var pe *media.ProviderError
			if errors.As(classified, &pe) && pe != nil {
				pe.Code = media.ErrCodeProxyUnavailable
				if !errors.Is(pe.Err, transport.ErrProxyUnavailable) && errors.Is(dlErr, transport.ErrProxyUnavailable) {
					pe.Err = &multiUnwrapError{msg: pe.Message, errs: []error{pe.Err, transport.ErrProxyUnavailable}}
				}
			}
		}
		return nil, "", "", "", classified
	}

	if resp.Status < 200 || resp.Status >= 300 {
		return nil, "", "", "", classifyHTTPFailure(media.StageDownload, resp.Status, resp.Headers, resp.Text(), upstreamID, now, secrets)
	}

	if len(resp.Body) == 0 {
		return nil, "", "", "", &media.ProviderError{
			FeedbackKind: policy.FeedbackNetworkTemporary,
			Stage:        media.StageDownload,
			StatusCode:   http.StatusBadGateway,
			Code:         media.ErrCodeUpstreamError,
			Message:      fmt.Sprintf("vivify output image[%d] download returned empty bytes", index),
			UpstreamID:   upstreamID,
		}
	}

	validated, valErr := media.ValidateImageBytes(
		resp.Body,
		media.DefaultMaxOutputSingleImageBytes,
		media.DefaultMaxImageDimension,
		media.DefaultMaxImagePixels,
	)
	if valErr != nil {
		return nil, "", "", "", &media.ProviderError{
			FeedbackKind: policy.FeedbackNetworkTemporary,
			Stage:        media.StageDownload,
			StatusCode:   http.StatusBadGateway,
			Code:         media.ErrCodeUpstreamError,
			Message:      sanitizeText(fmt.Sprintf("vivify output image[%d] is not a valid image: %v", index, valErr), secrets...),
			UpstreamID:   upstreamID,
		}
	}

	return validated.Bytes, validated.MIMEType, validated.Ext, resolvedURL, nil
}

// ExtractImageURLs 从终态任务对象中提取全部输出图片 URL（保序去重）。
// 兼容 taskInfo.images[]、taskResult.results[]/result_data[]/images/output/data 以及顶层 results/images。
func ExtractImageURLs(task map[string]any) []string {
	if len(task) == 0 {
		return nil
	}
	var raw []string

	if taskInfo, ok := unwrapJSONValue(firstMapValue(task, "taskInfo", "task_info")).(map[string]any); ok {
		raw = append(raw, collectImageURLs(taskInfo["images"])...)
	}
	if taskResult, ok := unwrapJSONValue(firstMapValue(task, "taskResult", "task_result")).(map[string]any); ok {
		for _, key := range []string{"results", "result_data", "images", "output", "data"} {
			raw = append(raw, collectImageURLs(unwrapJSONValue(taskResult[key]))...)
		}
	}
	for _, topKey := range []string{"images", "results", "url", "imageUrl", "image_url"} {
		raw = append(raw, collectImageURLs(unwrapJSONValue(task[topKey]))...)
	}

	seen := make(map[string]struct{}, len(raw))
	unique := make([]string, 0, len(raw))
	for _, candidate := range raw {
		u := strings.TrimSpace(candidate)
		if !isPlausibleImageURL(u) {
			continue
		}
		if _, dup := seen[u]; dup {
			continue
		}
		seen[u] = struct{}{}
		unique = append(unique, u)
	}
	return unique
}

func collectImageURLs(value any) []string {
	switch typed := value.(type) {
	case nil:
		return nil
	case string:
		if isPlausibleImageURL(typed) {
			return []string{strings.TrimSpace(typed)}
		}
		return nil
	case []any:
		var out []string
		for _, item := range typed {
			out = append(out, collectImageURLs(unwrapJSONValue(item))...)
		}
		return out
	case map[string]any:
		var out []string
		for _, key := range []string{"imageUrl", "image_url", "url", "uri", "src", "image"} {
			if s := scalarString(typed[key]); isPlausibleImageURL(s) {
				out = append(out, s)
				break
			}
		}
		return out
	default:
		return nil
	}
}

func isPlausibleImageURL(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	low := strings.ToLower(trimmed)
	return strings.HasPrefix(low, "http://") ||
		strings.HasPrefix(low, "https://") ||
		(strings.HasPrefix(trimmed, "/") && !strings.HasPrefix(trimmed, "//"))
}

func unwrapJSONValue(value any) any {
	switch typed := value.(type) {
	case nil:
		return nil
	case map[string]any, []any:
		return typed
	case string:
		trimmed := strings.TrimSpace(typed)
		if len(trimmed) < 2 || (trimmed[0] != '{' && trimmed[0] != '[') {
			return typed
		}
		var parsed any
		if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
			return typed
		}
		return parsed
	default:
		return value
	}
}

func firstMapValue(m map[string]any, keys ...string) any {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			return v
		}
	}
	return nil
}

func (p Plugin) transport() transport.Transport {
	if p.Transport != nil {
		return p.Transport
	}
	return sharedDefaultTransport()
}

func (p Plugin) requestTimeout() time.Duration {
	if p.RequestTimeout > 0 {
		return p.RequestTimeout
	}
	return DefaultRequestTimeout
}

func (p Plugin) probeTimeout() time.Duration {
	if p.ProbeTimeout > 0 {
		return p.ProbeTimeout
	}
	return DefaultProbeTimeout
}

func (p Plugin) pollInterval() time.Duration {
	if p.PollInterval <= 0 {
		return DefaultPollInterval
	}
	if p.PollInterval < MinPollInterval {
		return MinPollInterval
	}
	return p.PollInterval
}

func (p Plugin) pollTimeout() time.Duration {
	if p.PollTimeout <= 0 {
		return DefaultPollTimeout
	}
	if p.PollTimeout < MinPollTimeout {
		return MinPollTimeout
	}
	return p.PollTimeout
}

func (p Plugin) minCreditsRequired() int {
	if p.MinCredits > 0 {
		return p.MinCredits
	}
	return NewMeter().MinCost()
}

func (p Plugin) clockNow() time.Time {
	if p.Now != nil {
		return p.Now().UTC()
	}
	return time.Now().UTC()
}

var (
	_ channels.ImageProvider                = (*Plugin)(nil)
	_ channels.ImageProvider                = Plugin{}
	_ channels.UpstreamTaskRecoveryProvider = (*Plugin)(nil)
	_ channels.UpstreamTaskRecoveryProvider = Plugin{}
)
