package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/channels/chatgpt"
	"github.com/jiujiu532/jovemage/internal/policy"
	"github.com/jiujiu532/jovemage/internal/usage"
)

const (
	shadowChatMaxAttempts = 8
	shadowChatChannel     = chatgpt.ChannelID
	shadowChatResource    = "chat"
	shadowCircuitDetail   = "Go ChatGPT shadow circuit is open; request was not sent"
	shadowBudgetDetail    = "Go ChatGPT shadow rate budget is exhausted; request was not sent"
)

var (
	errShadowCircuitOpen = chatgpt.TemporaryError(shadowCircuitDetail, http.StatusServiceUnavailable)
	errShadowBudget      = chatgpt.QuotaError(shadowBudgetDetail, http.StatusTooManyRequests)
)

// chatAttemptCoordinator 把通用 ChatProvider 接到 AttemptRunner。
// HTTP 层只依赖 ChatProvider，凭据和 snapshot 只在 callback 内绑定，不进入 CallRecorder。
// Circuit / Budget / Ledger 是可选观察层；全部为 nil 时保持旧测试旁路。
type chatAttemptCoordinator struct {
	pool     *accounts.Pool
	provider channels.ChatProvider
	meter    channels.ChannelMeter
	circuit  *policy.CircuitBreaker
	budget   *policy.RateBudget
	ledger   *usage.Ledger
}

func (s *Server) chatCoordinator() chatAttemptCoordinator {
	if s == nil {
		return chatAttemptCoordinator{}
	}
	return chatAttemptCoordinator{
		pool:     s.Accounts,
		provider: s.ChatProvider,
		meter:    s.Meter,
		circuit:  s.Circuit,
		budget:   s.Budget,
		ledger:   s.Ledger,
	}
}

func (c chatAttemptCoordinator) runner() *accounts.Runner {
	if c.pool == nil {
		return nil
	}
	return accounts.NewRunner(c.pool)
}

func (c chatAttemptCoordinator) policyHooks() accounts.PolicyHooks {
	if c.circuit == nil && c.ledger == nil && c.meter == nil {
		return accounts.PolicyHooks{}
	}
	return accounts.PolicyHooks{
		Channel:  shadowChatChannel,
		Resource: shadowChatResource,
		Action:   usage.ActionChat,
		Meter:    c.meter,
		Circuit:  c.circuit,
		Ledger:   c.ledger,
	}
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
	provider := account.ProviderView()
	if req.Account == nil {
		req.Account = provider
	}
	if proxy, ok := provider["proxy"].(string); ok {
		req.Proxy = firstNonEmpty(req.Proxy, proxy)
	}
	return req
}

func classifyChat(err error) accounts.Outcome {
	return chatgpt.Classify(err)
}

func (c chatAttemptCoordinator) acquirePolicy() (policy.RateLease, error) {
	if c.circuit != nil && !c.circuit.Allow(shadowChatChannel, shadowChatResource) {
		return policy.RateLease{}, errShadowCircuitOpen
	}
	if c.budget == nil {
		return policy.RateLease{}, nil
	}
	lease, ok := c.budget.TryAcquire(shadowChatChannel, shadowChatResource)
	if !ok {
		if c.circuit != nil {
			c.circuit.ReleaseProbe(shadowChatChannel, shadowChatResource)
		}
		return policy.RateLease{}, errShadowBudget
	}
	return lease, nil
}

func (c chatAttemptCoordinator) releasePolicy(lease policy.RateLease) {
	lease.Release()
	if c.circuit != nil {
		c.circuit.ReleaseProbe(shadowChatChannel, shadowChatResource)
	}
}

func (c chatAttemptCoordinator) attemptRequest(request channels.ChatRequest) accounts.AttemptRequest {
	req := accounts.AttemptRequest{
		Select:      chatSelectOptions(),
		MaxAttempts: shadowChatMaxAttempts,
		TraceID:     request.TraceID,
	}
	hooks := c.policyHooks()
	if hooks.Circuit != nil || hooks.Ledger != nil || hooks.Meter != nil {
		req.Hook = hooks.OnEvent
		if hooks.Meter != nil {
			req.CanAfford = func(account accounts.AccountSnapshot) bool {
				return hooks.CanAfford(account, request)
			}
		}
	}
	return req
}

func (c chatAttemptCoordinator) complete(ctx context.Context, req channels.ChatRequest) (accounts.AttemptResult, error) {
	runner := c.runner()
	if runner == nil || c.provider == nil {
		return accounts.AttemptResult{Outcome: accounts.UnavailableOutcome(shadowNoCredentialDetail), Err: accounts.ErrNoSelectableAccount}, accounts.ErrNoSelectableAccount
	}
	lease, err := c.acquirePolicy()
	if err != nil {
		return accounts.AttemptResult{Outcome: classifyChat(err), Err: err}, err
	}
	defer c.releasePolicy(lease)
	return runner.Run(ctx, c.attemptRequest(req), func(ctx context.Context, res accounts.Reservation, account accounts.AccountSnapshot) (any, accounts.Outcome, error) {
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
	lease, err := c.acquirePolicy()
	if err != nil {
		return accounts.AttemptResult{Outcome: classifyChat(err), Err: err}, err
	}
	defer c.releasePolicy(lease)
	return runner.Run(ctx, c.attemptRequest(req), func(ctx context.Context, res accounts.Reservation, account accounts.AccountSnapshot) (any, accounts.Outcome, error) {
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
