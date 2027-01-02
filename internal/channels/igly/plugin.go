package igly

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/policy"
	"github.com/jiujiu532/jovemage/internal/transport"
)

func emitIglySubStage(fn channels.SubStageSink, subStage, status, reason string) {
	if fn != nil {
		fn(subStage, status, reason)
	}
}

// Config 配置 igly 纯 Go 渠道适配器。
type Config struct {
	BaseURL     string
	Transport   transport.Transport
	Timeout     time.Duration
	PollEvery   time.Duration
	PollTimeout time.Duration
	Now         func() time.Time
}

// Option 是构造 Plugin 的可选配置函数。
type Option func(*Plugin)

// WithBaseURL 自定义 igly 上游根地址（例如指向本地 MockUpstream 进行离线测试）。
func WithBaseURL(baseURL string) Option {
	return func(p *Plugin) {
		p.BaseURL = NormalizeBaseURL(baseURL)
	}
}

// WithConfigView 从配置视图加载 channels.igly.base_url。
func WithConfigView(view ConfigView) Option {
	return func(p *Plugin) {
		p.BaseURL = LoadBaseURL(view)
	}
}

// WithTimeout 自定义单次上游 HTTP 请求超时。
func WithTimeout(d time.Duration) Option {
	return func(p *Plugin) {
		p.Timeout = d
	}
}

// WithPollInterval 自定义异步排队模型的状态轮询间隔。
func WithPollInterval(d time.Duration) Option {
	return func(p *Plugin) {
		p.PollEvery = d
	}
}

// WithPollTimeout 自定义异步排队模型的状态轮询总超时。
func WithPollTimeout(d time.Duration) Option {
	return func(p *Plugin) {
		p.PollTimeout = d
	}
}

// WithClock 注入可控时钟（用于 Retry-After HTTP-date 解析与离线确定性测试）。
func WithClock(now func() time.Time) Option {
	return func(p *Plugin) {
		p.Now = now
	}
}

// Plugin 是 igly 纯 Go 文生图与管理端额度探测渠道插件。
type Plugin struct {
	Transport   transport.Transport
	BaseURL     string
	Timeout     time.Duration
	PollEvery   time.Duration
	PollTimeout time.Duration
	Now         func() time.Time
}

// New 创建 igly 渠道插件实例；tr 为 nil 时默认注入纯 Go 标准库传输器 transport.NewGoTransport。
func New(tr transport.Transport, opts ...Option) Plugin {
	if tr == nil {
		tr = transport.NewGoTransport(transport.GoTransportOptions{})
	}
	p := Plugin{
		Transport: tr,
		BaseURL:   DefaultBaseURL,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&p)
		}
	}
	p.BaseURL = NormalizeBaseURL(p.BaseURL)
	return p
}

// NewFromConfig 从结构体配置创建 igly 渠道插件实例。
func NewFromConfig(cfg Config) Plugin {
	tr := cfg.Transport
	if tr == nil {
		tr = transport.NewGoTransport(transport.GoTransportOptions{})
	}
	return Plugin{
		Transport:   tr,
		BaseURL:     NormalizeBaseURL(cfg.BaseURL),
		Timeout:     cfg.Timeout,
		PollEvery:   cfg.PollEvery,
		PollTimeout: cfg.PollTimeout,
		Now:         cfg.Now,
	}
}

// NewDescriptor 返回与 channels.Default() 完全一致的 igly 渠道静态描述（纯文生图、无注册、无 Turnstile、无视频）。
func NewDescriptor() channels.Descriptor {
	return channels.Descriptor{
		ID:               ChannelID,
		Name:             "igly",
		Icon:             "mdi:image-sync-outline",
		Color:            "cyan",
		CredentialType:   "cookie",
		Registerable:     false,
		Capabilities:     []string{"image"},
		ConfigNS:         "channels.igly",
		MeterKind:        "credits",
		ImageFamilies:    []string{"nano-banana", "seedream", "gpt-image"},
		ShortName:        "igly",
		Owner:            "igly",
		SettingsPanel:    "igly",
		CredentialField:  "session_token",
		NeedsTurnstile:   false,
		TurnstileSitekey: "",
		TurnstileAction:  "",
		ImageModels:      ListImageModels(),
	}
}

// Descriptor 返回 igly 渠道描述符。
func (p Plugin) Descriptor() channels.Descriptor {
	return NewDescriptor()
}

// Client 返回绑定当前传输器与上游地址的底层纯 Go tRPC 客户端。
func (p Plugin) Client() Client {
	tr := p.Transport
	if tr == nil {
		tr = sharedDefaultTransport()
	}
	return Client{
		Transport:   tr,
		BaseURL:     NormalizeBaseURL(p.BaseURL),
		Timeout:     p.Timeout,
		PollEvery:   p.PollEvery,
		PollTimeout: p.PollTimeout,
		Now:         p.Now,
	}
}

