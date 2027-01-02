package app

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/channels/chatgpt"
	"github.com/jiujiu532/jovemage/internal/channels/igly"
	"github.com/jiujiu532/jovemage/internal/channels/vivify"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/observability"
)

// NewProviderMapExecutor 将按渠道（或 `channel:line`）注册的 channels.ImageProvider 映射桥接为 media.ChannelExecutor。
func NewProviderMapExecutor(providers map[string]channels.ImageProvider) media.ChannelExecutor {
	return NewProviderMapExecutorWithRefresher(providers, nil)
}

// NewProviderMapExecutorWithRefresher 将渠道 ImageProvider 映射桥接为 media.ChannelExecutor，
// 并在提供 TokenRefresher 时支持已有 ChatGPT 账号按需单飞 OAuth 续期（缺短期 access_token 或首次 401 时换取新 token 重试一次）。
func NewProviderMapExecutorWithRefresher(
	providers map[string]channels.ImageProvider,
	tokenRefresher *accounts.TokenRefresher,
) media.ChannelExecutor {
	normalized := make(map[string]channels.ImageProvider, len(providers))
	for k, p := range providers {
		key := strings.ToLower(strings.TrimSpace(k))
		if key != "" && p != nil {
			normalized[key] = p
		}
	}
	return media.ChannelExecutorFunc(func(ctx context.Context, req media.ProviderRequest) (media.ProviderOutput, error) {
		ch := strings.ToLower(strings.TrimSpace(req.Model.ChannelID))
		line := strings.ToLower(strings.TrimSpace(req.Model.LineID))

		var provider channels.ImageProvider
		if line != "" {
			provider = normalized[ch+":"+line]
		}
		if provider == nil {
			provider = normalized[ch]
		}
		if provider == nil {
			return media.ProviderOutput{}, &media.ServiceError{
				HTTPStatus: http.StatusServiceUnavailable,
				Code:       media.ErrCodeChannelUnavailable,
				Type:       media.ErrTypeServer,
				Message:    "channel image provider is not wired",
			}
		}

		accountView := req.AccountProviderView
		accessToken, _ := accountView["access_token"].(string)
		canOAuthRefresh := ch == chatgpt.ChannelID &&
			tokenRefresher != nil &&
			tokenRefresher.Pool != nil &&
			strings.TrimSpace(req.AccountID) != "" &&
			strings.TrimSpace(anyString(accountView["refresh_token"])) != ""

		emitSubStage := func(subStage, status, reason string) {
			if req.OnSubStage != nil {
				req.OnSubStage(subStage, status, reason)
			}
		}

		// 若已有 ChatGPT 账号仅导入了 refresh_token 尚未换取 access_token，出站前先单飞续期。
		if canOAuthRefresh && strings.TrimSpace(accessToken) == "" {
			emitSubStage(observability.SubStageAuthRefresh, observability.StageStatusStarted, "missing_access_token")
			if nextTok, nextView, ok := refreshAndReloadProviderView(ctx, tokenRefresher, req.AccountID); ok {
				accessToken = nextTok
				accountView = nextView
				emitSubStage(observability.SubStageAuthRefresh, observability.StageStatusOK, "")
			} else {
				emitSubStage(observability.SubStageAuthRefresh, observability.StageStatusFailed, "refresh_failed")
			}
		}

		var onAccepted channels.AcceptanceSink
		if req.OnAccepted != nil {
			onAccepted = func(cbCtx context.Context, cp channels.AcceptanceCheckpoint) error {
				return req.OnAccepted(cbCtx, media.AcceptanceReport{
					ChannelID:       cp.ChannelID,
					LineID:          cp.LineID,
					Mode:            string(cp.Mode),
					ExpectedCount:   cp.ExpectedCount,
					TaskIDs:         append([]string(nil), cp.TaskIDs...),
					Complete:        cp.Complete,
					ProviderBaseURL: cp.ProviderBaseURL,
				})
			}
		}

		buildImageReq := func(tok string, acc map[string]any) channels.ImageRequest {
			return channels.ImageRequest{
				AccessToken:   tok,
				LineID:        req.Model.LineID,
				Account:       acc,
				Proxy:         req.ProxyURL,
				RequireProxy:  req.RequireProxy,
				SkipSSLVerify: req.SkipSSLVerify,
				Model:         req.Model.ID,
				Prompt:        req.Prompt,
				Size:          req.Size,
				Quality:       req.Quality,
				N:             req.N,
				OnAccepted:    onAccepted,
				OnSubStage:    req.OnSubStage,
			}
		}

		invokeOnce := func(tok string, acc map[string]any) (channels.MediaResult, error) {
			imgReq := buildImageReq(tok, acc)
			if req.Operation == media.OpEdit {
				editReq := channels.EditRequest{
					ImageRequest: imgReq,
					Images:       make([]channels.InputImage, 0, len(req.Images)),
				}
				for i, in := range req.Images {
					editReq.Images = append(editReq.Images, channels.InputImage{
						Bytes:       in.Bytes,
						ContentType: in.ContentType,
						FileName:    in.FileName,
					})
					if i == 0 {
						editReq.ImageBytes = in.Bytes
						editReq.ContentType = in.ContentType
					}
				}
				if req.Mask != nil {
					editReq.Mask = &channels.InputImage{
						Bytes:       req.Mask.Bytes,
						ContentType: req.Mask.ContentType,
						FileName:    req.Mask.FileName,
					}
				}
				return provider.Edit(ctx, editReq)
			}
			return provider.Generate(ctx, imgReq)
		}

		result, err := invokeOnce(accessToken, accountView)
		if err != nil {
			var dlAuthErr *chatgpt.AssetDownloadAuthError
			if errors.As(err, &dlAuthErr) && dlAuthErr != nil {
				// 上游已受理并产出资产引用，仅在拉取元数据或下载图片阶段遇到 401：
				// 刷新 OAuth 后仅允许按已获资产信息恢复下载，严禁再次调用 invokeOnce 重新提交生成。
				if canOAuthRefresh && ctx.Err() == nil {
					emitSubStage(observability.SubStageAuthRefresh, observability.StageStatusStarted, "download_401")
					if nextTok, nextView, ok := refreshAndReloadProviderView(ctx, tokenRefresher, req.AccountID); ok {
						emitSubStage(observability.SubStageAuthRefresh, observability.StageStatusOK, "")
						if recovery, okRec := provider.(chatgpt.AssetDownloadRecoveryProvider); okRec {
							result, err = recovery.DownloadRecoveredAssets(ctx, buildImageReq(nextTok, nextView), dlAuthErr)
						} else {
							err = chatgpt.PromoteAcceptedDownloadFailure(dlAuthErr, err)
						}
					} else {
						emitSubStage(observability.SubStageAuthRefresh, observability.StageStatusFailed, "refresh_failed")
						err = chatgpt.PromoteAcceptedDownloadFailure(dlAuthErr, err)
					}
				} else {
					err = chatgpt.PromoteAcceptedDownloadFailure(dlAuthErr, err)
				}
			} else if canOAuthRefresh && isSafeUnacceptedAuth401(err) && ctx.Err() == nil {
				// 仅当明确尚未被上游受理（如 POST 生成请求本身返回 401）时，允许单飞续期并重提一次。
				emitSubStage(observability.SubStageAuthRefresh, observability.StageStatusStarted, "unaccepted_401")
				if nextTok, nextView, ok := refreshAndReloadProviderView(ctx, tokenRefresher, req.AccountID); ok {
					emitSubStage(observability.SubStageAuthRefresh, observability.StageStatusOK, "")
					result, err = invokeOnce(nextTok, nextView)
				} else {
					emitSubStage(observability.SubStageAuthRefresh, observability.StageStatusFailed, "refresh_failed")
				}
			}
		}
		if err != nil {
			return media.ProviderOutput{}, err
		}

		outputs := make([]media.ProviderImageOutput, 0, max(1, len(result.Images)))
		if len(result.Images) > 0 {
			for _, item := range result.Images {
				outputs = append(outputs, media.ProviderImageOutput{
					Bytes:         item.Bytes,
					ContentType:   item.ContentType,
					RevisedPrompt: item.RevisedPrompt,
				})
			}
		} else if len(result.Bytes) > 0 {
			outputs = append(outputs, media.ProviderImageOutput{
				Bytes: result.Bytes,
			})
		}

		return media.ProviderOutput{
			Images:        outputs,
			UpstreamID:    result.UpstreamID,
			OutboundCount: req.N,
		}, nil
	})
}

