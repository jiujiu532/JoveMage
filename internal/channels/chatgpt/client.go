package chatgpt

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/transport"
)

type Client struct {
	Transport    transport.Transport
	Requirements RequirementsPort
	Timeout      time.Duration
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
	cred, err := NormalizeCredential(accountView(req))
	if err != nil {
		return channels.ChatResult{}, err
	}
	token := firstNonEmpty(req.AccessToken, cred.AccessToken)
	if token == "" {
		return channels.ChatResult{}, AuthError("access_token is required", 401)
	}
	fp := NormalizeFingerprint(accountView(req))
	requirements := Requirements{}
	if c.Requirements != nil {
		resolved, reqErr := c.Requirements.Resolve(ctx, accountView(req), fp)
		if reqErr != nil && !errorsIsUnimplemented(reqErr) {
			return channels.ChatResult{}, reqErr
		}
		requirements = resolved
	}
	payload := BuildConversationPayload(req)
	body, _ := json.Marshal(payload)
	headers := ConversationHeaders(requirements, map[string]string{
		"Authorization": "Bearer " + token,
		"User-Agent":    firstNonEmpty(fp.UserAgent, DefaultUserAgent),
		"Origin":        BaseURL,
		"Referer":       BaseURL + "/",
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
		Method:  "POST",
		URL:     ConversationURL(req),
		Headers: headers,
		Body:    body,
		Proxy:   req.Proxy,
		Timeout: timeout,
		Stream:  true,
	})
	if err != nil {
		if ctx.Err() != nil {
			return channels.ChatResult{}, ctx.Err()
		}
		// 迁移期 bridge 会保留上游 HTTP 状态（transport.StatusError）；必须按
		// 429/401/5xx 分类，而不是把所有 bridge 错误压成 503 暂时不可用。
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
	return view
}

func errorsIsUnimplemented(err error) bool {
	// 只有「端口未接线」的哨兵才允许静默跳过 requirements；Arkose-required 等
	// 真实上游条件必须失败，不能因为错误文案含 "not implemented" 被吞掉。
	return errors.Is(err, ErrRequirementsUnimplemented)
}

func errorsIsEOF(err error) bool {
	return errors.Is(err, io.EOF)
}

// asStatusError 从任意错误链中提取 transport.StatusError（迁移期 bridge 的上游
// HTTP 状态）；未命中时返回 nil，由调用方回退到通用 TemporaryError。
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