// Meter 返回 igly 渠道积分计量器（实现 channels.ChannelMeter）。
func (p Plugin) Meter() channels.ChannelMeter {
	return NewMeter()
}

// QuotaProbe 返回 igly 渠道远端额度探测器（实现 channels.QuotaProbe，供管理端与 ProbeRefresher 直接接线调用）。
func (p Plugin) QuotaProbe() channels.QuotaProbe {
	return NewQuotaProbe(p.Client(), p.Meter())
}

// Probe 返回 igly 渠道四态探活器（实现 channels.ChannelProbe）。
func (p Plugin) Probe() channels.ChannelProbe {
	return NewChannelProbe(p.Client(), p.Meter())
}

// Generate 执行纯 Go 文生图：映射全部 8 个 igly-* 模型及 Prompt、Size、Quality、N（1..4），
// 全阶段严格透传 Proxy 与 RequireProxy，并校验下载字节为真实合法图像。
func (p Plugin) Generate(ctx context.Context, req channels.ImageRequest) (channels.MediaResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return channels.MediaResult{}, err
	}

	resolved := ResolveImageModel(req.Model, req.Size, req.Quality)
	if resolved == nil {
		return channels.MediaResult{}, &media.ServiceError{
			HTTPStatus: http.StatusBadRequest,
			Code:       media.ErrCodeUnknownModel,
			Type:       media.ErrTypeInvalidRequest,
			Message:    fmt.Sprintf("unsupported igly image model %q", strings.TrimSpace(req.Model)),
		}
	}

	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		return channels.MediaResult{}, &media.ServiceError{
			HTTPStatus: http.StatusBadRequest,
			Code:       media.ErrCodeInvalidRequest,
			Type:       media.ErrTypeInvalidRequest,
			Message:    "prompt is required",
		}
	}

	n := req.N
	if n == 0 {
		n = 1
	}
	if n < 1 || n > MaxGenerateCount {
		return channels.MediaResult{}, &media.ServiceError{
			HTTPStatus: http.StatusBadRequest,
			Code:       media.ErrCodeInvalidRequest,
			Type:       media.ErrTypeInvalidRequest,
			Message:    fmt.Sprintf("n must be between 1 and %d", MaxGenerateCount),
		}
	}

	auth := ExtractAuthMaterial(req.Account, req.AccessToken)
	if auth.Cookie == "" {
		return channels.MediaResult{}, &media.ProviderError{
			FeedbackKind: policy.FeedbackExplicitReject,
			Stage:        media.StageConnect,
			StatusCode:   http.StatusUnauthorized,
			Code:         media.ErrCodePermissionDenied,
			Message:      "igly account session_token or cookie is required",
		}
	}

	egress := ResolveEgress(req.Proxy, req.RequireProxy, req.Account)
	if req.SkipSSLVerify {
		egress.SkipSSLVerify = true
	}
	client := p.Client()

	if resolved.Queued {
		return p.generateQueued(ctx, client, resolved, prompt, n, auth, egress, req.OnAccepted, req.OnSubStage)
	}
	return p.generateSync(ctx, client, resolved, prompt, n, auth, egress, req.OnSubStage)
}

// Edit 在出站前严格拒绝图片编辑与参考图请求（0 出站，绝不丢弃参考图降级为文生图，R13 / AC13）。
func (p Plugin) Edit(_ context.Context, _ channels.EditRequest) (channels.MediaResult, error) {
	return channels.MediaResult{}, &media.ServiceError{
		HTTPStatus: http.StatusBadRequest,
		Code:       media.ErrCodeUnsupportedOperation,
		Type:       media.ErrTypeInvalidRequest,
		Message:    "igly channel does not support image editing or reference images",
	}
}

