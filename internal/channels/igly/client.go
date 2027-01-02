package igly

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/policy"
	"github.com/jiujiu532/jovemage/internal/transport"
)

// Client 封装 igly.ai 纯 Go 标准库 tRPC 客户端（生图提交、异步队列轮询、图片下载与积分余额查询）。
type Client struct {
	Transport   transport.Transport
	BaseURL     string
	Timeout     time.Duration
	PollEvery   time.Duration
	PollTimeout time.Duration
	Now         func() time.Time
}

type generateNode struct {
	ID          string
	JobID       string
	RawJobID    string
	RawID       string
	Status      string
	ImageURL    string
	FailureMsg  string
	FailureCode string
	CreditsUsed int
	NewBalance  *int
}

type balanceResponse struct {
	Credits    int
	FoundField bool
	HTTPStatus int
	Headers    map[string]string
	RawBody    string
	TRPCMsg    string
	TRPCCode   string
}

func (c Client) transport() transport.Transport {
	if c.Transport != nil {
		return c.Transport
	}
	return sharedDefaultTransport()
}

func (c Client) clockNow() time.Time {
	if c.Now != nil {
		return c.Now().UTC()
	}
	return time.Now().UTC()
}

// Generate 调用同步生图接口 imageGeneration.generate（用于 flash / pro 系列模型）。
func (c Client) Generate(ctx context.Context, auth AuthMaterial, payload map[string]any, egress EgressConfig) (generateNode, error) {
	raw, err := c.trpcPost(
		ctx,
		media.StageSubmit,
		"imageGeneration.generate",
		payload,
		auth,
		egress,
		firstDuration(c.Timeout, DefaultGenerateTime),
	)
	if err != nil {
		return generateNode{}, err
	}
	return parseGenerateNode(raw), nil
}

// StartQueued 提交异步排队生图任务 imageGeneration.startQueued（用于 gpt-image-2.5 / seedream 系列模型）。
func (c Client) StartQueued(ctx context.Context, auth AuthMaterial, payload map[string]any, egress EgressConfig) (generateNode, error) {
	raw, err := c.trpcPost(
		ctx,
		media.StageSubmit,
		"imageGeneration.startQueued",
		payload,
		auth,
		egress,
		firstDuration(c.Timeout, DefaultGenerateTime),
	)
	if err != nil {
		return generateNode{}, err
	}
	return parseGenerateNode(raw), nil
}

// GetQueuedStatus 查询单次异步排队生图任务状态 imageGeneration.getQueuedStatus。
func (c Client) GetQueuedStatus(ctx context.Context, auth AuthMaterial, jobID string, egress EgressConfig) (generateNode, error) {
	raw, err := c.trpcGet(
		ctx,
		media.StagePoll,
		"imageGeneration.getQueuedStatus",
		map[string]any{"jobId": jobID},
		auth,
		egress,
		jobID,
	)
	if err != nil {
		return generateNode{}, err
	}
	return parseGenerateNode(raw), nil
}

// WaitQueued 按配置的轮询间隔与超时等待异步排队任务到达终态。
// 轮询期间若收到上游限流、人机验证、明确拒绝或网络错误，立即停止并原样回传，不盲目重打上游。
func (c Client) WaitQueued(ctx context.Context, auth AuthMaterial, jobID string, egress EgressConfig) (generateNode, error) {
	return c.waitQueuedWithSubStage(ctx, auth, jobID, egress, nil)
}

