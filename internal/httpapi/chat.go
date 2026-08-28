package httpapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/channels/chatgpt"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/search"
)

const (
	pythonFallbackDetail     = "Go ChatGPT shadow is disabled; request remains on the Python backend"
	imageNotImplemented      = "ChatGPT image generation is not implemented in the Go shadow path"
	shadowUnavailableDetail  = "Go ChatGPT shadow is unavailable; request was not sent"
	shadowNoCredentialDetail = "Go ChatGPT shadow has no account credential; request was not sent"
)

func (s *Server) handleV1ChatCompletions(w http.ResponseWriter, r *http.Request) {
	s.handleChatShadow(w, r, false)
}

func (s *Server) handleV1Messages(w http.ResponseWriter, r *http.Request) {
	s.handleChatShadow(w, r, true)
}

func (s *Server) handleChatShadow(w http.ResponseWriter, r *http.Request, anthropic bool) {
	if r.Method != http.MethodPost {
		s.methodNotAllowed(w, r)
		return
	}
	identity, authErr := auth.RequireV1Identity(s.Config, r, s.storage())
	if authErr != nil {
		protocol.WriteError(w, r, authErr.Status, authErr.Detail)
		return
	}
	enabled := false
	if s.Config != nil {
		if anthropic {
			enabled = s.Config.GoMessagesEnabled()
		} else {
			enabled = s.Config.GoChatCompletionsEnabled()
		}
	}
	if !enabled {
		protocol.WriteError(w, r, http.StatusNotImplemented, pythonFallbackDetail)
		return
	}

	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		protocol.WriteError(w, r, http.StatusBadRequest, "invalid request body")
		return
	}
	body, err := protocol.DecodeChatBody(raw)
	if err != nil {
		protocol.WriteError(w, r, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	channelID := s.registry().ChannelForModel(body.Model)
	if channelID != chatgpt.ChannelID {
		protocol.WriteError(w, r, http.StatusNotImplemented, pythonFallbackDetail)
		return
	}
	entry, _ := s.registry().Get(channelID)
	if scopeErr := auth.RequireChannelAccess(identity, channelID, entry.Name); scopeErr != nil {
		protocol.WriteError(w, r, scopeErr.Status, scopeErr.Detail)
		return
	}
	if body.ImageRequested {
		protocol.WriteError(w, r, http.StatusNotImplemented, map[string]any{"error": imageNotImplemented})
		return
	}
	if !anthropic && s.searchEnabled() && search.IsWebSearchChatRequest(body.Raw) && !search.HasUnsupportedTools(body.Raw, search.WebSearchToolTypes) {
		s.handleWebSearchChat(w, r, body, identity)
		return
	}

	provider := s.ChatProvider
	if provider == nil {
		protocol.WriteError(w, r, http.StatusServiceUnavailable, shadowUnavailableDetail)
		return
	}

	// 中间件已把清洗后的 request/trace ID 写入 context，这里直接从 context 取，
	// 避免 handler 二次读取原始 header（未清洗值可能包含注入或凭据）。
	ctx := r.Context()
	call, _ := s.calls().Start(ctx, observability.CallInfo{
		Endpoint:   r.URL.Path,
		Model:      body.Model,
		ChannelID:  channelID,
		Operation:  "chat",
		IdentityID: identity.ID,
	})
	traceID := observability.TraceIDFrom(ctx)
	chatReq := body.ChatRequest(traceID)
	coordinator := s.chatCoordinator()

	if body.Stream {
		s.streamChat(w, r, ctx, call, coordinator, chatReq, body, anthropic)
		return
	}

	result, completeErr := coordinator.complete(ctx, chatReq)
	if completeErr != nil {
		status := chatgpt.HTTPStatus(completeErr)
		call.Complete(status, completeErr)
		protocol.WriteError(w, r, status, shadowErrorDetail(completeErr))
		return
	}
	chat, _ := result.Value.(channels.ChatResult)
	text := protocol.CollectDeltaText(chat.Events)
	if text == "" {
		text = chat.Text
	}
	call.Complete(http.StatusOK, nil)
	if anthropic {
		protocol.WriteJSON(w, http.StatusOK, protocol.AnthropicMessage(body.Model, text, ""))
		return
	}
	protocol.WriteJSON(w, http.StatusOK, protocol.OpenAICompletion(body.Model, text, "", 0))
}

func (s *Server) streamChat(w http.ResponseWriter, r *http.Request, ctx context.Context, call *observability.StartedCall, coordinator chatAttemptCoordinator, chatReq channels.ChatRequest, body protocol.ChatBody, anthropic bool) {
	var (
		enc          *protocol.Encoder
		startOnce    sync.Once
		started      bool
		opened       bool
		sentRole     bool
		completionID = protocol.NewCompletionID()
		messageID    = protocol.NewMessageID()
		created      = time.Now().Unix()
	)
	start := func() {
		startOnce.Do(func() {
			started = true
			enc = protocol.PrepareSSE(w)
			w.WriteHeader(http.StatusOK)
			if !anthropic {
				_ = enc.Open()
				return
			}
			_ = enc.Event("message_start", map[string]any{
				"type": "message_start",
				"message": map[string]any{
					"id":            messageID,
					"type":          "message",
					"role":          "assistant",
					"model":         body.Model,
					"content":       []any{},
					"stop_reason":   nil,
					"stop_sequence": nil,
					"usage":         map[string]any{"input_tokens": 0, "output_tokens": 0},
				},
			})
			_ = enc.Event("content_block_start", map[string]any{
				"type":          "content_block_start",
				"index":         0,
				"content_block": map[string]any{"type": "text", "text": ""},
			})
		})
	}

	_, streamErr := coordinator.stream(ctx, chatReq, &opened, func(event channels.ChatEvent) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if event.Type != protocol.EventDelta || event.Delta == "" {
			return nil
		}
		start()
		opened = true
		if anthropic {
			return enc.Event("content_block_delta", map[string]any{
				"type":  "content_block_delta",
				"index": 0,
				"delta": map[string]any{"type": "text_delta", "text": event.Delta},
			})
		}
		delta := map[string]any{"content": event.Delta}
		if !sentRole {
			delta["role"] = "assistant"
			sentRole = true
		}
		return enc.Data(protocol.OpenAIChunk(body.Model, completionID, created, delta, nil))
	})
	if streamErr != nil {
		if !started {
			status := chatgpt.HTTPStatus(streamErr)
			call.Complete(status, streamErr)
			protocol.WriteError(w, r, status, shadowErrorDetail(streamErr))
			return
		}
		if errors.Is(streamErr, context.Canceled) || errors.Is(streamErr, context.DeadlineExceeded) {
			call.Complete(499, streamErr)
			return
		}
		call.Complete(chatgpt.HTTPStatus(streamErr), streamErr)
		if anthropic {
			_ = enc.Event("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
			_ = enc.Event("message_stop", map[string]any{"type": "message_stop"})
			_ = enc.ErrorEvent("error", protocol.AnthropicStreamError(streamErr))
			return
		}
		_ = enc.Error(protocol.OpenAIStreamError(streamErr))
		return
	}
	start()
	call.Complete(http.StatusOK, nil)
	if anthropic {
		_ = enc.Event("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
		_ = enc.Event("message_delta", map[string]any{
			"type":  "message_delta",
			"delta": map[string]any{"stop_reason": "end_turn", "stop_sequence": nil},
			"usage": map[string]any{"output_tokens": 0},
		})
		_ = enc.Event("message_stop", map[string]any{"type": "message_stop"})
		return
	}
	if !sentRole {
		_ = enc.Data(protocol.OpenAIChunk(body.Model, completionID, created, map[string]any{"role": "assistant", "content": ""}, nil))
	}
	_ = enc.Data(protocol.OpenAIChunk(body.Model, completionID, created, map[string]any{}, "stop"))
	_ = enc.Done()
}

func (s *Server) calls() *observability.CallRecorder {
	if s == nil || s.Calls == nil {
		return observability.NewCallRecorder()
	}
	return s.Calls
}

func shadowErrorDetail(err error) any {
	if isNoCredential(err) {
		return shadowNoCredentialDetail
	}
	if err == nil {
		return shadowUnavailableDetail
	}
	if chatgpt.Classify(err).Kind == accounts.OutcomeExhausted {
		// 额度耗尽保持 Python 兼容的 insufficient_quota type/code，而不是默认 rate_limit_error。
		return map[string]any{"error": map[string]any{
			"type":    "insufficient_quota",
			"code":    "insufficient_quota",
			"message": observability.RedactAuth(err.Error(), 300),
		}}
	}
	return map[string]any{"error": observability.RedactAuth(err.Error(), 300)}
}