// PollAcceptedTask 实现 channels.UpstreamTaskRecoveryProvider：
// 严格校验 mode=igly_queued 与全部 ExpectedCount 个非空不重复 jobId，对每个 jobId 单次调用
// client.GetQueuedStatus（严禁调用 StartQueued / Generate / WaitQueued），按整单完整性汇总结果。
func (p Plugin) PollAcceptedTask(ctx context.Context, req channels.UpstreamRecoveryRequest) (channels.UpstreamRecoveryResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if req.Mode != channels.RecoveryModeIglyQueued || req.ExpectedCount <= 0 || len(req.TaskIDs) != req.ExpectedCount {
		return channels.UpstreamRecoveryResult{
			Status:     channels.UpstreamPollUncertain,
			ReasonCode: "invalid_recovery_request",
			Err:        errors.New("igly poll request requires mode=igly_queued and exact expected_count jobIds"),
		}, nil
	}

	jobIDs := make([]string, 0, len(req.TaskIDs))
	seen := make(map[string]struct{}, len(req.TaskIDs))
	for _, rawID := range req.TaskIDs {
		id := strings.TrimSpace(rawID)
		if id == "" {
			return channels.UpstreamRecoveryResult{
				Status:     channels.UpstreamPollUncertain,
				ReasonCode: "invalid_recovery_request",
				Err:        errors.New("igly poll request contains empty jobId"),
			}, nil
		}
		if _, dup := seen[id]; dup {
			return channels.UpstreamRecoveryResult{
				Status:     channels.UpstreamPollUncertain,
				ReasonCode: "invalid_recovery_request",
				Err:        errors.New("igly poll request contains duplicate jobId"),
			}, nil
		}
		seen[id] = struct{}{}
		jobIDs = append(jobIDs, id)
	}
	joinedJobIDs := strings.Join(jobIDs, ",")

	if err := ctx.Err(); err != nil {
		return channels.UpstreamRecoveryResult{
			Status:     channels.UpstreamPollUncertain,
			UpstreamID: joinedJobIDs,
			ReasonCode: "poll_interrupted",
			Err:        err,
		}, nil
	}

	auth := ExtractAuthMaterial(req.Account, req.AccessToken)
	if auth.Cookie == "" {
		return channels.UpstreamRecoveryResult{
			Status:     channels.UpstreamPollUncertain,
			UpstreamID: joinedJobIDs,
			ReasonCode: "credential_invalid",
			Err:        errors.New("igly account session_token or cookie is required"),
		}, nil
	}

	egress := ResolveEgress(req.Proxy, req.RequireProxy, req.Account)
	if req.SkipSSLVerify {
		egress.SkipSSLVerify = true
	}
	secrets := mergeSecrets(auth.Secrets, egress.Secrets)
	client := p.Client()

	nodes := make([]generateNode, len(jobIDs))
	var (
		succeededCount int
		failedCount    int
		pendingCount   int
		firstFailNode  generateNode
		firstFailJobID string
	)

	statusTimeout := media.DefaultRecoveryPollTimeout
	if p.Timeout > 0 && p.Timeout < statusTimeout {
		statusTimeout = p.Timeout
	}
	for i, jobID := range jobIDs {
		statusCtx, cancelStatus := context.WithTimeout(ctx, statusTimeout)
		node, pollErr := client.GetQueuedStatus(statusCtx, auth, jobID, egress)
		cancelStatus()
		if pollErr != nil {
			return classifyIglyRecoveryPollError(joinedJobIDs, pollErr), nil
		}
		// 若上游显式返回了 jobId 字段但与请求值矛盾，绝不猜图或判失败。
		if node.RawJobID != "" && node.RawJobID != jobID {
			return channels.UpstreamRecoveryResult{
				Status:     channels.UpstreamPollUncertain,
				UpstreamID: joinedJobIDs,
				ReasonCode: "upstream_job_id_mismatch",
				Err:        errors.New("igly getQueuedStatus returned mismatched jobId"),
			}, nil
		}

		status := strings.ToLower(strings.TrimSpace(node.Status))
		hasImageURL := strings.TrimSpace(node.ImageURL) != ""
		switch {
		case status == "" && !hasImageURL:
			return channels.UpstreamRecoveryResult{
				Status:     channels.UpstreamPollUncertain,
				UpstreamID: joinedJobIDs,
				ReasonCode: "empty_poll_result",
				Err:        errors.New("igly getQueuedStatus returned empty status and imageUrl"),
			}, nil
		case status != "" && !isTerminalStatus(status):
			pendingCount++
		case status != "" && isTerminalStatus(status) && !isSuccessStatus(status):
			if hasImageURL {
				return channels.UpstreamRecoveryResult{
					Status:     channels.UpstreamPollUncertain,
					UpstreamID: joinedJobIDs,
					ReasonCode: "status_output_conflict",
					Err:        errors.New("igly queued task reported failed status with imageUrl"),
				}, nil
			}
			failedCount++
			if failedCount == 1 {
				firstFailNode = node
				firstFailJobID = jobID
			}
		default:
			if !hasImageURL {
				return channels.UpstreamRecoveryResult{
					Status:     channels.UpstreamPollUncertain,
					UpstreamID: joinedJobIDs,
					ReasonCode: "missing_image_url",
					Err:        errors.New("igly queued task completed without imageUrl"),
				}, nil
			}
			succeededCount++
		}
		nodes[i] = node
	}

	// 多图部分成功、部分明确失败：严禁部分结案或标失败，转人工核验。
	if succeededCount > 0 && failedCount > 0 {
		return channels.UpstreamRecoveryResult{
			Status:     channels.UpstreamPollUncertain,
			UpstreamID: joinedJobIDs,
			ReasonCode: "partial_conflict_manual",
			Err:        errors.New("igly multi-image queued task has conflicting terminal statuses"),
		}, nil
	}

	// 仍有任一 job 处于非终态且无终态冲突：继续按退避轮询。
	if pendingCount > 0 {
		return channels.UpstreamRecoveryResult{
			Status:     channels.UpstreamPollPending,
			UpstreamID: joinedJobIDs,
			ReasonCode: "upstream_pending",
		}, nil
	}

	// 全部 n 个 job 均明确终态失败（0 成功、0 pending）才判整单失败。
	if failedCount == len(jobIDs) {
		failUID := firstNonEmpty(firstFailNode.ID, firstFailJobID)
		failErr := classifyTerminalTaskFailure(media.StagePoll, firstFailNode, failUID, client.clockNow(), secrets)
		if failErr != nil {
			failErr.TerminalFailed = true
		}
		return channels.UpstreamRecoveryResult{
			Status:     channels.UpstreamPollFailed,
			UpstreamID: joinedJobIDs,
			ReasonCode: "upstream_task_failed",
			Err:        failErr,
		}, nil
	}

	// 全部 n 个 job 均终态成功：按原 TaskIDs 顺序下载并校验全部 n 张真实图片。
	images := make([]channels.GeneratedImage, 0, len(jobIDs))
	upstreamIDs := make([]string, 0, len(jobIDs))
	for i, jobID := range jobIDs {
		uid := firstNonEmpty(nodes[i].ID, jobID)
		verified, downloadURL, fetchErr := client.FetchImage(ctx, nodes[i].ImageURL, auth, egress, uid)
		if fetchErr != nil {
			return classifyIglyRecoveryDownloadError(joinedJobIDs, fetchErr), nil
		}
		images = append(images, channels.GeneratedImage{
			Bytes:       verified.Bytes,
			ContentType: verified.MIMEType,
			URL:         downloadURL,
		})
		upstreamIDs = append(upstreamIDs, uid)
	}

	return channels.UpstreamRecoveryResult{
		Status:     channels.UpstreamPollSucceeded,
		Images:     images,
		UpstreamID: strings.Join(upstreamIDs, ","),
		ReasonCode: "succeeded",
	}, nil
}