func (c Client) waitQueuedWithSubStage(ctx context.Context, auth AuthMaterial, jobID string, egress EgressConfig, onSubStage channels.SubStageSink) (generateNode, error) {
	interval := c.PollEvery
	if interval <= 0 {
		interval = DefaultPollInterval
	}
	timeout := c.PollTimeout
	if timeout <= 0 {
		timeout = DefaultPollTimeout
	}

	deadline := c.clockNow().Add(timeout)
	var last generateNode

	for {
		if err := ctx.Err(); err != nil {
			return last, classifyTransportError(media.StagePoll, "imageGeneration.getQueuedStatus", err, jobID, c.clockNow(), mergeSecrets(auth.Secrets, egress.Secrets))
		}
		emitIglySubStage(onSubStage, observability.SubStagePoll, observability.StageStatusStarted, "")
		node, err := c.GetQueuedStatus(ctx, auth, jobID, egress)
		if err != nil {
			emitIglySubStage(onSubStage, observability.SubStagePoll, observability.StageStatusFailed, "")
			return last, err
		}
		emitIglySubStage(onSubStage, observability.SubStagePoll, observability.StageStatusOK, "")
		if node.JobID == "" {
			node.JobID = jobID
		}
		last = node

		if isTerminalStatus(node.Status) || (node.Status == "" && strings.TrimSpace(node.ImageURL) != "") {
			return node, nil
		}

		if !c.clockNow().Before(deadline) {
			return last, &media.ProviderError{
				FeedbackKind:        policy.FeedbackNetworkTemporary,
				Stage:               media.StagePoll,
				StatusCode:          http.StatusGatewayTimeout,
				Code:                media.ErrCodeVerificationPending,
				Message:             fmt.Sprintf("igly poll timeout after %s (last status=%s)", timeout, sanitizeText(node.Status, auth.Secrets...)),
				UncertainAcceptance: strings.TrimSpace(jobID) != "",
				UpstreamID:          jobID,
				Err:                 media.ErrUncertainUpstreamAcceptance,
			}
		}

		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return last, classifyTransportError(media.StagePoll, "imageGeneration.getQueuedStatus", ctx.Err(), jobID, c.clockNow(), mergeSecrets(auth.Secrets, egress.Secrets))
		case <-timer.C:
		}
	}
}

// FetchImage 下载生成的图片并严格校验其为真实合法的 PNG/JPEG/GIF/WEBP 图像字节。
func (c Client) FetchImage(
	ctx context.Context,
	rawImageURL string,
	auth AuthMaterial,
	egress EgressConfig,
	upstreamID string,
) (verifiedImage, string, error) {
	secrets := mergeSecrets(auth.Secrets, egress.Secrets)
	resolvedURL := resolveDownloadURL(c.BaseURL, rawImageURL)
	if resolvedURL == "" {
		return verifiedImage{}, "", &media.ProviderError{
			FeedbackKind: policy.FeedbackNetworkTemporary,
			Stage:        media.StageDownload,
			StatusCode:   http.StatusBadGateway,
			Code:         media.ErrCodeUpstreamError,
			Message:      "igly task completed without valid image URL",
			UpstreamID:   upstreamID,
		}
	}

	headers := BrowserHeaders(c.BaseURL)
	headers["Accept"] = "image/avif,image/webp,image/apng,image/svg+xml,image/*,*/*;q=0.8"

	resp, err := c.transport().Download(ctx, transport.Request{
		Method:        http.MethodGet,
		URL:           resolvedURL,
		Headers:       headers,
		Proxy:         egress.Proxy,
		RequireProxy:  egress.RequireProxy,
		SkipSSLVerify: egress.SkipSSLVerify,
		Timeout:       firstDuration(c.Timeout, DefaultRequestTimeout),
	})
	if err != nil {
		return verifiedImage{}, resolvedURL, classifyTransportError(media.StageDownload, "downloadImage", err, upstreamID, c.clockNow(), secrets)
	}

	if resp.Status < 200 || resp.Status >= 300 {
		return verifiedImage{}, resolvedURL, classifyUpstreamFailure(
			media.StageDownload,
			"downloadImage",
			resp.Status,
			resp.Headers,
			resp.Text(),
			"",
			upstreamID,
			c.clockNow(),
			secrets,
		)
	}

	verified, verifyErr := verifyImageBytes(resp.Body)
	if verifyErr != nil {
		return verifiedImage{}, resolvedURL, &media.ProviderError{
			FeedbackKind: policy.FeedbackNetworkTemporary,
			Stage:        media.StageDownload,
			StatusCode:   http.StatusBadGateway,
			Headers:      sanitizeDiagnosticHeaders(resp.Headers),
			Code:         media.ErrCodeInvalidImage,
			Message:      fmt.Sprintf("igly downloadImage invalid payload: %s", sanitizeText(verifyErr.Error(), secrets...)),
			UpstreamID:   upstreamID,
		}
	}
	return verified, resolvedURL, nil
}