// WiredChannelsFromProviders 从渠道 ImageProvider 映射生成与 ListAuthorizedImageModels 及 ResolveModel 共用的接线表。
func WiredChannelsFromProviders(providers map[string]channels.ImageProvider) map[string]bool {
	wired := make(map[string]bool, len(providers))
	for k, p := range providers {
		key := strings.ToLower(strings.TrimSpace(k))
		if key != "" && p != nil {
			wired[key] = true
			if ch, _, hasColon := strings.Cut(key, ":"); hasColon && ch != "" {
				// 某条子线路显式接线时，标记其余未声明的子线路按显式布尔值判定。
				if _, exists := wired[ch]; !exists {
					wired[ch] = false
				}
			}
		}
	}
	return wired
}

// NewRegistryModelResolver 构造统一模型解析函数，确保 /v1/models、/v1/images/* 与 /api/diagnostics/images 共用同一套目录、启用状态与接线判断。
func NewRegistryModelResolver(reg *channels.Registry, cfg *config.Store, wiredChannels map[string]bool) media.ModelResolver {
	return func(modelID string) (media.ResolvedModel, bool) {
		activeReg := reg
		if activeReg == nil {
			activeReg = channels.Default()
		}
		spec, ok := activeReg.ResolveImageModelWithConfig(cfg, modelID)
		if !ok {
			return media.ResolvedModel{}, false
		}
		liveDesc, liveOK := activeReg.Live(cfg, spec.ChannelID)
		channelEnabled := liveOK && liveDesc.Enabled

		providerWired := true
		if wiredChannels != nil {
			if spec.ChannelID == channels.DefaultID && (spec.LineID == "" || strings.EqualFold(spec.LineID, "auto")) {
				providerWired = wiredChannels[spec.ChannelID] ||
					wiredChannels[spec.ChannelID+":web"] ||
					wiredChannels[spec.ChannelID+":codex"]
			} else if lineWired, hasLine := wiredChannels[spec.ChannelID+":"+spec.LineID]; hasLine {
				providerWired = lineWired
			} else {
				providerWired = wiredChannels[spec.ChannelID]
			}
		}

		return media.ResolvedModel{
			ID:             spec.ID,
			ChannelID:      spec.ChannelID,
			LineID:         spec.LineID,
			OwnedBy:        spec.OwnedBy,
			SupportsImage:  spec.SupportsImage,
			SupportsEdit:   spec.SupportsEdit,
			ChannelEnabled: channelEnabled,
			ProviderWired:  providerWired,
		}, true
	}
}