type queuedSlot struct {
	node         generateNode
	rawJobID     string
	directResult bool
}

func (p Plugin) generateQueued(
	ctx context.Context,
	client Client,
	resolved *ResolvedModel,
	prompt string,
	n int,
	auth AuthMaterial,
	egress EgressConfig,
	onAccepted channels.AcceptanceSink,
	onSubStage channels.SubStageSink,
) (channels.MediaResult, error) {
	secrets := mergeSecrets(auth.Secrets, egress.Secrets)
	slots := make([]queuedSlot, 0, n)
	collectedJobIDs := make([]string, 0, n)
	seenJobIDs := make(map[string]struct{}, n)
	acceptedCount := 0

	// 阶段 1：按序提交全部 n 张 StartQueued，严格仅凭 RawJobID（绝不回落 id）登记检查点。
	for i := 0; i < n; i++ {
		payload := GeneratePayload(resolved, prompt, newUUID())
		emitIglySubStage(onSubStage, observability.SubStageSubmit, observability.StageStatusStarted, "")
		node, err := client.StartQueued(ctx, auth, payload, egress)
		if err != nil {
			emitIglySubStage(onSubStage, observability.SubStageSubmit, observability.StageStatusFailed, "")
			if acceptedCount == 0 {
				return channels.MediaResult{}, err
			}
			joined := strings.Join(collectedJobIDs, ",")
			return channels.MediaResult{UpstreamID: joined}, forceUncertainAcceptedError(err, media.StageSubmit, joined)
		}
		emitIglySubStage(onSubStage, observability.SubStageSubmit, observability.StageStatusOK, "")

		// 若 startQueued 即时返回明确终态失败：
		if node.Status != "" && isTerminalStatus(node.Status) && !isSuccessStatus(node.Status) {
			if strings.TrimSpace(node.ImageURL) != "" {
				joined := strings.Join(collectedJobIDs, ",")
				return channels.MediaResult{UpstreamID: joined}, &media.ProviderError{
					FeedbackKind:        policy.FeedbackNetworkTemporary,
					Stage:               media.StageSubmit,
					StatusCode:          http.StatusBadGateway,
					Code:                media.ErrCodeVerificationPending,
					Message:             "igly startQueued reported failed status with imageUrl",
					Accepted:            true,
					UncertainAcceptance: true,
					UpstreamID:          firstNonEmpty(joined, node.ID, node.JobID),
					Err:                 media.ErrUncertainUpstreamAcceptance,
				}
			}
			if acceptedCount == 0 {
				failErr := classifyTerminalTaskFailure(media.StageSubmit, node, firstNonEmpty(node.ID, node.JobID), client.clockNow(), secrets)
				if failErr != nil {
					failErr.TerminalFailed = true
				}
				return channels.MediaResult{}, failErr
			}
			joined := strings.Join(collectedJobIDs, ",")
			termErr := classifyTerminalTaskFailure(media.StageSubmit, node, firstNonEmpty(node.ID, node.JobID), client.clockNow(), secrets)
			return channels.MediaResult{UpstreamID: joined}, forceUncertainAcceptedError(termErr, media.StageSubmit, joined)
		}

		rawJobID := strings.TrimSpace(node.RawJobID)
		isDirectSuccess := strings.TrimSpace(node.ImageURL) != "" && (node.Status == "" || isSuccessStatus(node.Status))

		if rawJobID != "" {
			if _, dup := seenJobIDs[rawJobID]; dup {
				joined := strings.Join(collectedJobIDs, ",")
				return channels.MediaResult{UpstreamID: joined}, &media.ProviderError{
					FeedbackKind:        policy.FeedbackNetworkTemporary,
					Stage:               media.StageSubmit,
					StatusCode:          http.StatusBadGateway,
					Code:                media.ErrCodeVerificationPending,
					Message:             "igly startQueued returned duplicate jobId",
					Accepted:            true,
					UncertainAcceptance: true,
					UpstreamID:          joined,
					Err:                 media.ErrUncertainUpstreamAcceptance,
				}
			}
			seenJobIDs[rawJobID] = struct{}{}
			collectedJobIDs = append(collectedJobIDs, rawJobID)
			acceptedCount++
			slots = append(slots, queuedSlot{
				node:         node,
				rawJobID:     rawJobID,
				directResult: isDirectSuccess,
			})
			if onAccepted != nil {
				// 容错：检查点持久化失败绝不包装为可重试错误或中止已受理流程。
				_ = onAccepted(ctx, channels.AcceptanceCheckpoint{
					ChannelID:       ChannelID,
					LineID:          LineID,
					Mode:            channels.RecoveryModeIglyQueued,
					ExpectedCount:   n,
					TaskIDs:         append([]string(nil), collectedJobIDs...),
					Complete:        len(collectedJobIDs) == n,
					ProviderBaseURL: NormalizeBaseURL(p.BaseURL),
				})
			}
			continue
		}

		if isDirectSuccess {
			// 直返图片但无 RawJobID：保留已受理事实，但绝不补假 jobId 或置 Complete=true。
			acceptedCount++
			slots = append(slots, queuedSlot{
				node:         node,
				rawJobID:     "",
				directResult: true,
			})
			continue
		}

		// 返回空 RawJobID 且非直返终态（例如仅返回了终态 id 字段而缺 jobId）：
		// 保留已收集检查点（Complete=false）并以 UncertainAcceptance=true 结束，绝不回落 id 或补发。
		joined := strings.Join(collectedJobIDs, ",")
		return channels.MediaResult{UpstreamID: joined}, &media.ProviderError{
			FeedbackKind:        policy.FeedbackNetworkTemporary,
			Stage:               media.StageSubmit,
			StatusCode:          http.StatusBadGateway,
			Code:                media.ErrCodeVerificationPending,
			Message:             "igly startQueued response missing jobId",
			Accepted:            true,
			UncertainAcceptance: true,
			UpstreamID:          firstNonEmpty(joined, node.ID),
			Err:                 media.ErrUncertainUpstreamAcceptance,
		}
	}

	// 阶段 2：全部 n 张已受理，依次 WaitQueued 等待非直返槽位到达终态。
	finalNodes := make([]generateNode, n)
	var (
		succeededCount       int
		failedCount          int
		firstFailNode        generateNode
		firstFailUpstreamID  string
	)
	for i, slot := range slots {
		node := slot.node
		if !slot.directResult {
			waited, waitErr := client.waitQueuedWithSubStage(ctx, auth, slot.rawJobID, egress, onSubStage)
			if waitErr != nil {
				joined := joinSlotUpstreamIDs(slots, finalNodes)
				return channels.MediaResult{UpstreamID: joined}, promoteIglyAcceptedPollError(waitErr, firstNonEmpty(slot.rawJobID, joined))
			}
			if waited.RawJobID != "" && waited.RawJobID != slot.rawJobID {
				joined := joinSlotUpstreamIDs(slots, finalNodes)
				return channels.MediaResult{UpstreamID: joined}, &media.ProviderError{
					FeedbackKind:        policy.FeedbackNetworkTemporary,
					Stage:               media.StagePoll,
					StatusCode:          http.StatusBadGateway,
					Code:                media.ErrCodeVerificationPending,
					Message:             "igly getQueuedStatus returned mismatched jobId",
					Accepted:            true,
					UncertainAcceptance: true,
					UpstreamID:          firstNonEmpty(slot.rawJobID, joined),
					Err:                 media.ErrUncertainUpstreamAcceptance,
				}
			}
			if waited.JobID == "" {
				waited.JobID = slot.rawJobID
			}
			if waited.RawJobID == "" {
				waited.RawJobID = slot.rawJobID
			}
			if waited.ID == "" {
				waited.ID = firstNonEmpty(slot.node.ID, slot.rawJobID)
			}
			node = waited
		}
		finalNodes[i] = node

		if node.Status != "" && isTerminalStatus(node.Status) && !isSuccessStatus(node.Status) {
			if strings.TrimSpace(node.ImageURL) != "" {
				joined := joinSlotUpstreamIDs(slots, finalNodes)
				return channels.MediaResult{UpstreamID: joined}, &media.ProviderError{
					FeedbackKind:        policy.FeedbackNetworkTemporary,
					Stage:               media.StagePoll,
					StatusCode:          http.StatusBadGateway,
					Code:                media.ErrCodeVerificationPending,
					Message:             "igly queued task reported failed status with imageUrl",
					Accepted:            true,
					UncertainAcceptance: true,
					UpstreamID:          firstNonEmpty(slot.rawJobID, joined),
					Err:                 media.ErrUncertainUpstreamAcceptance,
				}
			}
			failedCount++
			if failedCount == 1 {
				firstFailNode = node
				firstFailUpstreamID = firstNonEmpty(node.ID, slot.rawJobID)
			}
			if succeededCount > 0 {
				joined := joinSlotUpstreamIDs(slots, finalNodes)
				return channels.MediaResult{UpstreamID: joined}, &media.ProviderError{
					FeedbackKind:        policy.FeedbackNetworkTemporary,
					Stage:               media.StagePoll,
					StatusCode:          http.StatusBadGateway,
					Code:                media.ErrCodeVerificationPending,
					Message:             "igly multi-image queued task ended with partial failure conflict",
					Accepted:            true,
					UncertainAcceptance: true,
					UpstreamID:          joined,
					Err:                 media.ErrUncertainUpstreamAcceptance,
				}
			}
		} else {
			succeededCount++
			if failedCount > 0 {
				joined := joinSlotUpstreamIDs(slots, finalNodes)
				return channels.MediaResult{UpstreamID: joined}, &media.ProviderError{
					FeedbackKind:        policy.FeedbackNetworkTemporary,
					Stage:               media.StagePoll,
					StatusCode:          http.StatusBadGateway,
					Code:                media.ErrCodeVerificationPending,
					Message:             "igly multi-image queued task ended with partial failure conflict",
					Accepted:            true,
					UncertainAcceptance: true,
					UpstreamID:          joined,
					Err:                 media.ErrUncertainUpstreamAcceptance,
				}
			}
		}
	}

	if failedCount == n {
		failErr := classifyTerminalTaskFailure(media.StagePoll, firstFailNode, firstFailUpstreamID, client.clockNow(), secrets)
		if failErr != nil {
			failErr.TerminalFailed = true
		}
		return channels.MediaResult{}, failErr
	}

	// 阶段 3：按原序 FetchImage 下载并校验全部 n 张图片。
	images := make([]channels.GeneratedImage, 0, n)
	upstreamIDs := make([]string, 0, n)
	var firstExt string
	for i, node := range finalNodes {
		uid := firstNonEmpty(node.ID, slots[i].rawJobID)
		emitIglySubStage(onSubStage, observability.SubStageDownload, observability.StageStatusStarted, "")
		verified, downloadURL, fetchErr := client.FetchImage(ctx, node.ImageURL, auth, egress, uid)
		if fetchErr != nil {
			emitIglySubStage(onSubStage, observability.SubStageDownload, observability.StageStatusFailed, "")
			joined := joinSlotUpstreamIDs(slots, finalNodes)
			return channels.MediaResult{UpstreamID: joined}, promoteIglyAcceptedPollError(fetchErr, firstNonEmpty(uid, joined))
		}
		emitIglySubStage(onSubStage, observability.SubStageDownload, observability.StageStatusOK, "")
		if i == 0 {
			firstExt = verified.Ext
		}
		images = append(images, channels.GeneratedImage{
			Bytes:       verified.Bytes,
			ContentType: verified.MIMEType,
			URL:         downloadURL,
		})
		if uid != "" {
			upstreamIDs = append(upstreamIDs, uid)
		}
	}

	return channels.MediaResult{
		Bytes:      images[0].Bytes,
		URL:        images[0].URL,
		Ext:        firstExt,
		UpstreamID: strings.Join(upstreamIDs, ","),
		Model:      resolved.ChannelModel,
		Operation:  string(media.OpGenerate),
		ChannelID:  ChannelID,
		LineID:     LineID,
		Images:     images,
	}, nil
}