// QueryBalance 请求上游 credits.getBalance 接口，返回原始响应分类结构供 QuotaProbe 与 GetBalance 精确判定。
func (c Client) QueryBalance(ctx context.Context, auth AuthMaterial, egress EgressConfig) (balanceResponse, error) {
	secrets := mergeSecrets(auth.Secrets, egress.Secrets)
	inner, err := json.Marshal(map[string]any{"0": map[string]any{"json": map[string]any{}}})
	if err != nil {
		return balanceResponse{}, errors.New("igly encode credits.getBalance input failed")
	}
	q := url.Values{}
	q.Set("batch", "1")
	q.Set("input", string(inner))

	resp, err := c.transport().Do(ctx, transport.Request{
		Method:        http.MethodGet,
		URL:           NormalizeBaseURL(c.BaseURL) + "/api/trpc/credits.getBalance?" + q.Encode(),
		Headers:       AuthHeaders(auth.Cookie, c.BaseURL, ""),
		Proxy:         egress.Proxy,
		RequireProxy:  egress.RequireProxy,
		SkipSSLVerify: egress.SkipSSLVerify,
		Timeout:       firstDuration(c.Timeout, DefaultRequestTimeout),
	})
	if err != nil {
		return balanceResponse{}, wrapSanitizedTransportError("igly credits.getBalance transport error", err, secrets)
	}

	out := balanceResponse{
		HTTPStatus: resp.Status,
		Headers:    resp.Headers,
		RawBody:    resp.Text(),
	}

	node, ok := decodeJSONUseNumber(out.RawBody)
	if ok {
		out.TRPCMsg, out.TRPCCode = trpcError(node)
	}

	if resp.Status < 200 || resp.Status >= 300 || out.TRPCMsg != "" || out.TRPCCode != "" {
		return out, nil
	}
	if !ok {
		return out, errors.New("igly credits.getBalance returned non-JSON response")
	}

	data := extractTRPCDataOrSelf(node)
	credits, found := parseBalanceStrict(data)
	out.Credits = credits
	out.FoundField = found
	return out, nil
}

// GetBalance 查询账号当前可用积分余额；网络失败、鉴权失败或返回 JSON 缺失余额字段均返回明确错误。
func (c Client) GetBalance(ctx context.Context, auth AuthMaterial, egress EgressConfig) (int, error) {
	secrets := mergeSecrets(auth.Secrets, egress.Secrets)
	res, err := c.QueryBalance(ctx, auth, egress)
	if err != nil {
		return 0, err
	}
	if res.HTTPStatus < 200 || res.HTTPStatus >= 300 || res.TRPCMsg != "" || res.TRPCCode != "" {
		rawMsg := firstNonEmpty(res.TRPCMsg, res.RawBody)
		return 0, classifyUpstreamFailure(
			media.StageConnect,
			"credits.getBalance",
			res.HTTPStatus,
			res.Headers,
			rawMsg,
			res.TRPCCode,
			"",
			c.clockNow(),
			secrets,
		)
	}
	if !res.FoundField {
		return 0, errors.New("igly credits.getBalance response missing numeric balance field")
	}
	return res.Credits, nil
}