func refreshAndReloadProviderView(
	ctx context.Context,
	refresher *accounts.TokenRefresher,
	accountID string,
) (string, map[string]any, bool) {
	res, err := refresher.RefreshAccount(ctx, accountID)
	if err != nil || res.Outcome != accounts.RefreshOutcomeUpdated {
		return "", nil, false
	}
	snap, ok := refresher.Pool.GetAccount(accountID)
	if !ok {
		return "", nil, false
	}
	view := snap.ProviderView()
	tok, _ := view["access_token"].(string)
	if strings.TrimSpace(tok) == "" {
		return "", nil, false
	}
	return tok, view, true
}

// isSafeUnacceptedAuth401 仅对明确尚未被上游受理的 HTTP 401 返回 true。
// 一旦错误标记为已受理（AssetDownloadAuthError / Accepted / UncertainAcceptance / 已有 UpstreamID / 处于 poll 或 download 阶段），
// 严格返回 false，彻底杜绝再次提交生成导致重复扣费。
func isSafeUnacceptedAuth401(err error) bool {
	if err == nil {
		return false
	}
	var dlAuthErr *chatgpt.AssetDownloadAuthError
	if errors.As(err, &dlAuthErr) && dlAuthErr != nil {
		return false
	}
	if errors.Is(err, media.ErrUncertainUpstreamAcceptance) {
		return false
	}
	var provErr *media.ProviderError
	if errors.As(err, &provErr) && provErr != nil {
		if provErr.Accepted ||
			provErr.UncertainAcceptance ||
			strings.TrimSpace(provErr.UpstreamID) != "" ||
			provErr.Stage == media.StagePoll ||
			provErr.Stage == media.StageDownload {
			return false
		}
		return provErr.StatusCode == http.StatusUnauthorized
	}
	var svcErr *media.ServiceError
	if errors.As(err, &svcErr) && svcErr != nil {
		return svcErr.HTTPStatus == http.StatusUnauthorized
	}
	return false
}