func (p Plugin) generateSync(
	ctx context.Context,
	client Client,
	resolved *ResolvedModel,
	prompt string,
	n int,
	auth AuthMaterial,
	egress EgressConfig,
	onSubStage channels.SubStageSink,
) (channels.MediaResult, error) {
	secrets := mergeSecrets(auth.Secrets, egress.Secrets)
	images := make([]channels.GeneratedImage, 0, n)
	upstreamIDs := make([]string, 0, n)
	var firstExt string

	for i := 0; i < n; i++ {
		payload := GeneratePayload(resolved, prompt, "")
		emitIglySubStage(onSubStage, observability.SubStageSubmit, observability.StageStatusStarted, "")
		node, err := client.Generate(ctx, auth, payload, egress)
		if err != nil {
			emitIglySubStage(onSubStage, observability.SubStageSubmit, observability.StageStatusFailed, "")
			if len(images) > 0 {
				joinedID := strings.Join(upstreamIDs, ",")
				return channels.MediaResult{UpstreamID: joinedID}, forceUncertainAcceptedError(err, media.StageSubmit, joinedID)
			}
			return channels.MediaResult{}, err
		}
		emitIglySubStage(onSubStage, observability.SubStageSubmit, observability.StageStatusOK, "")

		upstreamID := firstNonEmpty(node.ID, node.JobID)
		if node.Status != "" && isTerminalStatus(node.Status) && !isSuccessStatus(node.Status) {
			if strings.TrimSpace(node.ImageURL) != "" {
				if upstreamID != "" {
					upstreamIDs = append(upstreamIDs, upstreamID)
				}
				joinedID := strings.Join(upstreamIDs, ",")
				return channels.MediaResult{UpstreamID: joinedID}, &media.ProviderError{
					FeedbackKind:        policy.FeedbackNetworkTemporary,
					Stage:               media.StageSubmit,
					StatusCode:          http.StatusBadGateway,
					Code:                media.ErrCodeVerificationPending,
					Message:             "igly generate reported failed status with imageUrl",
					Accepted:            true,
					UncertainAcceptance: true,
					UpstreamID:          firstNonEmpty(upstreamID, joinedID),
					Err:                 media.ErrUncertainUpstreamAcceptance,
				}
			}
			termErr := classifyTerminalTaskFailure(media.StageSubmit, node, upstreamID, client.clockNow(), secrets)
			if len(images) > 0 {
				if upstreamID != "" {
					upstreamIDs = append(upstreamIDs, upstreamID)
				}
				joinedID := strings.Join(upstreamIDs, ",")
				return channels.MediaResult{UpstreamID: joinedID}, forceUncertainAcceptedError(termErr, media.StageSubmit, joinedID)
			}
			return channels.MediaResult{}, termErr
		}

		emitIglySubStage(onSubStage, observability.SubStageDownload, observability.StageStatusStarted, "")
		verified, downloadURL, fetchErr := client.FetchImage(ctx, node.ImageURL, auth, egress, upstreamID)
		if fetchErr != nil {
			emitIglySubStage(onSubStage, observability.SubStageDownload, observability.StageStatusFailed, "")
			if upstreamID != "" {
				upstreamIDs = append(upstreamIDs, upstreamID)
			}
			joinedID := strings.Join(upstreamIDs, ",")
			return channels.MediaResult{UpstreamID: joinedID}, promoteIglyAcceptedPollError(fetchErr, firstNonEmpty(upstreamID, joinedID))
		}
		emitIglySubStage(onSubStage, observability.SubStageDownload, observability.StageStatusOK, "")

		if i == 0 {
			firstExt = verified.Ext
		}
		images = append(images, channels.GeneratedImage{
			Bytes:       verified.Bytes,
			ContentType: verified.MIMEType,
			URL:         downloadURL,
		})
		if upstreamID != "" {
			upstreamIDs = append(upstreamIDs, upstreamID)
		}
	}

	return channels.MediaResult{
		Bytes:      images[0].Bytes,
		URL:        images[0].URL,
		Ext:        firstExt,
		UpstreamID: strings.Join(upstreamIDs, ","),
		Model:      resolved.ChannelModel,
		Operation:  string(media.OpGenerate),
		ChannelID:  ChannelID,
		LineID:     LineID,
		Images:     images,
	}, nil
}