func (c Client) trpcPost(
	ctx context.Context,
	stage media.ProviderStage,
	procedure string,
	payload map[string]any,
	auth AuthMaterial,
	egress EgressConfig,
	timeout time.Duration,
) (any, error) {
	secrets := mergeSecrets(auth.Secrets, egress.Secrets)
	if payload == nil {
		payload = map[string]any{}
	}
	body, err := json.Marshal(map[string]any{"0": map[string]any{"json": payload}})
	if err != nil {
		return nil, &media.ProviderError{
			FeedbackKind: policy.FeedbackExplicitReject,
			Stage:        media.StageConnect,
			StatusCode:   http.StatusBadRequest,
			Code:         media.ErrCodeInvalidRequest,
			Message:      "igly failed to encode tRPC request payload",
		}
	}

	resp, err := c.transport().Do(ctx, transport.Request{
		Method:        http.MethodPost,
		URL:           NormalizeBaseURL(c.BaseURL) + "/api/trpc/" + procedure + "?batch=1",
		Headers:       AuthHeaders(auth.Cookie, c.BaseURL, "application/json"),
		Body:          body,
		Proxy:         egress.Proxy,
		RequireProxy:  egress.RequireProxy,
		SkipSSLVerify: egress.SkipSSLVerify,
		Timeout:       timeout,
	})
	if err != nil {
		return nil, classifyTransportError(stage, procedure, err, "", c.clockNow(), secrets)
	}
	return c.parseTRPCResponse(stage, procedure, resp, "", secrets)
}

func (c Client) trpcGet(
	ctx context.Context,
	stage media.ProviderStage,
	procedure string,
	payload map[string]any,
	auth AuthMaterial,
	egress EgressConfig,
	upstreamID string,
) (any, error) {
	secrets := mergeSecrets(auth.Secrets, egress.Secrets)
	if payload == nil {
		payload = map[string]any{}
	}
	inner, err := json.Marshal(map[string]any{"0": map[string]any{"json": payload}})
	if err != nil {
		return nil, &media.ProviderError{
			FeedbackKind: policy.FeedbackExplicitReject,
			Stage:        stage,
			StatusCode:   http.StatusBadRequest,
			Code:         media.ErrCodeInvalidRequest,
			Message:      "igly failed to encode tRPC query input",
			UpstreamID:   upstreamID,
		}
	}
	q := url.Values{}
	q.Set("batch", "1")
	q.Set("input", string(inner))

	resp, err := c.transport().Do(ctx, transport.Request{
		Method:        http.MethodGet,
		URL:           NormalizeBaseURL(c.BaseURL) + "/api/trpc/" + procedure + "?" + q.Encode(),
		Headers:       AuthHeaders(auth.Cookie, c.BaseURL, ""),
		Proxy:         egress.Proxy,
		RequireProxy:  egress.RequireProxy,
		SkipSSLVerify: egress.SkipSSLVerify,
		Timeout:       firstDuration(c.Timeout, DefaultRequestTimeout),
	})
	if err != nil {
		return nil, classifyTransportError(stage, procedure, err, upstreamID, c.clockNow(), secrets)
	}
	return c.parseTRPCResponse(stage, procedure, resp, upstreamID, secrets)
}