// NewProviderMapRecoveryExecutor 将实现了 channels.UpstreamTaskRecoveryProvider 的渠道（Vivify、igly）
// 桥接为只读的 media.UpstreamRecoveryExecutor。内部仅保留只读查询接口引用，严禁持有或调用 Generate / Edit。
func NewProviderMapRecoveryExecutor(
	providers map[string]channels.ImageProvider,
	store *config.Store,
) media.UpstreamRecoveryExecutor {
	normalized := make(map[string]channels.UpstreamTaskRecoveryProvider, len(providers))
	for k, p := range providers {
		key := strings.ToLower(strings.TrimSpace(k))
		if key == "" || p == nil {
			continue
		}
		if rp, ok := p.(channels.UpstreamTaskRecoveryProvider); ok && rp != nil {
			normalized[key] = rp
		}
	}
	return &providerMapRecoveryExecutor{
		providers: normalized,
		store:     store,
	}
}

type providerMapRecoveryExecutor struct {
	providers map[string]channels.UpstreamTaskRecoveryProvider
	store     *config.Store
}

func (e *providerMapRecoveryExecutor) PollAcceptedTask(
	ctx context.Context,
	req media.UpstreamRecoveryQuery,
) (media.UpstreamRecoveryOutcome, error) {
	if e == nil {
		return media.UpstreamRecoveryOutcome{
			Status:     media.UpstreamPollStatusUncertain,
			ReasonCode: "recovery_provider_unavailable",
			Err:        errors.New("upstream recovery executor is nil"),
		}, nil
	}
	ch := strings.ToLower(strings.TrimSpace(req.ChannelID))
	line := strings.ToLower(strings.TrimSpace(req.LineID))

	var rp channels.UpstreamTaskRecoveryProvider
	if line != "" {
		rp = e.providers[ch+":"+line]
	}
	if rp == nil {
		rp = e.providers[ch]
	}
	if rp == nil {
		return media.UpstreamRecoveryOutcome{
			Status:     media.UpstreamPollStatusUncertain,
			ReasonCode: "recovery_provider_unavailable",
			Err:        errors.New("channel does not support read-only upstream task recovery"),
		}, nil
	}

	var accessToken string
	if req.AccountProviderView != nil {
		accessToken, _ = req.AccountProviderView["access_token"].(string)
	}
	chReq := channels.UpstreamRecoveryRequest{
		ChannelID:     ch,
		LineID:        req.LineID,
		Mode:          channels.RecoveryMode(strings.TrimSpace(req.Mode)),
		ExpectedCount: req.ExpectedCount,
		TaskIDs:       append([]string(nil), req.TaskIDs...),
		AccessToken:   accessToken,
		Account:       req.AccountProviderView,
		Proxy:         req.ProxyURL,
		RequireProxy:  req.RequireProxy,
		SkipSSLVerify: req.SkipSSLVerify,
	}

	res, err := rp.PollAcceptedTask(ctx, chReq)
	out := media.UpstreamRecoveryOutcome{
		Status:     mapUpstreamPollStatus(res.Status),
		UpstreamID: res.UpstreamID,
		ReasonCode: res.ReasonCode,
		RetryAfter: res.RetryAfter,
		Err:        res.Err,
	}
	if len(res.Images) > 0 {
		out.Images = make([]media.ProviderImageOutput, 0, len(res.Images))
		for _, img := range res.Images {
			out.Images = append(out.Images, media.ProviderImageOutput{
				Bytes:         img.Bytes,
				ContentType:   img.ContentType,
				RevisedPrompt: img.RevisedPrompt,
			})
		}
	}
	if err != nil && out.Err == nil {
		out.Err = err
	}
	return out, err
}

