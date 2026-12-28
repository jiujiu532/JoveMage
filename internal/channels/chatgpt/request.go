package chatgpt

import (
	"crypto/rand"
	"encoding/hex"
	"strings"

	"github.com/jiujiu532/jovemage/internal/channels"
)

type ConversationPayload struct {
	Action                     string         `json:"action"`
	Messages                   []any          `json:"messages"`
	Model                      string         `json:"model"`
	ParentMessageID            string         `json:"parent_message_id"`
	ConversationMode           map[string]any `json:"conversation_mode"`
	ConversationOrigin         any            `json:"conversation_origin"`
	ForceParagen               bool           `json:"force_paragen"`
	ForceParagenModelSlug      string         `json:"force_paragen_model_slug"`
	ForceRateLimit             bool           `json:"force_rate_limit"`
	ForceUseSSE                bool           `json:"force_use_sse"`
	HistoryAndTrainingDisabled bool           `json:"history_and_training_disabled"`
	ResetRateLimits            bool           `json:"reset_rate_limits"`
	Suggestions                []any          `json:"suggestions"`
	SupportedEncodings         []any          `json:"supported_encodings"`
	SystemHints                []string       `json:"system_hints"`
	Timezone                   string         `json:"timezone"`
	TimezoneOffsetMin          int            `json:"timezone_offset_min"`
	VariantPurpose             string         `json:"variant_purpose"`
	WebsocketRequestID         string         `json:"websocket_request_id"`
	ClientContextualInfo       map[string]any `json:"client_contextual_info"`
	ThinkingEffort             string         `json:"thinking_effort,omitempty"`
}

func NormalizeMessages(messages []channels.ChatMessage, prompt string) []channels.ChatMessage {
	out := make([]channels.ChatMessage, 0, len(messages)+1)
	for _, message := range messages {
		role := strings.TrimSpace(message.Role)
		if role == "" {
			role = "user"
		}
		out = append(out, channels.ChatMessage{Role: role, Content: message.Content})
	}
	if len(out) == 0 && strings.TrimSpace(prompt) != "" {
		out = append(out, channels.ChatMessage{Role: "user", Content: prompt})
	}
	return out
}

func MessageText(content any) string {
	switch typed := content.(type) {
	case nil:
		return ""
	case string:
		return typed
	case []any:
		var b strings.Builder
		for _, item := range typed {
			switch part := item.(type) {
			case string:
				b.WriteString(part)
			case map[string]any:
				kind := asString(part["type"])
				if kind == "text" || kind == "input_text" || kind == "output_text" {
					b.WriteString(asString(part["text"]))
				}
			}
		}
		return b.String()
	case []channels.ChatMessage:
		return ""
	default:
		if object, ok := content.(map[string]any); ok {
			return asString(object["text"])
		}
		return asString(content)
	}
}

func AssistantHistory(messages []channels.ChatMessage) (text string, items []string) {
	for _, message := range messages {
		if message.Role != "assistant" {
			continue
		}
		content := MessageText(message.Content)
		if content == "" {
			continue
		}
		items = append(items, content)
		text += content
	}
	return text, items
}

func BuildConversationPayload(req channels.ChatRequest) ConversationPayload {
	messages := NormalizeMessages(req.Messages, req.Prompt)
	converted := make([]any, 0, len(messages))
	for _, message := range messages {
		converted = append(converted, map[string]any{
			"id":     newUUID(),
			"author": map[string]any{"role": firstNonEmpty(message.Role, "user")},
			"content": map[string]any{
				"content_type": "text",
				"parts":        []any{MessageText(message.Content)},
			},
		})
	}
	model := strings.TrimSpace(req.Model)
	if model == "" {
		model = "auto"
	}
	payload := ConversationPayload{
		Action:                     "next",
		Messages:                   converted,
		Model:                      model,
		ParentMessageID:            newUUID(),
		ConversationMode:           map[string]any{"kind": "primary_assistant"},
		ForceUseSSE:                true,
		HistoryAndTrainingDisabled: true,
		Suggestions:                []any{},
		SupportedEncodings:         []any{},
		SystemHints:                append([]string(nil), req.SystemHints...),
		Timezone:                   "Asia/Shanghai",
		TimezoneOffsetMin:          -480,
		VariantPurpose:             "comparison_implicit",
		WebsocketRequestID:         newUUID(),
		ClientContextualInfo: map[string]any{
			"is_dark_mode":      false,
			"time_since_loaded": 120,
			"page_height":       900,
			"page_width":        1400,
			"pixel_ratio":       2,
			"screen_height":     1440,
			"screen_width":      2560,
		},
		ThinkingEffort: strings.TrimSpace(req.ThinkingEffort),
	}
	if IsImageConversation(req) && !HasHint(payload.SystemHints, ImageHint) {
		payload.SystemHints = append(payload.SystemHints, ImageHint)
	}
	if payload.SystemHints == nil {
		payload.SystemHints = []string{}
	}
	return payload
}

func ConversationURL(req channels.ChatRequest) string {
	if IsImageConversation(req) {
		return BaseURL + ImageConversationPath
	}
	return BaseURL + TextConversationPath
}

func IsImageConversation(req channels.ChatRequest) bool {
	return isImageConversationWithModel(req, DefaultImageModelName)
}

func isImageConversationWithModel(req channels.ChatRequest, configuredImageModel string) bool {
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	switch mode {
	case ModeImage, "picture", ImageHint, "picture_v2":
		return true
	case ModeText, ModeChat, "search":
		return false
	}
	if HasHint(req.SystemHints, ImageHint) {
		return true
	}
	model := strings.ToLower(strings.TrimSpace(req.Model))
	if model == "" {
		return false
	}
	if custom := strings.ToLower(strings.TrimSpace(configuredImageModel)); custom != "" {
		if model == custom || strings.HasSuffix(model, "-"+custom) {
			return true
		}
	}
	for _, imageModel := range ImageModels {
		if model == imageModel || strings.HasSuffix(model, "-"+imageModel) {
			return true
		}
	}
	return false
}

func HasHint(hints []string, needle string) bool {
	for _, hint := range hints {
		if hint == needle {
			return true
		}
	}
	return false
}

func newUUID() string {
	var buf [16]byte
	_, _ = rand.Read(buf[:])
	buf[6] = (buf[6] & 0x0f) | 0x40
	buf[8] = (buf[8] & 0x3f) | 0x80
	hexed := hex.EncodeToString(buf[:])
	return hexed[0:8] + "-" + hexed[8:12] + "-" + hexed[12:16] + "-" + hexed[16:20] + "-" + hexed[20:]
}