func (c Client) parseTRPCResponse(
	stage media.ProviderStage,
	procedure string,
	resp transport.Response,
	upstreamID string,
	secrets []string,
) (any, error) {
	rawText := resp.Text()
	now := c.clockNow()

	if resp.Status < 200 || resp.Status >= 300 {
		if node, ok := decodeJSONUseNumber(rawText); ok {
			if msg, code := trpcError(node); msg != "" || code != "" {
				return nil, classifyUpstreamFailure(stage, procedure, resp.Status, resp.Headers, msg, code, upstreamID, now, secrets)
			}
		}
		return nil, classifyUpstreamFailure(stage, procedure, resp.Status, resp.Headers, rawText, "", upstreamID, now, secrets)
	}

	node, ok := decodeJSONUseNumber(rawText)
	if !ok {
		// HTTP 200 但返回 HTML 挑战页或非 JSON 文本：先检查是否为 CF/人机验证，否则归为无效上游响应（502）。
		lowerRaw := strings.ToLower(rawText)
		cfMitigated := strings.ToLower(transport.HeaderGet(resp.Headers, "cf-mitigated"))
		if isVerificationChallenge(cfMitigated, lowerRaw) {
			return nil, classifyUpstreamFailure(stage, procedure, http.StatusForbidden, resp.Headers, rawText, "verification_required", upstreamID, now, secrets)
		}
		return nil, &media.ProviderError{
			FeedbackKind: policy.FeedbackNetworkTemporary,
			Stage:        stage,
			StatusCode:   http.StatusBadGateway,
			Headers:      sanitizeDiagnosticHeaders(resp.Headers),
			Code:         media.ErrCodeUpstreamError,
			Message:      fmt.Sprintf("igly %s returned invalid non-JSON response: %s", procedure, sanitizeText(rawText, secrets...)),
			UpstreamID:   upstreamID,
		}
	}

	if msg, code := trpcError(node); msg != "" || code != "" {
		httpStatus := trpcCodeToHTTPStatus(code, resp.Status)
		return nil, classifyUpstreamFailure(stage, procedure, httpStatus, resp.Headers, msg, code, upstreamID, now, secrets)
	}

	if data, found := extractTRPCData(node); found {
		return data, nil
	}
	return node, nil
}

func trpcCodeToHTTPStatus(code string, fallback int) int {
	switch strings.ToUpper(strings.TrimSpace(code)) {
	case "UNAUTHORIZED":
		return http.StatusUnauthorized
	case "FORBIDDEN":
		return http.StatusForbidden
	case "TOO_MANY_REQUESTS":
		return http.StatusTooManyRequests
	case "PAYMENT_REQUIRED":
		return http.StatusPaymentRequired
	case "BAD_REQUEST", "PARSE_ERROR", "UNPROCESSABLE_CONTENT":
		return http.StatusBadRequest
	case "TIMEOUT":
		return http.StatusGatewayTimeout
	case "INTERNAL_SERVER_ERROR":
		return http.StatusInternalServerError
	default:
		if fallback >= 400 {
			return fallback
		}
		return 0
	}
}

func decodeJSONUseNumber(raw string) (any, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader([]byte(trimmed)))
	dec.UseNumber()
	var data any
	if err := dec.Decode(&data); err != nil {
		return nil, false
	}
	return data, true
}

func extractTRPCData(node any) (any, bool) {
	first := firstBatch(node)
	if first == nil {
		return nil, false
	}
	result, ok := first["result"].(map[string]any)
	if !ok || result == nil {
		return nil, false
	}
	rawData, hasData := result["data"]
	if !hasData {
		return nil, false
	}
	if dataMap, ok := rawData.(map[string]any); ok {
		if inner, hasJSON := dataMap["json"]; hasJSON {
			return inner, true
		}
		return dataMap, true
	}
	return rawData, true
}

func extractTRPCDataOrSelf(node any) any {
	if data, found := extractTRPCData(node); found {
		return data
	}
	return node
}

func trpcError(node any) (message, code string) {
	first := firstBatch(node)
	if first == nil {
		return "", ""
	}
	errNode, ok := first["error"].(map[string]any)
	if !ok || errNode == nil {
		return "", ""
	}
	jsonNode, _ := errNode["json"].(map[string]any)
	if jsonNode == nil {
		jsonNode = errNode
	}
	msg := firstNonEmpty(scalarString(jsonNode["message"]), scalarString(errNode["message"]))
	dataNode, _ := jsonNode["data"].(map[string]any)
	errCode := firstNonEmpty(
		scalarString(dataNode["code"]),
		scalarString(jsonNode["code"]),
		scalarString(errNode["code"]),
	)
	if errCode == "" {
		if numCode, ok := parseStrictNumber(jsonNode["code"]); ok {
			errCode = strconv.Itoa(numCode)
		}
	}
	return msg, errCode
}