func (e *providerMapRecoveryExecutor) CurrentProviderBaseURLHash(channelID string) string {
	raw := strings.ToLower(strings.TrimSpace(channelID))
	if raw == "" {
		return ""
	}
	ch := raw
	line := ""
	if baseCh, parsedLine, hasColon := strings.Cut(raw, ":"); hasColon {
		ch = strings.TrimSpace(baseCh)
		line = strings.TrimSpace(parsedLine)
	}
	if ch == "" {
		return ""
	}
	var baseURL string
	// 若已注入带显式 BaseURL 的静态插件实例（支持 ch 与 ch+":"+line 键），优先取其规范化 BaseURL，避免与 e.store 中的默认配置失配。
	if e != nil && len(e.providers) > 0 {
		var rp channels.UpstreamTaskRecoveryProvider
		if line != "" {
			rp = e.providers[ch+":"+line]
		}
		if rp == nil {
			rp = e.providers[ch]
		}
		if rp == nil && line == "" {
			if sameLine := e.providers[ch+":"+ch]; sameLine != nil {
				rp = sameLine
			} else {
				prefix := ch + ":"
				keys := make([]string, 0, len(e.providers))
				for k := range e.providers {
					if strings.HasPrefix(k, prefix) {
						keys = append(keys, k)
					}
				}
				sort.Strings(keys)
				for _, k := range keys {
					if cand := e.providers[k]; cand != nil {
						rp = cand
						break
					}
				}
			}
		}
		if rp != nil {
			switch typed := rp.(type) {
			case *vivify.Plugin:
				if typed != nil && strings.TrimSpace(typed.BaseURL) != "" {
					baseURL = vivify.NormalizeBaseURL(typed.BaseURL)
				}
			case vivify.Plugin:
				if strings.TrimSpace(typed.BaseURL) != "" {
					baseURL = vivify.NormalizeBaseURL(typed.BaseURL)
				}
			case *igly.Plugin:
				if typed != nil && strings.TrimSpace(typed.BaseURL) != "" {
					baseURL = igly.NormalizeBaseURL(typed.BaseURL)
				}
			case igly.Plugin:
				if strings.TrimSpace(typed.BaseURL) != "" {
					baseURL = igly.NormalizeBaseURL(typed.BaseURL)
				}
			}
		}
	}
	if baseURL == "" && e != nil && e.store != nil {
		switch ch {
		case vivify.ChannelID:
			baseURL = vivify.LoadConfig(e.store).BaseURL
		case igly.ChannelID:
			baseURL = igly.LoadBaseURL(e.store)
		case chatgpt.ChannelID:
			baseURL = firstNonEmptyString(channelString(e.store, chatgpt.ChannelID, "base_url"), chatgpt.BaseURL)
		default:
			baseURL = channelString(e.store, ch, "base_url")
		}
	}
	if baseURL == "" {
		switch ch {
		case vivify.ChannelID:
			baseURL = vivify.DefaultBaseURL
		case igly.ChannelID:
			baseURL = igly.DefaultBaseURL
		case chatgpt.ChannelID:
			baseURL = chatgpt.BaseURL
		}
	}
	return media.ComputeProviderBaseURLHash(baseURL)
}

func mapUpstreamPollStatus(status channels.UpstreamPollStatus) media.UpstreamRecoveryPollStatus {
	switch status {
	case channels.UpstreamPollPending:
		return media.UpstreamPollStatusPending
	case channels.UpstreamPollSucceeded:
		return media.UpstreamPollStatusSucceeded
	case channels.UpstreamPollFailed:
		return media.UpstreamPollStatusFailed
	default:
		return media.UpstreamPollStatusUncertain
	}
}

var _ media.UpstreamRecoveryExecutor = (*providerMapRecoveryExecutor)(nil)
