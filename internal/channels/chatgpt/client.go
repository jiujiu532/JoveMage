package chatgpt

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/transport"
)

type Client struct {
	Transport        transport.Transport
	Requirements     RequirementsPort
	BaseURL          string
	Timeout          time.Duration
	ImageModelName   string
	WebUpstreamModel string
	CodexModel       string
	CodexImageModel  string
	CodexTimeout     time.Duration
}

// effectiveImageModelName 返回当前生效的对外图片模型名，留空时回落默认值。
func (c Client) effectiveImageModelName() string {
	if trimmed := strings.TrimSpace(c.ImageModelName); trimmed != "" {
		return trimmed
	}
	return DefaultImageModelName
}

// effectiveWebUpstreamModel 返回 Web 图片线路提交上游会话时使用的模型标识，留空时回落默认值。
func (c Client) effectiveWebUpstreamModel() string {
	if trimmed := strings.TrimSpace(c.WebUpstreamModel); trimmed != "" {
		return trimmed
	}
	return DefaultWebUpstreamModel
}

// effectiveCodexModel 返回 Codex Responses 顶层请求模型标识，留空时回落默认值。
func (c Client) effectiveCodexModel() string {
	if trimmed := strings.TrimSpace(c.CodexModel); trimmed != "" {
		return trimmed
	}
	return DefaultCodexModel
}

// effectiveCodexImageModel 返回 Codex image_generation 工具使用的图片模型标识，留空时回落默认值。
func (c Client) effectiveCodexImageModel() string {
	if trimmed := strings.TrimSpace(c.CodexImageModel); trimmed != "" {
		return trimmed
	}
	return DefaultCodexImageModel
}

// effectiveCodexTimeout 返回 Codex 图片生成单次请求超时，<=0 时回落默认 1200 秒。
func (c Client) effectiveCodexTimeout() time.Duration {
	if c.CodexTimeout > 0 {
		return c.CodexTimeout
	}
	return time.Duration(DefaultCodexTimeoutSeconds) * time.Second
}

func (c Client) baseURL() string {
	if trimmed := strings.TrimRight(strings.TrimSpace(c.BaseURL), "/"); trimmed != "" {
		return trimmed
	}
	return BaseURL
}

func (c Client) isImageConversation(req channels.ChatRequest) bool {
	return isImageConversationWithModel(req, c.effectiveImageModelName())
}

func (c Client) conversationURL(req channels.ChatRequest) string {
	if c.isImageConversation(req) {
		return c.baseURL() + ImageConversationPath
	}
	return c.baseURL() + TextConversationPath
}

