package chatgpt

import (
	"context"
	"errors"
	"strings"
)

// Requirements 是 sentinel/chat-requirements 的 typed 投影。
// 本 slice 不实现真实 PoW / Turnstile / Arkose，只定义端口。
type Requirements struct {
	Token          string
	ProofToken     string
	TurnstileToken string
	SOToken        string
	PrepareToken   string
}

type RequirementsPort interface {
	Resolve(ctx context.Context, account map[string]any, fp Fingerprint) (Requirements, error)
}

// SolverPort 是外部 Turnstile solver 的边界。真实 Camoufox/Patchright 不在本插件内。
type SolverPort interface {
	Solve(ctx context.Context, dx, sourceP string) (string, error)
}

var (
	ErrRequirementsUnimplemented = errors.New("chatgpt requirements solver is not implemented in this slice")
	ErrArkoseRequired            = errors.New("chat requirements requires arkose token, which is not implemented")
)

type StaticRequirements struct {
	Value Requirements
}

func (s StaticRequirements) Resolve(context.Context, map[string]any, Fingerprint) (Requirements, error) {
	return s.Value, nil
}

type UnimplementedRequirements struct{}

func (UnimplementedRequirements) Resolve(context.Context, map[string]any, Fingerprint) (Requirements, error) {
	return Requirements{}, ErrRequirementsUnimplemented
}

func ConversationHeaders(requirements Requirements, extra map[string]string) map[string]string {
	headers := map[string]string{
		"Accept":       "text/event-stream",
		"Content-Type": "application/json",
	}
	if token := strings.TrimSpace(requirements.Token); token != "" {
		headers["OpenAI-Sentinel-Chat-Requirements-Token"] = token
	}
	if token := strings.TrimSpace(requirements.ProofToken); token != "" {
		headers["OpenAI-Sentinel-Proof-Token"] = token
	}
	if token := strings.TrimSpace(requirements.TurnstileToken); token != "" {
		headers["OpenAI-Sentinel-Turnstile-Token"] = token
	}
	if token := strings.TrimSpace(requirements.SOToken); token != "" {
		headers["OpenAI-Sentinel-SO-Token"] = token
	}
	for key, value := range extra {
		headers[key] = value
	}
	return headers
}
