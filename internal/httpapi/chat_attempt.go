package httpapi

import (
	"context"
	"errors"
	"strings"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/channels/chatgpt"
)

const shadowChatMaxAttempts = 8

// chatAttemptCoordinator 把通用 ChatProvider 接到 AttemptRunner。
// HTTP 层只依赖 ChatProvider，凭据和 snapshot 只在 callback 内绑定，不进入 CallRecorder。
type chatAttemptCoordinator struct {
	pool     *accounts.Pool
	provider channels.ChatProvider
}

func (s *Server) chatCoordinator() chatAttemptCoordinator {
	if s == nil {
		return chatAttemptCoordinator{}
	}
	return chatAttemptCoordinator{pool: s.Accounts, provider: s.ChatProvider}
}

func (c chatAttemptCoordinator) runner() *accounts.Runner {
	if c.pool == nil {
		return nil
	}
	return accounts.NewRunner(c.pool)
}

func chatSelectOptions() accounts.SelectOptions {
	return accounts.SelectOptions{
		Filter: accounts.Filter{
			ChannelID: chatgpt.ChannelID,
			Mode:      accounts.SelectModeText,
		},
	}
}

func bindChatRequest(req channels.ChatRequest, res accounts.Reservation, account accounts.AccountSnapshot) channels.ChatRequest {
	req.AccessToken = firstNonEmpty(strings.TrimSpace(res.Token), strings.TrimSpace(account.AccessToken), strings.TrimSpace(req.AccessToken))
	if req.Account == nil {
		req.Account = account.MeterView()
	}
	return req
}

func classifyChat(err error) accounts.Outcome {
	return chatgpt.Classify(err)
}

func (c chatAttemptCoordinator) complete(ctx context.Context, req channels.ChatRequest) (accounts.AttemptResult, error) {
	runner := c.runner()
	if runner == nil || c.provider == nil {
		return accounts.AttemptResult{Outcome: accounts.UnavailableOutcome(shadowNoCredentialDetail), Err: accounts.ErrNoSelectableAccount}, accounts.ErrNoSelectableAccount
	}
	return runner.Run(ctx, accounts.AttemptRequest{
		Select:      chatSelectOptions(),
		MaxAttempts: shadowChatMaxAttempts,
		TraceID:     req.TraceID,
	}, func(ctx context.Context, res accounts.Reservation, account accounts.AccountSnapshot) (any, accounts.Outcome, error) {
		bound := bindChatRequest(req, res, account)
		if strings.TrimSpace(bound.AccessToken) == "" {
			err := chatgpt.AuthError("access_token is required", 401)
			return nil, classifyChat(err), err
		}
		result, err := c.provider.Complete(ctx, bound)
		if err != nil {
			return result, classifyChat(err).WithUpstreamID(result.ConversationID), err
		}
		return result, accounts.SuccessOutcome().WithUpstreamID(result.ConversationID), nil
	})
}

// stream 在 Runner callback 内调用 provider.Stream，直到完成/错误/取消后才 Release。
// 流式换号策略：只允许在尚未向客户端写出 content delta 之前重试；
// 一旦 opened=true，outcome.Rotate/Retryable 被清掉，避免重复打开第二个响应。
func (c chatAttemptCoordinator) stream(ctx context.Context, req channels.ChatRequest, opened *bool, sink func(channels.ChatEvent) error) (accounts.AttemptResult, error) {
	runner := c.runner()
	if runner == nil || c.provider == nil {
		return accounts.AttemptResult{Outcome: accounts.UnavailableOutcome(shadowNoCredentialDetail), Err: accounts.ErrNoSelectableAccount}, accounts.ErrNoSelectableAccount
	}
	return runner.Run(ctx, accounts.AttemptRequest{
		Select:      chatSelectOptions(),
		MaxAttempts: shadowChatMaxAttempts,
		TraceID:     req.TraceID,
	}, func(ctx context.Context, res accounts.Reservation, account accounts.AccountSnapshot) (any, accounts.Outcome, error) {
		if opened != nil && *opened {
			err := errors.New("chatgpt shadow stream already committed")
			outcome := classifyChat(err)
			outcome.Rotate = false
			outcome.Retryable = false
			return nil, outcome, err
		}
		bound := bindChatRequest(req, res, account)
		if strings.TrimSpace(bound.AccessToken) == "" {
			err := chatgpt.AuthError("access_token is required", 401)
			return nil, classifyChat(err), err
		}
		err := c.provider.Stream(ctx, bound, sink)
		if err != nil {
			outcome := classifyChat(err)
			if opened != nil && *opened {
				outcome.Rotate = false
				outcome.Retryable = false
			}
			return nil, outcome, err
		}
		return nil, accounts.SuccessOutcome(), nil
	})
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func isNoCredential(err error) bool {
	return errors.Is(err, accounts.ErrNoSelectableAccount) || errors.Is(err, accounts.ErrPoolClosed)
}