func firstBatch(node any) map[string]any {
	switch typed := node.(type) {
	case []any:
		if len(typed) == 0 {
			return nil
		}
		row, _ := typed[0].(map[string]any)
		return row
	case map[string]any:
		return typed
	default:
		return nil
	}
}

func parseGenerateNode(raw any) generateNode {
	obj, _ := raw.(map[string]any)
	if obj == nil {
		return generateNode{}
	}
	used, _ := parseStrictNumber(obj["creditsUsed"])
	rawID := strings.TrimSpace(scalarString(obj["id"]))
	rawJobID := strings.TrimSpace(scalarString(obj["jobId"]))
	node := generateNode{
		ID:          firstNonEmpty(rawID, rawJobID),
		JobID:       firstNonEmpty(rawJobID, rawID),
		RawJobID:    rawJobID,
		RawID:       rawID,
		Status:      scalarString(obj["status"]),
		ImageURL:    firstNonEmpty(scalarString(obj["imageUrl"]), scalarString(obj["image_url"]), scalarString(obj["url"])),
		FailureMsg:  firstNonEmpty(scalarString(obj["error"]), scalarString(obj["errorMessage"]), scalarString(obj["failureReason"]), scalarString(obj["reason"]), scalarString(obj["message"])),
		FailureCode: firstNonEmpty(scalarString(obj["errorCode"]), scalarString(obj["code"])),
		CreditsUsed: max(0, used),
	}
	if rawBal, exists := obj["newBalance"]; exists && rawBal != nil {
		if bal, ok := parseStrictNumber(rawBal); ok {
			clamped := max(0, bal)
			node.NewBalance = &clamped
		}
	}
	return node
}

// parseBalanceStrict 严格提取上游返回的积分余额。
// 仅当存在明确且合法的数值余额字段时返回 (credits, true)；缺失字段、null 或非数字一律返回 (0, false)。
func parseBalanceStrict(raw any) (int, bool) {
	if raw == nil {
		return 0, false
	}
	if obj, ok := raw.(map[string]any); ok {
		for _, key := range []string{"credits", "remainingCredits", "remaining_credits", "available", "balance"} {
			val, exists := obj[key]
			if !exists || val == nil {
				continue
			}
			n, valid := parseStrictNumber(val)
			if !valid {
				return 0, false
			}
			if n < 0 {
				n = 0
			}
			return n, true
		}
		return 0, false
	}
	if n, valid := parseStrictNumber(raw); valid {
		if n < 0 {
			n = 0
		}
		return n, true
	}
	return 0, false
}

func parseStrictNumber(value any) (int, bool) {
	switch typed := value.(type) {
	case nil, bool:
		return 0, false
	case int:
		return typed, true
	case int64:
		return int(typed), true
	case float64:
		if math.IsNaN(typed) || math.IsInf(typed, 0) {
			return 0, false
		}
		return int(typed), true
	case json.Number:
		if i, err := typed.Int64(); err == nil {
			return int(i), true
		}
		f, err := typed.Float64()
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return int(f), true
	case string:
		trimmed := strings.TrimSpace(typed)
		if trimmed == "" {
			return 0, false
		}
		f, err := strconv.ParseFloat(trimmed, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return int(f), true
	default:
		return 0, false
	}
}

func resolveDownloadURL(baseURL, rawTarget string) string {
	target := strings.TrimSpace(rawTarget)
	if target == "" {
		return ""
	}
	if strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://") {
		return target
	}
	if strings.HasPrefix(target, "/") {
		return NormalizeBaseURL(baseURL) + target
	}
	return NormalizeBaseURL(baseURL) + "/" + target
}

func firstDuration(values ...time.Duration) time.Duration {
	for _, v := range values {
		if v > 0 {
			return v
		}
	}
	return 0
}
