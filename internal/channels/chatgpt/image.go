package chatgpt

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/policy"
	"github.com/jiujiu532/jovemage/internal/transport"
)

func emitImageSubStage(fn channels.SubStageSink, subStage, status, reason string) {
	if fn != nil {
		fn(subStage, status, reason)
	}
}

const imageMaxN = 4

// Generate 实现 channels.ImageProvider：按 Web 或 Codex 线路执行纯 Go 文生图。
func (p Plugin) Generate(ctx context.Context, req channels.ImageRequest) (channels.MediaResult, error) {
	return p.Client().GenerateImage(ctx, req)
}

// Edit 实现 channels.ImageProvider：按 Web 或 Codex 线路执行参考图上传、蒙版合成与图片编辑。
func (p Plugin) Edit(ctx context.Context, req channels.EditRequest) (channels.MediaResult, error) {
	return p.Client().EditImage(ctx, req)
}

// AttemptImage 供账号池 Runner 执行一次带账号快照补全的文生图尝试。
func (p Plugin) AttemptImage(ctx context.Context, _ accounts.Reservation, account accounts.AccountSnapshot, req channels.ImageRequest) (any, accounts.Outcome, error) {
	req.AccessToken = firstNonEmpty(req.AccessToken, account.AccessToken)
	provider := account.ProviderView()
	if req.Account == nil {
		req.Account = provider
	}
	if proxyVal, ok := provider["proxy"].(string); ok {
		req.Proxy = firstNonEmpty(req.Proxy, proxyVal)
	}
	if asBool(provider["require_proxy"]) {
		req.RequireProxy = true
	}
	result, err := p.Generate(ctx, req)
	if err != nil {
		return result, Classify(err).WithUpstreamID(result.UpstreamID), err
	}
	return result, accounts.SuccessOutcome().WithUpstreamID(result.UpstreamID), nil
}

// GenerateImage 执行单次（1..4 张）Web 或 Codex 线路文生图。
func (c Client) GenerateImage(ctx context.Context, req channels.ImageRequest) (channels.MediaResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return channels.MediaResult{}, err
	}
	return c.executeImage(ctx, req, nil, string(media.OpGenerate))
}

// EditImage 执行单次（1..4 张）Web 或 Codex 线路参考图生成或蒙版编辑。
// 缺图、图像损坏或蒙版尺寸失配均在任何出站请求前返回 400 *media.ServiceError（0 出站）。
func (c Client) EditImage(ctx context.Context, req channels.EditRequest) (channels.MediaResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return channels.MediaResult{}, err
	}
	prepared, err := prepareEditImages(req)
	if err != nil {
		return channels.MediaResult{}, err
	}
	return c.executeImage(ctx, req.ImageRequest, prepared, string(media.OpEdit))
}

// DownloadRecoveredAssets 在上游已受理生成并产出会话/资产引用、仅取图或拉取元数据返回 401 后，
// 使用刷新后的新 access_token 恢复下载已生成图片；全程严格禁止重新提交生成请求（0 次 POST 生成）。
func (c Client) DownloadRecoveredAssets(
	ctx context.Context,
	req channels.ImageRequest,
	authErr *AssetDownloadAuthError,
) (channels.MediaResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if authErr == nil {
		return channels.MediaResult{}, &media.ProviderError{
			FeedbackKind: policy.FeedbackNetworkTemporary,
			Stage:        media.StageDownload,
			StatusCode:   http.StatusBadGateway,
			Code:         media.ErrCodeUpstreamError,
			Message:      "missing recoverable asset metadata",
		}
	}
	if err := ctx.Err(); err != nil {
		return channels.MediaResult{
			UpstreamID: authErr.UpstreamID,
			Model:      authErr.CanonicalModel,
			Operation:  authErr.Operation,
			ChannelID:  ChannelID,
			LineID:     authErr.LineID,
		}, PromoteAcceptedDownloadFailure(authErr, err)
	}
	token := firstNonEmpty(strings.TrimSpace(req.AccessToken), accessTokenOf(req.Account))
	if token == "" || c.Transport == nil {
		return channels.MediaResult{
			UpstreamID: authErr.UpstreamID,
			Model:      authErr.CanonicalModel,
			Operation:  authErr.Operation,
			ChannelID:  ChannelID,
			LineID:     authErr.LineID,
		}, PromoteAcceptedDownloadFailure(authErr, errors.New("missing refreshed access_token or transport for asset recovery"))
	}

	proxyURL, requireProxy := resolveEgress(req.Proxy, req.RequireProxy, req.Account)
	skipSSLVerify := req.SkipSSLVerify || asBool(req.Account["skip_ssl_verify"])
	mergedAccount := mergeAccountView(req.Account, token, proxyURL, requireProxy, skipSSLVerify)
	workspaceID := ExtractWorkspaceAccountID(mergedAccount, token)
	fp := NormalizeFingerprint(mergedAccount)

	timeout := c.Timeout
	if timeout <= 0 {
		timeout = time.Duration(DefaultConversationTimeoutSeconds) * time.Second
	}

	ec := imageExecutionContext{
		lineID:         authErr.LineID,
		canonicalModel: authErr.CanonicalModel,
		operation:      authErr.Operation,
		token:          token,
		workspaceID:    workspaceID,
		account:        mergedAccount,
		fp:             fp,
		proxyURL:       proxyURL,
		requireProxy:   requireProxy,
		skipSSLVerify:  skipSSLVerify,
		timeout:        timeout,
		now:            time.Now().UTC(),
		secrets:        collectSecrets(token, proxyURL, req.Account),
		n:              max(1, authErr.ExpectedTotal),
		onSubStage:     req.OnSubStage,
	}

	outputs := append([]channels.GeneratedImage(nil), authErr.PartialOutputs...)
	firstExt := authErr.FirstExt
	primaryUpstreamID := firstNonEmpty(authErr.UpstreamID, authErr.ConversationID)
	pending := append([]RecoverableAsset(nil), authErr.PendingAssets...)

	switch authErr.LineID {
	case LineCodex:
		if len(outputs)+len(pending) > ec.n {
			return channels.MediaResult{
				UpstreamID: primaryUpstreamID,
				Model:      authErr.CanonicalModel,
				Operation:  authErr.Operation,
				ChannelID:  ChannelID,
				LineID:     authErr.LineID,
			}, PromoteAcceptedDownloadFailure(authErr, fmt.Errorf("recovered codex assets count mismatch: got %d, expected %d", len(outputs)+len(pending), ec.n))
		}
		for _, asset := range pending {
			emitImageSubStage(ec.onSubStage, observability.SubStageDownload, observability.StageStatusStarted, "")
			rawBytes, dlErr := c.downloadCodexAssetURL(ctx, ec, asset.DownloadURL, primaryUpstreamID)
			if dlErr != nil {
				emitImageSubStage(ec.onSubStage, observability.SubStageDownload, observability.StageStatusFailed, "")
				return channels.MediaResult{
					UpstreamID: primaryUpstreamID,
					Model:      authErr.CanonicalModel,
					Operation:  authErr.Operation,
					ChannelID:  ChannelID,
					LineID:     authErr.LineID,
				}, PromoteAcceptedDownloadFailure(authErr, dlErr)
			}
			emitImageSubStage(ec.onSubStage, observability.SubStageDownload, observability.StageStatusOK, "")
			valid, valErr := media.ValidateImageBytes(
				rawBytes,
				media.DefaultMaxOutputSingleImageBytes,
				media.DefaultMaxImageDimension,
				media.DefaultMaxImagePixels,
			)
			if valErr != nil {
				return channels.MediaResult{
					UpstreamID: primaryUpstreamID,
					Model:      authErr.CanonicalModel,
					Operation:  authErr.Operation,
					ChannelID:  ChannelID,
					LineID:     authErr.LineID,
				}, PromoteAcceptedDownloadFailure(authErr, fmt.Errorf("codex recovered image payload failed validation: %w", valErr))
			}
			if firstExt == "" {
				firstExt = strings.TrimPrefix(valid.Ext, ".")
			}
			outputs = append(outputs, channels.GeneratedImage{
				Bytes:         valid.Bytes,
				ContentType:   valid.MIMEType,
				RevisedPrompt: asset.RevisedPrompt,
			})
		}

	default:
		if authErr.NeedsConversationFetch && len(pending) == 0 && strings.TrimSpace(authErr.ConversationID) != "" {
			excluded := make(map[string]bool, len(authErr.ExcludedAssetIDs))
			for _, id := range authErr.ExcludedAssetIDs {
				excluded[id] = true
			}
			emitImageSubStage(ec.onSubStage, observability.SubStagePoll, observability.StageStatusStarted, "")
			fetchedIDs, fetchErr := c.fetchConversationGeneratedAssetIDs(ctx, ec, authErr.ConversationID, excluded)
			if fetchErr != nil {
				emitImageSubStage(ec.onSubStage, observability.SubStagePoll, observability.StageStatusFailed, "")
				return channels.MediaResult{
					UpstreamID: primaryUpstreamID,
					Model:      authErr.CanonicalModel,
					Operation:  authErr.Operation,
					ChannelID:  ChannelID,
					LineID:     authErr.LineID,
				}, PromoteAcceptedDownloadFailure(authErr, fetchErr)
			}
			emitImageSubStage(ec.onSubStage, observability.SubStagePoll, observability.StageStatusOK, "")
			for _, id := range fetchedIDs {
				pending = append(pending, RecoverableAsset{AssetID: id})
			}
		}
		if len(outputs)+len(pending) > ec.n {
			return channels.MediaResult{
				UpstreamID: primaryUpstreamID,
				Model:      authErr.CanonicalModel,
				Operation:  authErr.Operation,
				ChannelID:  ChannelID,
				LineID:     authErr.LineID,
			}, PromoteAcceptedDownloadFailure(authErr, fmt.Errorf("recovered web assets count mismatch: got %d, expected %d", len(outputs)+len(pending), ec.n))
		}
		for _, asset := range pending {
			emitImageSubStage(ec.onSubStage, observability.SubStageDownload, observability.StageStatusStarted, "")
			rawBytes, mimeType, ext, dlErr := c.downloadWebGeneratedAsset(ctx, ec, authErr.ConversationID, asset.AssetID)
			if dlErr != nil {
				emitImageSubStage(ec.onSubStage, observability.SubStageDownload, observability.StageStatusFailed, "")
				return channels.MediaResult{
					UpstreamID: primaryUpstreamID,
					Model:      authErr.CanonicalModel,
					Operation:  authErr.Operation,
					ChannelID:  ChannelID,
					LineID:     authErr.LineID,
				}, PromoteAcceptedDownloadFailure(authErr, dlErr)
			}
			emitImageSubStage(ec.onSubStage, observability.SubStageDownload, observability.StageStatusOK, "")
			if firstExt == "" {
				firstExt = ext
			}
			if primaryUpstreamID == "" {
				primaryUpstreamID = asset.AssetID
			}
			outputs = append(outputs, channels.GeneratedImage{
				Bytes:         rawBytes,
				ContentType:   mimeType,
				RevisedPrompt: asset.RevisedPrompt,
			})
		}
	}

	if len(outputs) == 0 || len(outputs) != ec.n {
		return channels.MediaResult{
			UpstreamID: primaryUpstreamID,
			Model:      authErr.CanonicalModel,
			Operation:  authErr.Operation,
			ChannelID:  ChannelID,
			LineID:     authErr.LineID,
		}, PromoteAcceptedDownloadFailure(authErr, fmt.Errorf("recovered generated assets count mismatch: got %d, expected %d", len(outputs), ec.n))
	}

	return channels.MediaResult{
		Bytes:      outputs[0].Bytes,
		Ext:        firstExt,
		UpstreamID: primaryUpstreamID,
		Model:      authErr.CanonicalModel,
		Operation:  authErr.Operation,
		ChannelID:  ChannelID,
		LineID:     authErr.LineID,
		Images:     outputs,
	}, nil
}