func joinSlotUpstreamIDs(slots []queuedSlot, finalNodes []generateNode) string {
	ids := make([]string, 0, len(slots))
	for i, s := range slots {
		var id string
		if i < len(finalNodes) {
			id = firstNonEmpty(finalNodes[i].ID, s.rawJobID, s.node.ID)
		} else {
			id = firstNonEmpty(s.rawJobID, s.node.ID)
		}
		if id != "" {
			ids = append(ids, id)
		}
	}
	return strings.Join(ids, ",")
}

func forceUncertainAcceptedError(err error, stage media.ProviderStage, upstreamID string) *media.ProviderError {
	var pe *media.ProviderError
	if errors.As(err, &pe) && pe != nil {
		pe.Accepted = true
		pe.UncertainAcceptance = true
		pe.TerminalFailed = false
		if pe.UpstreamID == "" && upstreamID != "" {
			pe.UpstreamID = upstreamID
		}
		if pe.Err != nil {
			if !errors.Is(pe.Err, media.ErrUncertainUpstreamAcceptance) {
				pe.Err = fmt.Errorf("%w: %w", media.ErrUncertainUpstreamAcceptance, pe.Err)
			}
		} else {
			pe.Err = media.ErrUncertainUpstreamAcceptance
		}
		return pe
	}
	return &media.ProviderError{
		FeedbackKind:        policy.FeedbackNetworkTemporary,
		Stage:               stage,
		StatusCode:          http.StatusBadGateway,
		Code:                media.ErrCodeVerificationPending,
		Message:             err.Error(),
		Accepted:            true,
		UncertainAcceptance: true,
		UpstreamID:          upstreamID,
		Err:                 fmt.Errorf("%w: %w", media.ErrUncertainUpstreamAcceptance, err),
	}
}