func (c Client) StreamConversation(ctx context.Context, req channels.ChatRequest, sink func(channels.ChatEvent) error) (channels.ChatResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return channels.ChatResult{}, err
	}
	if c.Transport == nil {
		return channels.ChatResult{}, TemporaryError("chatgpt transport is required", 0)
	}
	view := accountView(req)
	cred, err := NormalizeCredential(view)
	if err != nil {
		return channels.ChatResult{}, err
	}
	token := firstNonEmpty(req.AccessToken, cred.AccessToken)
	if token == "" {
		return channels.ChatResult{}, AuthError("access_token is required", 401)
	}
	proxyURL, requireProxy := resolveEgress(req.Proxy, false, view)
	view = mergeAccountView(view, token, proxyURL, requireProxy, asBool(view["skip_ssl_verify"]))
	fp := NormalizeFingerprint(view)

	requirements := Requirements{}
	if c.Requirements != nil {
		resolved, reqErr := c.Requirements.Resolve(ctx, view, fp)
		if reqErr != nil && !errorsIsUnimplemented(reqErr) {
			return channels.ChatResult{}, reqErr
		}
		requirements = resolved
	}
	base := c.baseURL()
	payload := BuildConversationPayload(req)
	if c.isImageConversation(req) && !HasHint(payload.SystemHints, ImageHint) {
		payload.SystemHints = append(payload.SystemHints, ImageHint)
	}
	body, _ := json.Marshal(payload)
	headers := ConversationHeaders(requirements, map[string]string{
		"Authorization": "Bearer " + token,
		"User-Agent":    firstNonEmpty(fp.UserAgent, DefaultUserAgent),
		"Origin":        base,
		"Referer":       base + "/",
	})
	if fp.DeviceID != "" {
		headers["OAI-Device-Id"] = fp.DeviceID
	}
	if fp.SessionID != "" {
		headers["OAI-Session-Id"] = fp.SessionID
	}
	timeout := c.Timeout
	if req.Timeout > 0 {
		timeout = req.Timeout
	}
	if timeout <= 0 {
		timeout = time.Duration(DefaultConversationTimeoutSeconds) * time.Second
	}
	stream, err := c.Transport.Stream(ctx, transport.Request{
		Method:       "POST",
		URL:          c.conversationURL(req),
		Headers:      headers,
		Body:         body,
		Proxy:        proxyURL,
		RequireProxy: requireProxy,
		Timeout:      timeout,
		Stream:       true,
	})
	if err != nil {
		if ctx.Err() != nil {
			return channels.ChatResult{}, ctx.Err()
		}
		if statusErr := asStatusError(err); statusErr != nil {
			return channels.ChatResult{}, ClassifyHTTP(statusErr.StatusCode(), nil, statusErr.Message, "conversation")
		}
		return channels.ChatResult{}, TemporaryError("conversation stream error: "+err.Error(), 0)
	}
	defer stream.Close()

	historyText := req.HistoryText
	historyMessages := append([]string(nil), req.HistoryMessages...)
	if historyText == "" && len(historyMessages) == 0 {
		historyText, historyMessages = AssistantHistory(NormalizeMessages(req.Messages, req.Prompt))
	}
	parser := newConversationParser(historyText, historyMessages)
	events := make([]channels.ChatEvent, 0)
	for {
		if err := ctx.Err(); err != nil {
			return parser.state.Result(events), err
		}
		chunk, recvErr := stream.Recv(ctx)
		if recvErr != nil {
			if errorsIsEOF(recvErr) {
				break
			}
			if ctx.Err() != nil {
				return parser.state.Result(events), ctx.Err()
			}
			return parser.state.Result(events), TemporaryError("conversation recv error: "+recvErr.Error(), 0)
		}
		chunkEvents, done := parser.Consume(chunk)
		events = append(events, chunkEvents...)
		if sink != nil {
			for _, event := range chunkEvents {
				if err := sink(event); err != nil {
					return parser.state.Result(events), err
				}
			}
		}
		if done {
			break
		}
	}
	state := parser.state
	if len(events) > 0 {
		state = LastState(events)
	}
	if state.Blocked && len(state.FileIDs) == 0 && len(state.SedimentIDs) == 0 {
		return state.Result(events), BlockedError("conversation blocked by moderation")
	}
	return state.Result(events), nil
}

func accountView(req channels.ChatRequest) map[string]any {
	view := cloneMap(req.Account)
	if req.AccessToken != "" {
		view["access_token"] = req.AccessToken
	}
	if req.Proxy != "" {
		view["proxy"] = req.Proxy
	}
	return view
}

func errorsIsUnimplemented(err error) bool {
	return errors.Is(err, ErrRequirementsUnimplemented)
}

func errorsIsEOF(err error) bool {
	return errors.Is(err, io.EOF)
}

// asStatusError 从任意错误链中提取 transport.StatusError。
func asStatusError(err error) *transport.StatusError {
	var statusErr *transport.StatusError
	if errors.As(err, &statusErr) {
		return statusErr
	}
	return nil
}

func (c Client) Complete(ctx context.Context, req channels.ChatRequest) (channels.ChatResult, error) {
	return c.StreamConversation(ctx, req, nil)
}

func (p Plugin) AttemptChat(ctx context.Context, _ accounts.Reservation, account accounts.AccountSnapshot, req channels.ChatRequest) (any, accounts.Outcome, error) {
	req.AccessToken = firstNonEmpty(req.AccessToken, account.AccessToken)
	provider := account.ProviderView()
	if req.Account == nil {
		req.Account = provider
	}
	if proxy, ok := provider["proxy"].(string); ok {
		req.Proxy = firstNonEmpty(req.Proxy, proxy)
	}
	result, err := p.Complete(ctx, req)
	if err != nil {
		return result, Classify(err).WithUpstreamID(result.ConversationID), err
	}
	return result, accounts.SuccessOutcome().WithUpstreamID(result.ConversationID), nil
}