type imageExecutionContext struct {
	lineID         string
	canonicalModel string
	operation      string
	token          string
	workspaceID    string
	account        map[string]any
	fp             Fingerprint
	proxyURL       string
	requireProxy   bool
	skipSSLVerify  bool
	timeout        time.Duration
	now            time.Time
	secrets        []string
	n              int
	prompt         string
	size           string
	quality        string
	images         []preparedInputImage
	onSubStage     channels.SubStageSink
}

func (c Client) executeImage(
	ctx context.Context,
	req channels.ImageRequest,
	images []preparedInputImage,
	operation string,
) (channels.MediaResult, error) {
	token := firstNonEmpty(strings.TrimSpace(req.AccessToken), accessTokenOf(req.Account))
	lineID, canonicalModel, lineErr := c.resolveImageLineAndModel(req.LineID, req.Model, req.Account, token)
	if lineErr != nil {
		return channels.MediaResult{}, lineErr
	}
	if permErr := checkAccountLinePermission(req.Account, token, lineID); permErr != nil {
		return channels.MediaResult{}, permErr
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
	if !utf8.ValidString(prompt) || len(prompt) > media.DefaultMaxPromptBytes {
		return channels.MediaResult{}, &media.ServiceError{
			HTTPStatus: http.StatusBadRequest,
			Code:       media.ErrCodeInvalidRequest,
			Type:       media.ErrTypeInvalidRequest,
			Message:    "prompt is invalid or exceeds maximum length",
		}
	}

	n := req.N
	if n == 0 {
		n = 1
	}
	if n < 1 || n > imageMaxN {
		return channels.MediaResult{}, &media.ServiceError{
			HTTPStatus: http.StatusBadRequest,
			Code:       media.ErrCodeInvalidRequest,
			Type:       media.ErrTypeInvalidRequest,
			Message:    fmt.Sprintf("n must be between 1 and %d", imageMaxN),
		}
	}

	if token == "" {
		return channels.MediaResult{}, &media.ServiceError{
			HTTPStatus: http.StatusUnauthorized,
			Code:       media.ErrCodePermissionDenied,
			Type:       media.ErrTypePermission,
			Message:    "access_token is required",
		}
	}
	if c.Transport == nil {
		return channels.MediaResult{}, &media.ProviderError{
			FeedbackKind: policy.FeedbackNetworkTemporary,
			Stage:        media.StageConnect,
			StatusCode:   http.StatusServiceUnavailable,
			Code:         media.ErrCodeChannelUnavailable,
			Message:      "chatgpt transport is required",
		}
	}

	proxyURL, requireProxy := resolveEgress(req.Proxy, req.RequireProxy, req.Account)
	skipSSLVerify := req.SkipSSLVerify || asBool(req.Account["skip_ssl_verify"])
	mergedAccount := mergeAccountView(req.Account, token, proxyURL, requireProxy, skipSSLVerify)
	workspaceID := ExtractWorkspaceAccountID(mergedAccount, token)
	fp := NormalizeFingerprint(mergedAccount)

	timeout := c.Timeout
	if timeout <= 0 {
		timeout = time.Duration(DefaultConversationTimeoutSeconds) * time.Second
	}

	execCtx := imageExecutionContext{
		lineID:         lineID,
		canonicalModel: canonicalModel,
		operation:      operation,
		token:          token,
		workspaceID:    workspaceID,
		account:        mergedAccount,
		fp:             fp,
		proxyURL:       proxyURL,
		requireProxy:   requireProxy,
		skipSSLVerify:  skipSSLVerify,
		timeout:        timeout,
		now:            time.Now().UTC(),
		secrets:        collectSecrets(token, proxyURL, req.Account),
		n:              n,
		prompt:         prompt,
		size:           strings.TrimSpace(req.Size),
		quality:        strings.TrimSpace(req.Quality),
		images:         images,
		onSubStage:     req.OnSubStage,
	}

	var (
		outputs    []channels.GeneratedImage
		upstreamID string
		firstExt   string
		err        error
	)
	switch lineID {
	case LineCodex:
		outputs, upstreamID, firstExt, err = c.executeCodexImage(ctx, execCtx)
	default:
		outputs, upstreamID, firstExt, err = c.executeWebImage(ctx, execCtx)
	}
	if err != nil {
		return channels.MediaResult{
			UpstreamID: upstreamID,
			Model:      canonicalModel,
			Operation:  operation,
			ChannelID:  ChannelID,
			LineID:     lineID,
		}, err
	}

	return channels.MediaResult{
		Bytes:      outputs[0].Bytes,
		Ext:        firstExt,
		UpstreamID: upstreamID,
		Model:      canonicalModel,
		Operation:  operation,
		ChannelID:  ChannelID,
		LineID:     lineID,
		Images:     outputs,
	}, nil
}

var disallowedOtherChannelPrefixes = []string{
	"firefly-",
	"gptimage2-",
	"elss-",
	"tokshub-",
	"vivify-",
	"igly-",
}

// isCodexAccount 判断账号是否应路由至 Codex 线路：
// 显式 line 限制优先，其次检查 is_codex、source_type == "codex"、client_id 或 JWT client_id。
func isCodexAccount(account map[string]any, token string) bool {
	if explicitLine := strings.ToLower(strings.TrimSpace(fieldString(account, "line"))); explicitLine != "" {
		if explicitLine == LineWeb {
			return false
		}
		if explicitLine == LineCodex {
			return true
		}
	}
	if isCodexAccountHint(account) {
		return true
	}
	if strings.EqualFold(fieldString(account, "client_id"), CodexOAuthClientID) {
		return true
	}
	tok := firstNonEmpty(strings.TrimSpace(token), accessTokenOf(account))
	return strings.EqualFold(DecodeJWTClientID(tok), CodexOAuthClientID)
}

// resolveImageLineAndModel 解析目标线路（web | codex | "" | auto）与规范模型名：
//   - rawLine 为 "" 或 "auto" 时，codex- 前缀模型走 Codex，其余根据账号 Codex 标记自动分流；
//   - rawModel 匹配当前配置的对外模型名（effectiveImageModelName）时，Web 与 Codex 两条线均可执行；
//   - 仍兼容历史内置 WebImageModels / CodexImageModels 并保留跨线校验；
//   - 已删四渠道、其他渠道及未知模型一律返回 400 unknown_model。
func (c Client) resolveImageLineAndModel(
	rawLine, rawModel string,
	account map[string]any,
	token string,
) (lineID string, canonicalModel string, err error) {
	line := strings.ToLower(strings.TrimSpace(rawLine))
	if line != "" && line != "auto" && line != LineWeb && line != LineCodex {
		return "", "", &media.ServiceError{
			HTTPStatus: http.StatusBadRequest,
			Code:       media.ErrCodeUnsupportedOperation,
			Type:       media.ErrTypeInvalidRequest,
			Message:    fmt.Sprintf("unsupported chatgpt image line %q", line),
		}
	}

	autoLineByAccount := func() string {
		if isCodexAccount(account, token) {
			return LineCodex
		}
		return LineWeb
	}

	configuredModel := c.effectiveImageModelName()
	model := strings.TrimSpace(rawModel)
	if model == "" {
		if line == LineWeb || line == LineCodex {
			return line, configuredModel, nil
		}
		return autoLineByAccount(), configuredModel, nil
	}

	lowerModel := strings.ToLower(model)
	for _, prefix := range disallowedOtherChannelPrefixes {
		if strings.HasPrefix(lowerModel, prefix) {
			return "", "", &media.ServiceError{
				HTTPStatus: http.StatusBadRequest,
				Code:       media.ErrCodeUnknownModel,
				Type:       media.ErrTypeInvalidRequest,
				Message:    fmt.Sprintf("unknown or unsupported chatgpt image model %q", model),
			}
		}
	}

	// rawModel 匹配自定义对外图片模型名且 rawLine=="auto"/"" 时，按账号能力分流而非强判 codex- 前缀。
	if strings.EqualFold(model, configuredModel) {
		if line == LineWeb || line == LineCodex {
			return line, configuredModel, nil
		}
		return autoLineByAccount(), configuredModel, nil
	}

	for _, candidate := range WebImageModels {
		if strings.EqualFold(model, candidate) {
			if line == LineCodex {
				return "", "", &media.ServiceError{
					HTTPStatus: http.StatusBadRequest,
					Code:       media.ErrCodeInvalidRequest,
					Type:       media.ErrTypeInvalidRequest,
					Message:    fmt.Sprintf("web model %q cannot be executed on codex line", candidate),
				}
			}
			return LineWeb, candidate, nil
		}
	}
	for _, candidate := range CodexImageModels {
		if strings.EqualFold(model, candidate) {
			if line == LineWeb {
				return "", "", &media.ServiceError{
					HTTPStatus: http.StatusBadRequest,
					Code:       media.ErrCodeInvalidRequest,
					Type:       media.ErrTypeInvalidRequest,
					Message:    fmt.Sprintf("codex model %q cannot be executed on web line", candidate),
				}
			}
			return LineCodex, candidate, nil
		}
	}

	return "", "", &media.ServiceError{
		HTTPStatus: http.StatusBadRequest,
		Code:       media.ErrCodeUnknownModel,
		Type:       media.ErrTypeInvalidRequest,
		Message:    fmt.Sprintf("unknown or unsupported chatgpt image model %q", model),
	}
}

func checkAccountLinePermission(account map[string]any, token string, targetLine string) error {
	if len(account) == 0 {
		return nil
	}
	if explicitLine := strings.ToLower(strings.TrimSpace(asString(account["line"]))); explicitLine != "" {
		if explicitLine != "both" && explicitLine != "all" && explicitLine != "auto" && explicitLine != targetLine {
			return &media.ServiceError{
				HTTPStatus: http.StatusForbidden,
				Code:       media.ErrCodePermissionDenied,
				Type:       media.ErrTypePermission,
				Message:    fmt.Sprintf("account is restricted to %q line, cannot execute %q", explicitLine, targetLine),
			}
		}
		return nil
	}
	src := strings.ToLower(strings.TrimSpace(asString(account["source_type"])))
	if src == "" || src == "chatgpt" || src == targetLine {
		return nil
	}
	// 默认导入 source_type="web" 但实际携带 Codex 凭据或标记的账号允许自动路由至 Codex 线路。
	if src == LineWeb && targetLine == LineCodex && isCodexAccount(account, token) {
		return nil
	}
	// 未显式限定 line=="codex" 时，source_type="codex" 账号同样兼容走 Web 线路（与号池、路由及目录层一致）。
	if src == LineCodex && targetLine == LineWeb {
		return nil
	}
	return &media.ServiceError{
		HTTPStatus: http.StatusForbidden,
		Code:       media.ErrCodePermissionDenied,
		Type:       media.ErrTypePermission,
		Message:    fmt.Sprintf("account source_type %q is not authorized for %q line", src, targetLine),
	}
}

// ============================================================================
// Web 线路实现（/backend-api/files 上传 + /backend-api/f/conversation + 文件下载）
// ============================================================================

type uploadedWebAttachment struct {
	FileID      string
	FileName    string
	ContentType string
	Size        int
	Width       int
	Height      int
}

func (c Client) executeWebImage(
	ctx context.Context,
	ec imageExecutionContext,
) ([]channels.GeneratedImage, string, string, error) {
	// 1. 参考图三步上传（POST /backend-api/files -> PUT upload_url -> POST /backend-api/files/{id}/uploaded）
	uploaded := make([]uploadedWebAttachment, 0, len(ec.images))
	uploadedIDSet := make(map[string]bool, len(ec.images))
	for _, img := range ec.images {
		emitImageSubStage(ec.onSubStage, observability.SubStageUpload, observability.StageStatusStarted, "")
		att, upErr := c.uploadWebReferenceImage(ctx, ec, img)
		if upErr != nil {
			emitImageSubStage(ec.onSubStage, observability.SubStageUpload, observability.StageStatusFailed, "")
			return nil, "", "", upErr
		}
		emitImageSubStage(ec.onSubStage, observability.SubStageUpload, observability.StageStatusOK, "")
		uploaded = append(uploaded, att)
		uploadedIDSet[att.FileID] = true
	}

	// 2. 提交 Web 生图/编辑会话并收集生成的图片资产 ID（每轮重新解析一次性 Sentinel Requirements Token）
	outputs := make([]channels.GeneratedImage, 0, ec.n)
	var firstExt string
	var primaryUpstreamID string

	for len(outputs) < ec.n {
		requirements := Requirements{}
		if c.Requirements != nil {
			emitImageSubStage(ec.onSubStage, observability.SubStageRequirements, observability.StageStatusStarted, "")
			resolved, reqErr := c.Requirements.Resolve(ctx, ec.account, ec.fp)
			if reqErr != nil && !errorsIsUnimplemented(reqErr) {
				emitImageSubStage(ec.onSubStage, observability.SubStageRequirements, observability.StageStatusFailed, "")
				classified := classifyRequirementsError(ctx, reqErr, ec.now, ec.secrets...)
				if len(outputs) > 0 || primaryUpstreamID != "" {
					classified = promoteAcceptedExecutionError(classified, primaryUpstreamID)
				}
				return nil, primaryUpstreamID, "", classified
			}
			if errorsIsUnimplemented(reqErr) {
				emitImageSubStage(ec.onSubStage, observability.SubStageRequirements, observability.StageStatusSkipped, "")
			} else {
				emitImageSubStage(ec.onSubStage, observability.SubStageRequirements, observability.StageStatusOK, "")
			}
			requirements = resolved
		}

		needed := ec.n - len(outputs)
		assetIDs, convID, turnErr := c.runWebImageConversationTurn(ctx, ec, requirements, uploaded, uploadedIDSet, needed)
		if convID != "" && primaryUpstreamID == "" {
			primaryUpstreamID = convID
		}
		if turnErr != nil {
			var dlAuthErr *AssetDownloadAuthError
			if errors.As(turnErr, &dlAuthErr) && dlAuthErr != nil {
				dlAuthErr.Accepted = true
				dlAuthErr.PartialOutputs = append([]channels.GeneratedImage(nil), outputs...)
				dlAuthErr.FirstExt = firstExt
				dlAuthErr.ExpectedTotal = ec.n
				if dlAuthErr.UpstreamID == "" {
					dlAuthErr.UpstreamID = primaryUpstreamID
				}
				return nil, firstNonEmpty(primaryUpstreamID, dlAuthErr.UpstreamID), "", dlAuthErr
			}
			if len(outputs) > 0 {
				turnErr = promoteAcceptedExecutionError(turnErr, primaryUpstreamID)
			}
			return nil, primaryUpstreamID, "", turnErr
		}

		// 严格在下载/截断前核对实际输出张数：绝不静默截断超额资产。
		if len(outputs)+len(assetIDs) > ec.n {
			effID := firstNonEmpty(primaryUpstreamID, convID)
			return nil, effID, "", &media.ProviderError{
				FeedbackKind:        policy.FeedbackNetworkTemporary,
				Stage:               media.StageSubmit,
				StatusCode:          http.StatusBadGateway,
				Code:                media.ErrCodeVerificationPending,
				Message:             fmt.Sprintf("chatgpt web output image count mismatch: got %d, expected %d", len(outputs)+len(assetIDs), ec.n),
				Accepted:            true,
				UncertainAcceptance: true,
				UpstreamID:          effID,
				Err:                 media.ErrUncertainUpstreamAcceptance,
			}
		}

		for idx, assetID := range assetIDs {
			emitImageSubStage(ec.onSubStage, observability.SubStageDownload, observability.StageStatusStarted, "")
			rawBytes, mimeType, ext, dlErr := c.downloadWebGeneratedAsset(ctx, ec, convID, assetID)
			if dlErr != nil {
				emitImageSubStage(ec.onSubStage, observability.SubStageDownload, observability.StageStatusFailed, "")
				effID := firstNonEmpty(primaryUpstreamID, convID, assetID)
				if isHTTPUnauthorizedError(dlErr) {
					pending := make([]RecoverableAsset, 0, len(assetIDs)-idx)
					for _, remID := range assetIDs[idx:] {
						pending = append(pending, RecoverableAsset{AssetID: remID})
					}
					return nil, effID, "", &AssetDownloadAuthError{
						LineID:         LineWeb,
						CanonicalModel: ec.canonicalModel,
						Operation:      ec.operation,
						UpstreamID:     effID,
						ConversationID: convID,
						Accepted:       true,
						PartialOutputs: append([]channels.GeneratedImage(nil), outputs...),
						FirstExt:       firstExt,
						PendingAssets:  pending,
						ExpectedTotal:  ec.n,
						Cause:          dlErr,
					}
				}
				return nil, effID, "", promoteAcceptedExecutionError(dlErr, effID)
			}
			emitImageSubStage(ec.onSubStage, observability.SubStageDownload, observability.StageStatusOK, "")
			if firstExt == "" {
				firstExt = ext
			}
			if primaryUpstreamID == "" {
				primaryUpstreamID = assetID
			}
			outputs = append(outputs, channels.GeneratedImage{
				Bytes:       rawBytes,
				ContentType: mimeType,
			})
		}
	}

	if len(outputs) != ec.n {
		return nil, primaryUpstreamID, "", &media.ProviderError{
			FeedbackKind:        policy.FeedbackNetworkTemporary,
			Stage:               media.StageSubmit,
			StatusCode:          http.StatusBadGateway,
			Code:                media.ErrCodeVerificationPending,
			Message:             fmt.Sprintf("chatgpt web output image count mismatch: got %d, expected %d", len(outputs), ec.n),
			Accepted:            true,
			UncertainAcceptance: true,
			UpstreamID:          primaryUpstreamID,
			Err:                 media.ErrUncertainUpstreamAcceptance,
		}
	}

	return outputs, primaryUpstreamID, firstExt, nil
}

func (c Client) uploadWebReferenceImage(
	ctx context.Context,
	ec imageExecutionContext,
	img preparedInputImage,
) (uploadedWebAttachment, error) {
	base := c.baseURL()
	baseHeaders := c.webJSONHeaders(ec)

	// Step 1: POST /backend-api/files 获取 file_id 与预签名 upload_url
	initPayload := map[string]any{
		"file_name": img.FileName,
		"file_size": len(img.Bytes),
		"use_case":  "multimodal",
		"width":     img.Width,
		"height":    img.Height,
	}
	initResp, err := c.Transport.Upload(ctx, transport.Request{
		Method:        http.MethodPost,
		URL:           base + FilesPath,
		Headers:       baseHeaders,
		Body:          transport.JSONBody(initPayload),
		Proxy:         ec.proxyURL,
		RequireProxy:  ec.requireProxy,
		SkipSSLVerify: ec.skipSSLVerify,
		Timeout:       ec.timeout,
	})
	if err != nil {
		return uploadedWebAttachment{}, classifyTransportError(ctx, media.StageUpload, err, "", false, ec.now, ec.secrets...)
	}
	if initResp.Status < 200 || initResp.Status >= 300 {
		return uploadedWebAttachment{}, classifyStageHTTPError(media.StageUpload, initResp.Status, initResp.Headers, initResp.Text(), "", ec.now, ec.secrets...)
	}

	var meta map[string]any
	if err := initResp.JSON(&meta); err != nil {
		return uploadedWebAttachment{}, &media.ProviderError{
			FeedbackKind: policy.FeedbackNetworkTemporary,
			Stage:        media.StageUpload,
			StatusCode:   http.StatusBadGateway,
			Code:         media.ErrCodeUpstreamError,
			Message:      "upstream file upload init returned invalid JSON",
		}
	}
	fileID := strings.TrimSpace(asString(meta["file_id"]))
	uploadURL := c.resolveRelativeURL(strings.TrimSpace(asString(meta["upload_url"])))
	if fileID == "" || uploadURL == "" {
		return uploadedWebAttachment{}, &media.ProviderError{
			FeedbackKind: policy.FeedbackNetworkTemporary,
			Stage:        media.StageUpload,
			StatusCode:   http.StatusBadGateway,
			Code:         media.ErrCodeUpstreamError,
			Message:      "upstream file upload metadata is missing file_id or upload_url",
		}
	}

	// Step 2: PUT upload_url 传输真实参考图（或 Mask 合成 PNG）二进制字节
	putHeaders := map[string]string{
		"Content-Type":   img.ContentType,
		"x-ms-blob-type": "BlockBlob",
		"x-ms-version":   "2020-04-08",
		"Origin":         base,
		"Referer":        base + "/",
		"User-Agent":     firstNonEmpty(ec.fp.UserAgent, DefaultUserAgent),
	}
	putResp, err := c.Transport.Upload(ctx, transport.Request{
		Method:        http.MethodPut,
		URL:           uploadURL,
		Headers:       putHeaders,
		Body:          img.Bytes,
		Proxy:         ec.proxyURL,
		RequireProxy:  ec.requireProxy,
		SkipSSLVerify: ec.skipSSLVerify,
		Timeout:       ec.timeout,
	})
	if err != nil {
		return uploadedWebAttachment{}, classifyTransportError(ctx, media.StageUpload, err, fileID, false, ec.now, ec.secrets...)
	}
	if putResp.Status < 200 || putResp.Status >= 300 {
		return uploadedWebAttachment{}, classifyStageHTTPError(media.StageUpload, putResp.Status, putResp.Headers, putResp.Text(), fileID, ec.now, ec.secrets...)
	}

	// Step 3: POST /backend-api/files/{file_id}/uploaded 确认文件上传完成
	completeResp, err := c.Transport.Upload(ctx, transport.Request{
		Method:        http.MethodPost,
		URL:           base + FilesPath + "/" + url.PathEscape(fileID) + "/uploaded",
		Headers:       baseHeaders,
		Body:          []byte("{}"),
		Proxy:         ec.proxyURL,
		RequireProxy:  ec.requireProxy,
		SkipSSLVerify: ec.skipSSLVerify,
		Timeout:       ec.timeout,
	})
	if err != nil {
		return uploadedWebAttachment{}, classifyTransportError(ctx, media.StageUpload, err, fileID, false, ec.now, ec.secrets...)
	}
	if completeResp.Status < 200 || completeResp.Status >= 300 {
		return uploadedWebAttachment{}, classifyStageHTTPError(media.StageUpload, completeResp.Status, completeResp.Headers, completeResp.Text(), fileID, ec.now, ec.secrets...)
	}

	return uploadedWebAttachment{
		FileID:      fileID,
		FileName:    img.FileName,
		ContentType: img.ContentType,
		Size:        len(img.Bytes),
		Width:       img.Width,
		Height:      img.Height,
	}, nil
}

func (c Client) runWebImageConversationTurn(
	ctx context.Context,
	ec imageExecutionContext,
	requirements Requirements,
	uploaded []uploadedWebAttachment,
	uploadedIDSet map[string]bool,
	imageCount int,
) ([]string, string, error) {
	base := c.baseURL()
	payload := c.buildWebImageConversationPayload(ec, uploaded, imageCount)
	bodyBytes, _ := json.Marshal(payload)

	extraHeaders := map[string]string{
		"Authorization":          "Bearer " + ec.token,
		"User-Agent":             firstNonEmpty(ec.fp.UserAgent, DefaultUserAgent),
		"Origin":                 base,
		"Referer":                base + "/",
		"X-OAI-MCP-Form-Version": "2",
		"X-OpenAI-Target-Route":  ImageConversationPath,
	}
	if ec.fp.DeviceID != "" {
		extraHeaders["OAI-Device-Id"] = ec.fp.DeviceID
	}
	if ec.fp.SessionID != "" {
		extraHeaders["OAI-Session-Id"] = ec.fp.SessionID
	}
	if ec.workspaceID != "" {
		extraHeaders["ChatGPT-Account-ID"] = ec.workspaceID
	}
	headers := ConversationHeaders(requirements, extraHeaders)

	emitImageSubStage(ec.onSubStage, observability.SubStageSubmit, observability.StageStatusStarted, "")
	stream, err := c.Transport.Stream(ctx, transport.Request{
		Method:        http.MethodPost,
		URL:           base + ImageConversationPath,
		Headers:       headers,
		Body:          bodyBytes,
		Proxy:         ec.proxyURL,
		RequireProxy:  ec.requireProxy,
		SkipSSLVerify: ec.skipSSLVerify,
		Timeout:       ec.timeout,
		Stream:        true,
	})
	if err != nil {
		emitImageSubStage(ec.onSubStage, observability.SubStageSubmit, observability.StageStatusFailed, "")
		return nil, "", classifyTransportError(ctx, media.StageSubmit, err, "", true, ec.now, ec.secrets...)
	}
	emitImageSubStage(ec.onSubStage, observability.SubStageSubmit, observability.StageStatusOK, "")
	defer stream.Close()

	parser := newConversationParser("", nil)
	var events []channels.ChatEvent
	var inlineStreamErr string

	emitImageSubStage(ec.onSubStage, observability.SubStageStream, observability.StageStatusStarted, "")
	for {
		chunk, recvErr := stream.Recv(ctx)
		if recvErr != nil {
			if errorsIsEOF(recvErr) {
				break
			}
			emitImageSubStage(ec.onSubStage, observability.SubStageStream, observability.StageStatusFailed, "")
			state := currentConversationState(parser, events)
			return nil, state.ConversationID, classifyTransportError(ctx, media.StageSubmit, recvErr, state.ConversationID, true, ec.now, ec.secrets...)
		}
		if errText := extractInlineSSEError(chunk); errText != "" && inlineStreamErr == "" {
			inlineStreamErr = errText
		}
		chunkEvents, done := parser.Consume(chunk)
		events = append(events, chunkEvents...)
		if done {
			break
		}
	}
	state := currentConversationState(parser, events)
	assetIDs := collectGeneratedWebAssetIDs(state.FileIDs, state.SedimentIDs, uploadedIDSet)

	// 若 SSE 流在收到 [DONE] 终态帧前异常提前 EOF，且尚未凑齐本轮请求的全部图片（含 0 张或部分出图），
	// 必须先将 stream 子事件标为 failed（premature_eof），再返回 UncertainAcceptance: true 进入 pending_verification，
	// 严禁外层循环自动发起第二轮重提（R7 / AC7）。
	if !state.Terminal && len(assetIDs) < imageCount && !state.Blocked && inlineStreamErr == "" {
		emitImageSubStage(ec.onSubStage, observability.SubStageStream, observability.StageStatusFailed, "premature_eof")
		return nil, state.ConversationID, &media.ProviderError{
			FeedbackKind:        policy.FeedbackNetworkTemporary,
			Stage:               media.StageSubmit,
			StatusCode:          http.StatusBadGateway,
			Code:                media.ErrCodeVerificationPending,
			Message:             "upstream SSE stream closed before terminal [DONE]",
			Accepted:            true,
			UncertainAcceptance: true,
			UpstreamID:          state.ConversationID,
			Err:                 media.ErrUncertainUpstreamAcceptance,
		}
	}
	emitImageSubStage(ec.onSubStage, observability.SubStageStream, observability.StageStatusOK, "")

	if len(assetIDs) == 0 && state.Blocked {
		return nil, state.ConversationID, classifyAssistantNoImage(state.Text, true, inlineStreamErr, state.ConversationID, ec.now, ec.secrets...)
	}
	if len(assetIDs) == 0 && inlineStreamErr != "" {
		return nil, state.ConversationID, classifyAssistantNoImage(state.Text, false, inlineStreamErr, state.ConversationID, ec.now, ec.secrets...)
	}

	// 若 SSE 流已正常 [DONE] 但异步图片写在会话详情中，且当前文本不是明确的违规/限流拒答，查询一次会话详情提取资产 ID。
	if len(assetIDs) == 0 && state.ConversationID != "" {
		emitImageSubStage(ec.onSubStage, observability.SubStagePoll, observability.StageStatusStarted, "")
		fetchedIDs, fetchErr := c.fetchConversationGeneratedAssetIDs(ctx, ec, state.ConversationID, uploadedIDSet)
		if fetchErr != nil {
			emitImageSubStage(ec.onSubStage, observability.SubStagePoll, observability.StageStatusFailed, "")
			// 会话已受理并产生 conversation_id，若查询会话详情遇到 401，必须包装为 AssetDownloadAuthError，
			// 允许刷新后仅恢复拉取会话详情与下载图片，绝不重提生成 POST。
			if isHTTPUnauthorizedError(fetchErr) {
				excluded := make([]string, 0, len(uploadedIDSet))
				for id := range uploadedIDSet {
					excluded = append(excluded, id)
				}
				sort.Strings(excluded)
				return nil, state.ConversationID, &AssetDownloadAuthError{
					LineID:                 LineWeb,
					CanonicalModel:         ec.canonicalModel,
					Operation:              ec.operation,
					UpstreamID:             state.ConversationID,
					ConversationID:         state.ConversationID,
					Accepted:               true,
					NeedsConversationFetch: true,
					ExcludedAssetIDs:       excluded,
					ExpectedTotal:          imageCount,
					Cause:                  fetchErr,
				}
			}
			// 若代理不可用或明确鉴权错误则直接上报；404（模拟上游未挂载会话详情）则回退按无图文本分类。
			var pe *media.ProviderError
			if errors.As(fetchErr, &pe) && pe.StatusCode != http.StatusNotFound {
				return nil, state.ConversationID, promoteAcceptedExecutionError(fetchErr, state.ConversationID)
			}
		} else {
			emitImageSubStage(ec.onSubStage, observability.SubStagePoll, observability.StageStatusOK, "")
			if len(fetchedIDs) > 0 {
				assetIDs = fetchedIDs
			}
		}
	}

	if len(assetIDs) == 0 {
		return nil, state.ConversationID, classifyAssistantNoImage(state.Text, state.Blocked, inlineStreamErr, state.ConversationID, ec.now, ec.secrets...)
	}
	return assetIDs, state.ConversationID, nil
}

func (c Client) buildWebImageConversationPayload(
	ec imageExecutionContext,
	uploaded []uploadedWebAttachment,
	imageCount int,
) ConversationPayload {
	msgID := newUUID()
	formattedPrompt := webImagePrompt(ec.prompt, ec.quality)

	contentType := "text"
	parts := make([]any, 0, len(uploaded)+1)
	var attachments []map[string]any
	if len(uploaded) > 0 {
		contentType = "multimodal_text"
		attachments = make([]map[string]any, 0, len(uploaded))
		for _, att := range uploaded {
			parts = append(parts, map[string]any{
				"content_type":  "image_asset_pointer",
				"asset_pointer": "sediment://" + att.FileID,
				"width":         att.Width,
				"height":        att.Height,
				"size_bytes":    att.Size,
			})
			attachments = append(attachments, map[string]any{
				"id":        att.FileID,
				"name":      att.FileName,
				"size":      att.Size,
				"width":     att.Width,
				"height":    att.Height,
				"mime_type": att.ContentType,
				"source":    "local",
			})
		}
	}
	parts = append(parts, formattedPrompt)

	metadata := map[string]any{
		"system_hints": []string{ImageHint},
	}
	if len(attachments) > 0 {
		metadata["attachments"] = attachments
	}
	if settings := webImageGenerationSettings(ec.size, imageCount); settings != nil {
		metadata["image_generation_settings"] = settings
	}

	userMessage := map[string]any{
		"id":     msgID,
		"author": map[string]any{"role": "user"},
		"content": map[string]any{
			"content_type": contentType,
			"parts":        parts,
		},
		"metadata": metadata,
	}

	return ConversationPayload{
		Action:                     "next",
		Messages:                   []any{userMessage},
		Model:                      c.effectiveWebUpstreamModel(),
		ParentMessageID:            newUUID(),
		ConversationMode:           map[string]any{"kind": "primary_assistant"},
		ForceUseSSE:                true,
		HistoryAndTrainingDisabled: true,
		Suggestions:                []any{},
		SupportedEncodings:         []any{"v1"},
		SystemHints:                []string{ImageHint},
		Timezone:                   "Asia/Shanghai",
		TimezoneOffsetMin:          -480,
		VariantPurpose:             "comparison_implicit",
		WebsocketRequestID:         newUUID(),
		ClientContextualInfo: map[string]any{
			"app_name":         "chatgpt.com",
			"is_dark_mode":     false,
			"page_height":      900,
			"page_width":       1400,
			"pixel_ratio":      2,
			"screen_height":    1440,
			"screen_width":     2560,
			"time_since_loaded": 120,
		},
	}
}

// webImagePrompt 在 Web 线路中将非 auto 的质量偏好合入文本提示词。
func webImagePrompt(prompt, quality string) string {
	q := strings.ToLower(strings.TrimSpace(quality))
	if q == "" || q == "auto" {
		return prompt
	}
	return prompt + "\n\nOutput image quality: " + q + "."
}

// webImageGenerationSettings 将尺寸（如 1024x1024、1536x1024、1024x1792）映射为网页端支持的宽高比枚举。
func webImageGenerationSettings(size string, count int) map[string]any {
	if count <= 0 {
		count = 1
	}
	trimmed := strings.ToLower(strings.TrimSpace(size))
	if trimmed == "" {
		if count > 1 {
			return map[string]any{"aspect_ratio": "1:1", "image_count": count}
		}
		return nil
	}
	parts := strings.Split(trimmed, "x")
	if len(parts) != 2 {
		return nil
	}
	w, errW := strconv.Atoi(strings.TrimSpace(parts[0]))
	h, errH := strconv.Atoi(strings.TrimSpace(parts[1]))
	if errW != nil || errH != nil || w <= 0 || h <= 0 {
		return nil
	}
	ratio := float64(w) / float64(h)
	options := []struct {
		label string
		value float64
	}{
		{"1:1", 1.0},
		{"4:3", 4.0 / 3.0},
		{"3:4", 3.0 / 4.0},
		{"16:9", 16.0 / 9.0},
		{"9:16", 9.0 / 16.0},
	}
	best := "1:1"
	bestDiff := math.MaxFloat64
	for _, opt := range options {
		diff := math.Abs(math.Log(ratio / opt.value))
		if diff < bestDiff {
			best = opt.label
			bestDiff = diff
		}
	}
	return map[string]any{
		"aspect_ratio": best,
		"image_count":  count,
	}
}

func currentConversationState(parser *conversationParser, events []channels.ChatEvent) ConversationState {
	if len(events) > 0 {
		return LastState(events)
	}
	return parser.state
}

func extractInlineSSEError(chunk string) string {
	trimmed := strings.TrimSpace(chunk)
	if !strings.HasPrefix(trimmed, "{") {
		return ""
	}
	var event map[string]any
	if json.Unmarshal([]byte(trimmed), &event) != nil {
		return ""
	}
	if errVal, exists := event["error"]; exists && errVal != nil {
		switch typed := errVal.(type) {
		case string:
			return strings.TrimSpace(typed)
		case map[string]any:
			return firstNonEmpty(asString(typed["message"]), asString(typed["code"]), mustCompactString(typed))
		default:
			return mustCompactString(typed)
		}
	}
	if code := strings.TrimSpace(asString(event["error_code"])); code != "" {
		return code
	}
	return ""
}

func mustCompactString(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

func collectGeneratedWebAssetIDs(fileIDs, sedimentIDs []string, excluded map[string]bool) []string {
	var out []string
	seen := make(map[string]bool)
	for _, list := range [][]string{fileIDs, sedimentIDs} {
		for _, raw := range list {
			id := strings.TrimSpace(raw)
			if id == "" || seen[id] || excluded[id] {
				continue
			}
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

func (c Client) fetchConversationGeneratedAssetIDs(
	ctx context.Context,
	ec imageExecutionContext,
	conversationID string,
	excluded map[string]bool,
) ([]string, error) {
	base := c.baseURL()
	headers := c.webJSONHeaders(ec)

	detailURL := base + ConversationsPath + url.PathEscape(conversationID) + "?num_turns=10&include_has_versions=true"
	resp, err := c.Transport.Do(ctx, transport.Request{
		Method:        http.MethodGet,
		URL:           detailURL,
		Headers:       headers,
		Proxy:         ec.proxyURL,
		RequireProxy:  ec.requireProxy,
		SkipSSLVerify: ec.skipSSLVerify,
		Timeout:       ec.timeout,
	})
	if err != nil {
		return nil, classifyTransportError(ctx, media.StagePoll, err, conversationID, false, ec.now, ec.secrets...)
	}
	if resp.Status == http.StatusNotFound {
		// 回退尝试单数 /backend-api/conversation/{id}
		altURL := base + ConversationDetailPath + url.PathEscape(conversationID) + "?include_model_switcher_metadata=false"
		resp, err = c.Transport.Do(ctx, transport.Request{
			Method:        http.MethodGet,
			URL:           altURL,
			Headers:       headers,
			Proxy:         ec.proxyURL,
			RequireProxy:  ec.requireProxy,
			SkipSSLVerify: ec.skipSSLVerify,
			Timeout:       ec.timeout,
		})
		if err != nil {
			return nil, classifyTransportError(ctx, media.StagePoll, err, conversationID, false, ec.now, ec.secrets...)
		}
	}
	if resp.Status < 200 || resp.Status >= 300 {
		return nil, classifyStageHTTPError(media.StagePoll, resp.Status, resp.Headers, resp.Text(), conversationID, ec.now, ec.secrets...)
	}
	var detail map[string]any
	if err := resp.JSON(&detail); err != nil {
		return nil, nil
	}
	return extractGeneratedIDsFromConversationDetail(detail, excluded), nil
}

func extractGeneratedIDsFromConversationDetail(detail map[string]any, excluded map[string]bool) []string {
	var messages []map[string]any
	if rawList, ok := detail["messages"].([]any); ok {
		for _, item := range rawList {
			if m, ok := item.(map[string]any); ok {
				messages = append(messages, m)
			}
		}
	}
	if len(messages) == 0 {
		if mapping, ok := detail["mapping"].(map[string]any); ok {
			keys := make([]string, 0, len(mapping))
			for k := range mapping {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				node, _ := mapping[k].(map[string]any)
				if m, ok := node["message"].(map[string]any); ok {
					messages = append(messages, m)
				}
			}
		}
	}

	var out []string
	seen := make(map[string]bool)
	for _, m := range messages {
		author, _ := m["author"].(map[string]any)
		role := strings.ToLower(asString(author["role"]))
		if role == "user" {
			continue
		}
		meta, _ := m["metadata"].(map[string]any)
		name := asString(author["name"])
		if role != "tool" && !asBool(meta["image_gen_async"]) && !strings.HasPrefix(name, "t2uay3k") && name != "image_gen" {
			continue
		}
		content, _ := m["content"].(map[string]any)
		parts, _ := content["parts"].([]any)
		for _, rawPart := range parts {
			part, ok := rawPart.(map[string]any)
			if !ok || asString(part["content_type"]) != "image_asset_pointer" {
				continue
			}
			pointer := asString(part["asset_pointer"])
			id := strings.TrimPrefix(strings.TrimPrefix(pointer, "sediment://"), "file-service://")
			id = strings.TrimSpace(id)
			if id == "" || seen[id] || excluded[id] {
				continue
			}
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// downloadWebGeneratedAsset 解析下载链接并取回真实图片二进制字节（全程透传 Proxy 与 RequireProxy）。
// 同时支持两步元数据 JSON ({"download_url": "..."}) 与直接返回二进制图像，并兼容旧 /backend-api/files/{id}/download 路径。
func (c Client) downloadWebGeneratedAsset(
	ctx context.Context,
	ec imageExecutionContext,
	conversationID string,
	assetID string,
) ([]byte, string, string, error) {
	base := c.baseURL()
	query := "?download_intent=false&inline=true"
	if strings.TrimSpace(conversationID) != "" {
		query += "&conversation_id=" + url.QueryEscape(conversationID)
	}
	metaURL := base + FilesDownloadMetaPath + url.PathEscape(assetID) + query
	headers := map[string]string{
		"Authorization": "Bearer " + ec.token,
		"Accept":        "application/json, image/*;q=0.9, */*;q=0.8",
		"User-Agent":    firstNonEmpty(ec.fp.UserAgent, DefaultUserAgent),
		"Origin":        base,
		"Referer":       base + "/library",
	}
	if ec.workspaceID != "" {
		headers["ChatGPT-Account-ID"] = ec.workspaceID
	}

	resp, err := c.Transport.Download(ctx, transport.Request{
		Method:        http.MethodGet,
		URL:           metaURL,
		Headers:       headers,
		Proxy:         ec.proxyURL,
		RequireProxy:  ec.requireProxy,
		SkipSSLVerify: ec.skipSSLVerify,
		Timeout:       ec.timeout,
	})
	if err != nil {
		return nil, "", "", classifyTransportError(ctx, media.StageDownload, err, firstNonEmpty(conversationID, assetID), false, ec.now, ec.secrets...)
	}

	if resp.Status == http.StatusNotFound {
		legacyURL := base + FilesLegacyDownloadPath + url.PathEscape(assetID) + "/download"
		resp, err = c.Transport.Download(ctx, transport.Request{
			Method:        http.MethodGet,
			URL:           legacyURL,
			Headers:       headers,
			Proxy:         ec.proxyURL,
			RequireProxy:  ec.requireProxy,
			SkipSSLVerify: ec.skipSSLVerify,
			Timeout:       ec.timeout,
		})
		if err != nil {
			return nil, "", "", classifyTransportError(ctx, media.StageDownload, err, firstNonEmpty(conversationID, assetID), false, ec.now, ec.secrets...)
		}
	}

	if resp.Status < 200 || resp.Status >= 300 {
		return nil, "", "", classifyStageHTTPError(media.StageDownload, resp.Status, resp.Headers, resp.Text(), firstNonEmpty(conversationID, assetID), ec.now, ec.secrets...)
	}

	rawBytes := resp.Body
	// 检查响应是否为包含 download_url 的元数据 JSON
	if dlURL := extractDownloadURLFromJSON(rawBytes); dlURL != "" {
		resolvedURL := c.resolveRelativeURL(dlURL)
		dlHeaders := map[string]string{
			"User-Agent": firstNonEmpty(ec.fp.UserAgent, DefaultUserAgent),
			"Referer":    base + "/library",
		}
		if sameOriginBase(base, resolvedURL) {
			dlHeaders["Authorization"] = "Bearer " + ec.token
		}
		dlResp, dlErr := c.Transport.Download(ctx, transport.Request{
			Method:        http.MethodGet,
			URL:           resolvedURL,
			Headers:       dlHeaders,
			Proxy:         ec.proxyURL,
			RequireProxy:  ec.requireProxy,
			SkipSSLVerify: ec.skipSSLVerify,
			Timeout:       ec.timeout,
		})
		if dlErr != nil {
			return nil, "", "", classifyTransportError(ctx, media.StageDownload, dlErr, firstNonEmpty(conversationID, assetID), false, ec.now, ec.secrets...)
		}
		if dlResp.Status < 200 || dlResp.Status >= 300 {
			return nil, "", "", classifyStageHTTPError(media.StageDownload, dlResp.Status, dlResp.Headers, dlResp.Text(), firstNonEmpty(conversationID, assetID), ec.now, ec.secrets...)
		}
		rawBytes = dlResp.Body
	}

	valid, valErr := media.ValidateImageBytes(
		rawBytes,
		media.DefaultMaxOutputSingleImageBytes,
		media.DefaultMaxImageDimension,
		media.DefaultMaxImagePixels,
	)
	if valErr != nil {
		return nil, "", "", &media.ProviderError{
			FeedbackKind: policy.FeedbackNetworkTemporary,
			Stage:        media.StageDownload,
			StatusCode:   http.StatusBadGateway,
			Code:         media.ErrCodeUpstreamError,
			Message:      "upstream file download returned invalid image payload: " + valErr.Error(),
			UpstreamID:   firstNonEmpty(conversationID, assetID),
		}
	}
	return valid.Bytes, valid.MIMEType, strings.TrimPrefix(valid.Ext, "."), nil
}

func extractDownloadURLFromJSON(body []byte) string {
	trimmed := strings.TrimSpace(string(body))
	if !strings.HasPrefix(trimmed, "{") {
		return ""
	}
	var meta map[string]any
	if json.Unmarshal([]byte(trimmed), &meta) != nil {
		return ""
	}
	return strings.TrimSpace(asString(meta["download_url"]))
}

func (c Client) webJSONHeaders(ec imageExecutionContext) map[string]string {
	base := c.baseURL()
	h := map[string]string{
		"Authorization": "Bearer " + ec.token,
		"Accept":        "application/json",
		"Content-Type":  "application/json",
		"User-Agent":    firstNonEmpty(ec.fp.UserAgent, DefaultUserAgent),
		"Origin":        base,
		"Referer":       base + "/",
	}
	if ec.fp.DeviceID != "" {
		h["OAI-Device-Id"] = ec.fp.DeviceID
	}
	if ec.fp.SessionID != "" {
		h["OAI-Session-Id"] = ec.fp.SessionID
	}
	if ec.workspaceID != "" {
		h["ChatGPT-Account-ID"] = ec.workspaceID
	}
	return h
}

func (c Client) resolveRelativeURL(rawURL string) string {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, "http://") || strings.HasPrefix(trimmed, "https://") {
		return trimmed
	}
	base := c.baseURL()
	if strings.HasPrefix(trimmed, "/") {
		return base + trimmed
	}
	return base + "/" + trimmed
}

func sameOriginBase(baseURL, targetURL string) bool {
	u1, err1 := url.Parse(baseURL)
	u2, err2 := url.Parse(targetURL)
	if err1 != nil || err2 != nil || u1 == nil || u2 == nil {
		return false
	}
	return strings.EqualFold(u1.Scheme, u2.Scheme) && strings.EqualFold(u1.Host, u2.Host)
}

// ============================================================================
// Codex 线路实现（/backend-api/codex/responses 流式 image_generation 工具调用）
// ============================================================================

func (c Client) executeCodexImage(
	ctx context.Context,
	ec imageExecutionContext,
) ([]channels.GeneratedImage, string, string, error) {
	outputs := make([]channels.GeneratedImage, 0, ec.n)
	var firstExt string
	var primaryUpstreamID string

	for len(outputs) < ec.n {
		batch, respID, batchExt, err := c.runCodexImageResponseTurn(ctx, ec, ec.n-len(outputs))
		if respID != "" && primaryUpstreamID == "" {
			primaryUpstreamID = respID
		}
		if err != nil {
			var dlAuthErr *AssetDownloadAuthError
			if errors.As(err, &dlAuthErr) && dlAuthErr != nil {
				dlAuthErr.Accepted = true
				if len(outputs) > 0 {
					dlAuthErr.PartialOutputs = append(append([]channels.GeneratedImage(nil), outputs...), dlAuthErr.PartialOutputs...)
				}
				if dlAuthErr.FirstExt == "" {
					dlAuthErr.FirstExt = firstExt
				}
				dlAuthErr.ExpectedTotal = ec.n
				if dlAuthErr.UpstreamID == "" {
					dlAuthErr.UpstreamID = primaryUpstreamID
				}
				return nil, firstNonEmpty(primaryUpstreamID, dlAuthErr.UpstreamID), "", dlAuthErr
			}
			if len(outputs) > 0 {
				err = promoteAcceptedExecutionError(err, primaryUpstreamID)
			}
			return nil, primaryUpstreamID, "", err
		}
		if firstExt == "" {
			firstExt = batchExt
		}
		outputs = append(outputs, batch...)
	}
	if len(outputs) != ec.n {
		return nil, primaryUpstreamID, "", &media.ProviderError{
			FeedbackKind:        policy.FeedbackNetworkTemporary,
			Stage:               media.StageSubmit,
			StatusCode:          http.StatusBadGateway,
			Code:                media.ErrCodeVerificationPending,
			Message:             fmt.Sprintf("codex output image count mismatch: got %d, expected %d", len(outputs), ec.n),
			Accepted:            true,
			UncertainAcceptance: true,
			UpstreamID:          primaryUpstreamID,
			Err:                 media.ErrUncertainUpstreamAcceptance,
		}
	}
	return outputs, primaryUpstreamID, firstExt, nil
}

func (c Client) runCodexImageResponseTurn(
	ctx context.Context,
	ec imageExecutionContext,
	maxNeeded int,
) ([]channels.GeneratedImage, string, string, error) {
	base := c.baseURL()
	codexModel := c.effectiveCodexModel()
	toolModel := c.effectiveCodexImageModel()
	action := "generate"
	if len(ec.images) > 0 {
		action = "edit"
	}
	size := firstNonEmpty(ec.size, "1024x1024")
	quality := firstNonEmpty(ec.quality, "auto")

	content := make([]map[string]any, 0, len(ec.images)+1)
	content = append(content, map[string]any{
		"type": "input_text",
		"text": ec.prompt,
	})
	for _, img := range ec.images {
		dataURI := "data:" + img.ContentType + ";base64," + base64.StdEncoding.EncodeToString(img.Bytes)
		content = append(content, map[string]any{
			"type":      "input_image",
			"image_url": dataURI,
		})
	}

	payload := map[string]any{
		"model":        codexModel,
		"instructions": "Use the image_generation tool to create the requested image and return the generated image result.",
		"store":        false,
		"input": []map[string]any{
			{
				"role":    "user",
				"content": content,
			},
		},
		"tools": []map[string]any{
			{
				"type":          "image_generation",
				"model":         toolModel,
				"action":        action,
				"size":          size,
				"quality":       quality,
				"output_format": "png",
			},
		},
		"tool_choice":         map[string]string{"type": "image_generation"},
		"parallel_tool_calls": false,
		"stream":              true,
	}

	headers := map[string]string{
		"Authorization": "Bearer " + ec.token,
		"Content-Type":  "application/json",
		"Accept":        "text/event-stream",
		"OpenAI-Beta":   "responses=experimental",
		"originator":    "codex_cli_rs",
		"session_id":    firstNonEmpty(ec.fp.SessionID, newUUID()),
		"User-Agent":    CodexUserAgent,
	}
	if ec.workspaceID != "" {
		headers["ChatGPT-Account-ID"] = ec.workspaceID
	}

	emitImageSubStage(ec.onSubStage, observability.SubStageSubmit, observability.StageStatusStarted, "")
	stream, err := c.Transport.Stream(ctx, transport.Request{
		Method:        http.MethodPost,
		URL:           base + CodexResponsesPath,
		Headers:       headers,
		Body:          transport.JSONBody(payload),
		Proxy:         ec.proxyURL,
		RequireProxy:  ec.requireProxy,
		SkipSSLVerify: ec.skipSSLVerify,
		Timeout:       c.effectiveCodexTimeout(),
		Stream:        true,
	})
	if err != nil {
		emitImageSubStage(ec.onSubStage, observability.SubStageSubmit, observability.StageStatusFailed, "")
		return nil, "", "", classifyTransportError(ctx, media.StageSubmit, err, "", true, ec.now, ec.secrets...)
	}
	emitImageSubStage(ec.onSubStage, observability.SubStageSubmit, observability.StageStatusOK, "")
	defer stream.Close()

	var (
		responseID        string
		terminal          bool
		collected         []channels.GeneratedImage
		seenItemIDs       = make(map[string]bool)
		doneUnnamedImgIdx int
		firstExt          string
		assistantText     strings.Builder
	)

	collectItem := func(item map[string]any, unnamedImgIdx *int) error {
		if item == nil {
			return nil
		}
		kind := strings.ToLower(asString(item["type"]))
		if kind != "image_generation_call" && kind != "image_generation" {
			return nil
		}
		itemID := strings.TrimSpace(asString(item["id"]))
		dedupKey := ""
		if itemID != "" {
			dedupKey = "id:" + itemID
		} else if unnamedImgIdx != nil {
			dedupKey = fmt.Sprintf("img_ord:%d", *unnamedImgIdx)
			*unnamedImgIdx++
		}
		if dedupKey != "" && seenItemIDs[dedupKey] {
			return nil
		}

		rawBytes, dlURL, dlErr := c.extractOrDownloadCodexItemBytes(ctx, ec, item, responseID)
		if dlErr != nil {
			effID := firstNonEmpty(responseID, itemID)
			if isHTTPUnauthorizedError(dlErr) && strings.TrimSpace(dlURL) != "" {
				return &AssetDownloadAuthError{
					LineID:         LineCodex,
					CanonicalModel: ec.canonicalModel,
					Operation:      ec.operation,
					UpstreamID:     effID,
					Accepted:       true,
					PartialOutputs: append([]channels.GeneratedImage(nil), collected...),
					FirstExt:       firstExt,
					PendingAssets: []RecoverableAsset{
						{
							AssetID:       itemID,
							DownloadURL:   dlURL,
							RevisedPrompt: strings.TrimSpace(asString(item["revised_prompt"])),
						},
					},
					ExpectedTotal: maxNeeded,
					Cause:         dlErr,
				}
			}
			return promoteAcceptedExecutionError(dlErr, effID)
		}
		if len(rawBytes) == 0 {
			return nil
		}
		valid, valErr := media.ValidateImageBytes(
			rawBytes,
			media.DefaultMaxOutputSingleImageBytes,
			media.DefaultMaxImageDimension,
			media.DefaultMaxImagePixels,
		)
		if valErr != nil {
			return &media.ProviderError{
				FeedbackKind:        policy.FeedbackNetworkTemporary,
				Stage:               media.StageDownload,
				StatusCode:          http.StatusBadGateway,
				Code:                media.ErrCodeVerificationPending,
				Message:             "codex image payload failed validation: " + valErr.Error(),
				Accepted:            true,
				UncertainAcceptance: true,
				UpstreamID:          firstNonEmpty(responseID, itemID),
				Err:                 fmt.Errorf("%w: %w", media.ErrUncertainUpstreamAcceptance, valErr),
			}
		}
		if dedupKey != "" {
			seenItemIDs[dedupKey] = true
		}
		if firstExt == "" {
			firstExt = strings.TrimPrefix(valid.Ext, ".")
		}
		if responseID == "" && itemID != "" {
			responseID = itemID
		}
		collected = append(collected, channels.GeneratedImage{
			Bytes:         valid.Bytes,
			ContentType:   valid.MIMEType,
			RevisedPrompt: strings.TrimSpace(asString(item["revised_prompt"])),
		})
		return nil
	}

	streamClosed := false
	finishStream := func(status, reason string) {
		if !streamClosed {
			streamClosed = true
			emitImageSubStage(ec.onSubStage, observability.SubStageStream, status, reason)
		}
	}
	emitImageSubStage(ec.onSubStage, observability.SubStageStream, observability.StageStatusStarted, "")
	defer func() {
		if !streamClosed {
			finishStream(observability.StageStatusFailed, "")
		}
	}()

	for {
		chunk, recvErr := stream.Recv(ctx)
		if recvErr != nil {
			if errorsIsEOF(recvErr) {
				break
			}
			if len(collected) > 0 && terminal {
				break
			}
			finishStream(observability.StageStatusFailed, "")
			return nil, responseID, "", classifyTransportError(ctx, media.StageSubmit, recvErr, responseID, true, ec.now, ec.secrets...)
		}
		trimmed := strings.TrimSpace(chunk)
		if trimmed == "" {
			continue
		}
		if trimmed == "[DONE]" {
			terminal = true
			break
		}
		var event map[string]any
		if json.Unmarshal([]byte(trimmed), &event) != nil {
			continue
		}
		if respObj, ok := event["response"].(map[string]any); ok {
			if id := strings.TrimSpace(asString(respObj["id"])); id != "" && responseID == "" {
				responseID = id
			}
		}
		if id := strings.TrimSpace(asString(event["response_id"])); id != "" && responseID == "" {
			responseID = id
		}

		// 检查 Codex 结构化错误事件
		eventType := strings.TrimSpace(asString(event["type"]))
		promoteIfAccepted := func(err error) error {
			if len(collected) > 0 || (eventType == "response.incomplete" && responseID != "") {
				return promoteAcceptedExecutionError(err, responseID)
			}
			return err
		}
		if errObj, ok := event["error"].(map[string]any); ok && len(errObj) > 0 {
			finishStream(observability.StageStatusFailed, "")
			code, msg, resetsAt, resetsIn := extractCodexErrorFields(errObj)
			return nil, responseID, "", promoteIfAccepted(classifyCodexStreamError(code, msg, resetsAt, resetsIn, responseID, ec.now, ec.secrets...))
		}
		if strings.Contains(strings.ToLower(eventType), "error") {
			finishStream(observability.StageStatusFailed, "")
			code, msg, resetsAt, resetsIn := extractCodexErrorFields(event)
			return nil, responseID, "", promoteIfAccepted(classifyCodexStreamError(code, msg, resetsAt, resetsIn, responseID, ec.now, ec.secrets...))
		}

		switch eventType {
		case "response.failed", "response.incomplete":
			finishStream(observability.StageStatusFailed, "")
			target := event
			if respObj, ok := event["response"].(map[string]any); ok {
				if errObj, ok := respObj["error"].(map[string]any); ok && len(errObj) > 0 {
					target = errObj
				} else if details, ok := respObj["incomplete_details"].(map[string]any); ok && len(details) > 0 {
					target = details
				}
			}
			code, msg, resetsAt, resetsIn := extractCodexErrorFields(target)
			return nil, responseID, "", promoteIfAccepted(classifyCodexStreamError(code, msg, resetsAt, resetsIn, responseID, ec.now, ec.secrets...))

		case "response.output_text.delta":
			assistantText.WriteString(asString(event["delta"]))

		case "response.output_item.done":
			if item, ok := event["item"].(map[string]any); ok {
				if err := collectItem(item, &doneUnnamedImgIdx); err != nil {
					finishStream(observability.StageStatusFailed, "")
					return nil, responseID, "", err
				}
			}

		case "response.completed":
			terminal = true
			if respObj, ok := event["response"].(map[string]any); ok {
				if outputList, ok := respObj["output"].([]any); ok {
					completedUnnamedImgIdx := 0
					for _, raw := range outputList {
						item, _ := raw.(map[string]any)
						if item == nil {
							continue
						}
						if asString(item["type"]) == "message" {
							extractCodexMessageText(item, &assistantText)
						}
						if err := collectItem(item, &completedUnnamedImgIdx); err != nil {
							finishStream(observability.StageStatusFailed, "")
							return nil, responseID, "", err
						}
					}
				}
			}
		}
	}

	if !terminal && len(collected) < maxNeeded {
		finishStream(observability.StageStatusFailed, "premature_eof")
		return nil, responseID, "", &media.ProviderError{
			FeedbackKind:        policy.FeedbackNetworkTemporary,
			Stage:               media.StageSubmit,
			StatusCode:          http.StatusBadGateway,
			Code:                media.ErrCodeVerificationPending,
			Message:             "codex SSE stream closed before terminal event",
			Accepted:            true,
			UncertainAcceptance: true,
			UpstreamID:          responseID,
			Err:                 media.ErrUncertainUpstreamAcceptance,
		}
	}
	finishStream(observability.StageStatusOK, "")
	if len(collected) == 0 {
		return nil, responseID, "", classifyAssistantNoImage(assistantText.String(), false, "", responseID, ec.now, ec.secrets...)
	}
	return collected, responseID, firstExt, nil
}

func (c Client) extractOrDownloadCodexItemBytes(
	ctx context.Context,
	ec imageExecutionContext,
	item map[string]any,
	responseID string,
) ([]byte, string, error) {
	if b64 := strings.TrimSpace(asString(item["result"])); b64 != "" {
		if idx := strings.Index(b64, ";base64,"); idx >= 0 && strings.HasPrefix(b64, "data:") {
			b64 = b64[idx+len(";base64,"):]
		}
		decoded, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			return nil, "", &media.ProviderError{
				FeedbackKind:        policy.FeedbackNetworkTemporary,
				Stage:               media.StageDownload,
				StatusCode:          http.StatusBadGateway,
				Code:                media.ErrCodeVerificationPending,
				Message:             "codex image_generation_call returned invalid base64 result",
				Accepted:            true,
				UncertainAcceptance: true,
				UpstreamID:          responseID,
				Err:                 fmt.Errorf("%w: %w", media.ErrUncertainUpstreamAcceptance, err),
			}
		}
		return decoded, "", nil
	}

	dlURL := firstNonEmpty(asString(item["download_url"]), asString(item["image_url"]), asString(item["url"]))
	if dlURL == "" {
		return nil, "", nil
	}
	resolvedURL := c.resolveRelativeURL(dlURL)
	emitImageSubStage(ec.onSubStage, observability.SubStageDownload, observability.StageStatusStarted, "")
	body, err := c.downloadCodexAssetURL(ctx, ec, resolvedURL, responseID)
	if err != nil {
		emitImageSubStage(ec.onSubStage, observability.SubStageDownload, observability.StageStatusFailed, "")
	} else {
		emitImageSubStage(ec.onSubStage, observability.SubStageDownload, observability.StageStatusOK, "")
	}
	return body, resolvedURL, err
}

func (c Client) downloadCodexAssetURL(
	ctx context.Context,
	ec imageExecutionContext,
	resolvedURL string,
	responseID string,
) ([]byte, error) {
	headers := map[string]string{
		"User-Agent": CodexUserAgent,
	}
	if sameOriginBase(c.baseURL(), resolvedURL) {
		headers["Authorization"] = "Bearer " + ec.token
	}
	resp, err := c.Transport.Download(ctx, transport.Request{
		Method:        http.MethodGet,
		URL:           resolvedURL,
		Headers:       headers,
		Proxy:         ec.proxyURL,
		RequireProxy:  ec.requireProxy,
		SkipSSLVerify: ec.skipSSLVerify,
		Timeout:       ec.timeout,
	})
	if err != nil {
		return nil, classifyTransportError(ctx, media.StageDownload, err, responseID, false, ec.now, ec.secrets...)
	}
	if resp.Status < 200 || resp.Status >= 300 {
		return nil, classifyStageHTTPError(media.StageDownload, resp.Status, resp.Headers, resp.Text(), responseID, ec.now, ec.secrets...)
	}
	return resp.Body, nil
}

func extractCodexErrorFields(obj map[string]any) (code string, message string, resetsAt int64, resetsIn int) {
	if obj == nil {
		return "", "unknown codex error", 0, 0
	}
	if nested, ok := obj["error"].(map[string]any); ok && len(nested) > 0 {
		obj = nested
	}
	code = firstNonEmpty(asString(obj["code"]), asString(obj["reason"]), asString(obj["type"]))
	message = firstNonEmpty(asString(obj["message"]), asString(obj["detail"]), asString(obj["reason"]), code)
	if v, ok := asInt64(obj["resets_at"]); ok {
		resetsAt = v
	}
	if v, ok := asInt64(obj["resets_in_seconds"]); ok && v > 0 {
		resetsIn = int(v)
	} else if v, ok := asInt64(obj["clears_in"]); ok && v > 0 {
		resetsIn = int(v)
	}
	return code, message, resetsAt, resetsIn
}

func extractCodexMessageText(item map[string]any, dst *strings.Builder) {
	content, ok := item["content"].([]any)
	if !ok {
		return
	}
	for _, raw := range content {
		part, _ := raw.(map[string]any)
		if part == nil {
			continue
		}
		if text := asString(part["text"]); text != "" {
			dst.WriteString(text)
		}
	}
}