// promoteIglyAcceptedPollError 在 igly 已受理后的轮询/下载失败上强制标记 Accepted=true；
// 对非风控冷却类错误（或 401）同步标记 UncertainAcceptance=true 并包装 ErrUncertainUpstreamAcceptance，
// 同时保留 429/CF/额度耗尽的风控语义供 ImageService 照常执行冷却与暂停后再强制转 pending_verification。
func promoteIglyAcceptedPollError(err error, upstreamID string) error {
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
				pe.Err = fmt.Errorf("%w: %w", media.ErrUncertainUpstreamAcceptance, pe.Err)
			}
		} else {
			pe.Err = media.ErrUncertainUpstreamAcceptance
		}
		return pe
	}
	return forceUncertainAcceptedError(err, media.StagePoll, upstreamID)
}

func classifyIglyRecoveryPollError(upstreamID string, err error) channels.UpstreamRecoveryResult {
	res := channels.UpstreamRecoveryResult{
		Status:     channels.UpstreamPollUncertain,
		UpstreamID: upstreamID,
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

func classifyIglyRecoveryDownloadError(upstreamID string, err error) channels.UpstreamRecoveryResult {
	res := classifyIglyRecoveryPollError(upstreamID, err)
	if res.ReasonCode == "upstream_poll_uncertain" {
		res.ReasonCode = "download_or_validate_failed"
	}
	return res
}

func classifyTerminalTaskFailure(
	stage media.ProviderStage,
	node generateNode,
	upstreamID string,
	now time.Time,
	secrets []string,
) *media.ProviderError {
	status := strings.ToLower(strings.TrimSpace(node.Status))
	rawReason := strings.TrimSpace(node.FailureMsg)
	if rawReason != "" || strings.TrimSpace(node.FailureCode) != "" {
		// 若任务失败节点携带明确风控/审核/额度/限流信息，按统一 5 类风控规则归类。
		lower := strings.ToLower(rawReason + " " + node.FailureCode)
		if isVerificationChallenge("", lower) ||
			isCreditsExhaustedSignal(0, lower) ||
			isRateLimitedSignal(0, lower) ||
			isExplicitRejectionSignal(0, lower) {
			return classifyUpstreamFailure(stage, "queuedTask", 0, nil, rawReason, node.FailureCode, upstreamID, now, secrets)
		}
	}
	if status == "rejected" || status == "canceled" || status == "cancelled" {
		reason := firstNonEmpty(rawReason, "igly task "+status)
		return classifyUpstreamFailure(stage, "queuedTask", http.StatusBadRequest, nil, reason, node.FailureCode, upstreamID, now, secrets)
	}
	safeReason := sanitizeText(firstNonEmpty(rawReason, "igly task ended with status="+status), secrets...)
	return &media.ProviderError{
		FeedbackKind: policy.FeedbackNetworkTemporary,
		Stage:        stage,
		StatusCode:   http.StatusBadGateway,
		Code:         media.ErrCodeUpstreamError,
		Message:      safeReason,
		UpstreamID:   upstreamID,
	}
}

func newUUID() string {
	var buf [16]byte
	_, _ = rand.Read(buf[:])
	buf[6] = (buf[6] & 0x0f) | 0x40
	buf[8] = (buf[8] & 0x3f) | 0x80
	hexed := hex.EncodeToString(buf[:])
	return hexed[0:8] + "-" + hexed[8:12] + "-" + hexed[12:16] + "-" + hexed[16:20] + "-" + hexed[20:]
}

var (
	_ channels.ImageProvider                = Plugin{}
	_ channels.ImageProvider                = (*Plugin)(nil)
	_ channels.UpstreamTaskRecoveryProvider = Plugin{}
	_ channels.UpstreamTaskRecoveryProvider = (*Plugin)(nil)
)
