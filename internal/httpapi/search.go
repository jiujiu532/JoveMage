package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/channels/chatgpt"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/search"
)

const (
	searchPythonFallbackDetail = "Go search shadow is disabled; request remains on the Python backend"
	searchUnavailableDetail    = "Go search shadow is unavailable; request was not sent"
	// searchModel 对齐 Python services.protocol.openai_search.MODEL（SEARCH_MODEL）。
	searchModel = "gpt-5-5"
)

// handleV1Search 实现 POST /v1/search，对齐 Python api/ai.py search 路由：
// 只要求 Bearer 身份（不做 channel access 限制），返回上游搜索原始结果 +
// _account_email。flag 关闭返回 501 保持 Python owner；provider 未装配返回 503。
func (s *Server) handleV1Search(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.methodNotAllowed(w, r)
		return
	}
	identity, authErr := auth.RequireV1Identity(s.Config, r, s.storage())
	if authErr != nil {
		protocol.WriteError(w, r, authErr.Status, authErr.Detail)
		return
	}
	if !s.searchEnabled() {
		protocol.WriteError(w, r, http.StatusNotImplemented, searchPythonFallbackDetail)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		protocol.WriteError(w, r, http.StatusBadRequest, "invalid request body")
		return
	}
	body, err := decodeSearchBody(raw)
	if err != nil {
		protocol.WriteError(w, r, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	provider := s.Search
	if provider == nil {
		protocol.WriteError(w, r, http.StatusServiceUnavailable, searchUnavailableDetail)
		return
	}

	ctx := r.Context()
	call, _ := s.calls().Start(ctx, observability.CallInfo{
		Endpoint:   r.URL.Path,
		Model:      searchModel,
		ChannelID:  chatgpt.ChannelID,
		Operation:  "search",
		IdentityID: identity.ID,
	})
	result, searchErr := provider.Search(ctx, body.Prompt)
	if searchErr != nil {
		status := searchHTTPStatus(searchErr)
		call.Complete(status, searchErr)
		protocol.WriteError(w, r, status, shadowErrorDetail(searchErr))
		return
	}
	response := result.Response()
	response["_account_email"] = result.AccountEmail()
	call.Complete(http.StatusOK, nil)
	protocol.WriteJSON(w, http.StatusOK, observability.SanitizeValue(response))
}

// handleWebSearchChat 处理 /v1/chat/completions 中的 web-search tool 请求
// （仅 OpenAI 分支，Anthropic /v1/messages 不接管）。它走独立 Search provider，
// 不经过 ChatProvider/AttemptRunner。输出对齐 Python web_search_chat_response /
// stream_web_search_chat_completion。
func (s *Server) handleWebSearchChat(w http.ResponseWriter, r *http.Request, body protocol.ChatBody, identity *auth.Identity) {
	ctx := r.Context()
	call, _ := s.calls().Start(ctx, observability.CallInfo{
		Endpoint:   r.URL.Path,
		Model:      body.Model,
		ChannelID:  chatgpt.ChannelID,
		Operation:  "web_search",
		IdentityID: identity.ID,
	})
	query := search.SearchQueryFromMessages(searchMessages(body.Messages))
	if query == "" {
		call.Complete(http.StatusBadRequest, nil)
		protocol.WriteError(w, r, http.StatusBadRequest, map[string]any{"error": "messages or prompt is required for web search"})
		return
	}
	provider := s.Search
	if provider == nil {
		call.Complete(http.StatusServiceUnavailable, nil)
		protocol.WriteError(w, r, http.StatusServiceUnavailable, searchUnavailableDetail)
		return
	}
	result, searchErr := provider.Search(ctx, query)
	if searchErr != nil {
		status := searchHTTPStatus(searchErr)
		call.Complete(status, searchErr)
		protocol.WriteError(w, r, status, shadowErrorDetail(searchErr))
		return
	}
	text, annotations := search.TextWithURLCitations(result)
	call.Complete(http.StatusOK, nil)
	if body.Stream {
		streamSearchChatCompletion(w, r, body, text)
		return
	}
	protocol.WriteJSON(w, http.StatusOK, protocol.OpenAICompletionWithAnnotations(
		body.Model, text, search.ChatCompletionAnnotations(annotations), "", 0,
	))
}

// streamSearchChatCompletion 对齐 Python stream_web_search_chat_completion：
// 一条携带完整文本的 chunk + 一条 stop chunk + [DONE]。
func streamSearchChatCompletion(w http.ResponseWriter, r *http.Request, body protocol.ChatBody, text string) {
	enc := protocol.PrepareSSE(w)
	w.WriteHeader(http.StatusOK)
	_ = enc.Open()
	completionID := protocol.NewCompletionID()
	created := time.Now().Unix()
	_ = enc.Data(protocol.OpenAIChunk(body.Model, completionID, created, map[string]any{"role": "assistant", "content": text}, nil))
	_ = enc.Data(protocol.OpenAIChunk(body.Model, completionID, created, map[string]any{}, "stop"))
	_ = enc.Done()
}

func (s *Server) searchEnabled() bool {
	if s == nil || s.Config == nil {
		return false
	}
	return s.Config.GoSearchEnabled()
}

// searchHTTPStatus 映射搜索 provider 错误为 HTTP 状态；客户端取消/超时返回 499
// （对齐 chat 流式路径的 call.Complete(499, ...)），其余复用 chatgpt.HTTPStatus。
func searchHTTPStatus(err error) int {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return 499
	}
	return chatgpt.HTTPStatus(err)
}

type searchBody struct {
	Prompt string
}

func decodeSearchBody(raw []byte) (searchBody, error) {
	payload := map[string]any{}
	if len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &payload); err != nil {
			return searchBody{}, errors.New("invalid request body")
		}
	}
	// 对齐 Python SearchRequest.prompt: str = Field(..., min_length=1)：prompt
	// 必须是字符串；数字/布尔/对象等类型按无效请求拒绝。
	promptValue, ok := payload["prompt"].(string)
	if !ok {
		return searchBody{}, errors.New("prompt must be a string")
	}
	prompt := strings.TrimSpace(promptValue)
	if prompt == "" {
		return searchBody{}, errors.New("prompt is required")
	}
	return searchBody{Prompt: prompt}, nil
}

// searchMessages 把 channels.ChatMessage 转成 search.ChatMessage，
// 避免 search 包反向依赖 channels 包。
func searchMessages(messages []channels.ChatMessage) []search.ChatMessage {
	out := make([]search.ChatMessage, 0, len(messages))
	for _, message := range messages {
		out = append(out, search.ChatMessage{Role: message.Role, Content: message.Content})
	}
	return out
}
