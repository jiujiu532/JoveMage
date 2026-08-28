package protocol

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/observability"
)

const (
	objectChatCompletion      = "chat.completion"
	objectChatCompletionChunk = "chat.completion.chunk"
	EventDelta                = "conversation.delta"
)

var shadowImageModels = []string{"gpt-image-2", "codex-gpt-image-2"}

type ChatBody struct {
	Model          string
	Prompt         string
	Messages       []channels.ChatMessage
	Stream         bool
	System         any
	ThinkingEffort string
	SystemHints    []string
	ImageRequested bool
	Raw            map[string]any
}

func DecodeChatBody(raw []byte) (ChatBody, error) {
	payload := map[string]any{}
	if len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &payload); err != nil {
			return ChatBody{}, fmt.Errorf("invalid JSON body")
		}
	}
	body := ChatBody{
		Model:          firstNonEmpty(asString(payload["model"]), "auto"),
		Prompt:         strings.TrimSpace(asString(payload["prompt"])),
		Stream:         asBool(payload["stream"]),
		System:         payload["system"],
		ThinkingEffort: thinkingEffortFrom(payload),
		SystemHints:    stringSlice(payload["system_hints"]),
		Raw:            payload,
	}
	if messages, ok := payload["messages"].([]any); ok {
		for _, item := range messages {
			object, ok := item.(map[string]any)
			if !ok {
				continue
			}
			role := strings.TrimSpace(asString(object["role"]))
			if role == "" {
				role = "user"
			}
			body.Messages = append(body.Messages, channels.ChatMessage{
				Role:    role,
				Content: object["content"],
			})
		}
	}
	if body.System != nil && strings.TrimSpace(asString(body.System)) != "" {
		body.Messages = append([]channels.ChatMessage{{
			Role:    "system",
			Content: body.System,
		}}, body.Messages...)
	}
	if len(body.Messages) == 0 && body.Prompt != "" {
		body.Messages = []channels.ChatMessage{{Role: "user", Content: body.Prompt}}
	}
	if len(body.Messages) == 0 {
		return body, fmt.Errorf("messages or prompt is required")
	}
	body.ImageRequested = isImageChatRequest(payload)
	return body, nil
}

func (b ChatBody) ChatRequest(traceID string) channels.ChatRequest {
	return channels.ChatRequest{
		Model:          b.Model,
		Messages:       append([]channels.ChatMessage(nil), b.Messages...),
		Prompt:         b.Prompt,
		SystemHints:    append([]string(nil), b.SystemHints...),
		ThinkingEffort: b.ThinkingEffort,
		TraceID:        traceID,
		Mode:           "text",
	}
}

func isImageChatRequest(payload map[string]any) bool {
	if payload == nil {
		return false
	}
	model := strings.ToLower(strings.TrimSpace(asString(payload["model"])))
	for _, imageModel := range shadowImageModels {
		if model == imageModel || strings.HasSuffix(model, "-"+imageModel) {
			return true
		}
	}
	if hasImageModality(payload["modalities"]) {
		return true
	}
	for _, hint := range stringSlice(payload["system_hints"]) {
		switch strings.ToLower(strings.TrimSpace(hint)) {
		case "picture_v2", "picture", "image":
			return true
		}
	}
	if tools, ok := payload["tools"].([]any); ok {
		for _, item := range tools {
			object, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(asString(object["type"])), "image_generation") {
				return true
			}
		}
	}
	if messagesContentHasImage(payload["messages"]) {
		return true
	}
	return false
}

// messagesContentHasImage 检查 messages 的 content 中是否包含图片 part
// （image_url / input_image / image / image_file 等常见结构）。
// 只标记是否请求图片，不下载 URL、不解码/保存 base64。
func messagesContentHasImage(value any) bool {
	items, ok := value.([]any)
	if !ok {
		return false
	}
	for _, item := range items {
		object, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if contentHasImagePart(object["content"]) {
			return true
		}
	}
	return false
}

func contentHasImagePart(content any) bool {
	switch typed := content.(type) {
	case []any:
		for _, part := range typed {
			if imageContentPart(part) {
				return true
			}
		}
	case []map[string]any:
		for _, part := range typed {
			if imageContentPart(part) {
				return true
			}
		}
	case map[string]any:
		return imageContentPart(typed)
	}
	return false
}

func imageContentPart(part any) bool {
	object, ok := part.(map[string]any)
	if !ok {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(asString(object["type"]))) {
	case "image_url", "input_image", "image", "image_file":
		return true
	}
	// 兼容省略 type 但携带 image_url/input_image 键的变体。
	if _, ok := object["image_url"]; ok {
		return true
	}
	if _, ok := object["input_image"]; ok {
		return true
	}
	return false
}

func hasImageModality(value any) bool {
	switch typed := value.(type) {
	case []any:
		for _, item := range typed {
			if strings.EqualFold(strings.TrimSpace(asString(item)), "image") {
				return true
			}
		}
	case []string:
		for _, item := range typed {
			if strings.EqualFold(strings.TrimSpace(item), "image") {
				return true
			}
		}
	}
	return false
}

func thinkingEffortFrom(payload map[string]any) string {
	if value := strings.TrimSpace(asString(payload["thinking_effort"])); value != "" {
		return value
	}
	if nested, ok := payload["reasoning"].(map[string]any); ok {
		if value := strings.TrimSpace(asString(nested["effort"])); value != "" {
			return value
		}
	}
	return ""
}

func NewCompletionID() string {
	return "chatcmpl-" + randomHex(16)
}

func NewMessageID() string {
	return "msg_" + randomHex(16)
}

func OpenAICompletionWithAnnotations(model, content string, annotations []map[string]any, completionID string, created int64) map[string]any {
	response := OpenAICompletion(model, content, completionID, created)
	if len(annotations) > 0 {
		if choices, ok := response["choices"].([]map[string]any); ok && len(choices) > 0 {
			if message, ok := choices[0]["message"].(map[string]any); ok {
				message["annotations"] = annotations
			}
		} else if choices, ok := response["choices"].([]any); ok && len(choices) > 0 {
			if choice, ok := choices[0].(map[string]any); ok {
				if message, ok := choice["message"].(map[string]any); ok {
					message["annotations"] = annotations
				}
			}
		}
	}
	return response
}

func OpenAICompletion(model, content, completionID string, created int64) map[string]any {
	if completionID == "" {
		completionID = NewCompletionID()
	}
	if created == 0 {
		created = time.Now().Unix()
	}
	return map[string]any{
		"id":      completionID,
		"object":  objectChatCompletion,
		"created": created,
		"model":   model,
		"choices": []any{
			map[string]any{
				"index": 0,
				"message": map[string]any{
					"role":    "assistant",
					"content": content,
				},
				"finish_reason": "stop",
			},
		},
		"usage": map[string]any{
			"prompt_tokens":     0,
			"completion_tokens": 0,
			"total_tokens":      0,
		},
	}
}

func OpenAIChunk(model, completionID string, created int64, delta map[string]any, finishReason any) map[string]any {
	if completionID == "" {
		completionID = NewCompletionID()
	}
	if created == 0 {
		created = time.Now().Unix()
	}
	if delta == nil {
		delta = map[string]any{}
	}
	return map[string]any{
		"id":      completionID,
		"object":  objectChatCompletionChunk,
		"created": created,
		"model":   model,
		"choices": []any{
			map[string]any{
				"index":         0,
				"delta":         delta,
				"finish_reason": finishReason,
			},
		},
	}
}

func AnthropicMessage(model, text, messageID string) map[string]any {
	if messageID == "" {
		messageID = NewMessageID()
	}
	return map[string]any{
		"id":            messageID,
		"type":          "message",
		"role":          "assistant",
		"model":         model,
		"content":       []any{map[string]any{"type": "text", "text": text}},
		"stop_reason":   "end_turn",
		"stop_sequence": nil,
		"usage":         map[string]any{"input_tokens": 0, "output_tokens": 0},
	}
}

func OpenAIStreamError(err error) map[string]any {
	return OpenAIPayload(safeErrorMessage(err), 502)
}

func AnthropicStreamError(err error) map[string]any {
	return AnthropicPayload(safeErrorMessage(err), 502)
}

func WriteOpenAIStream(w io.Writer, model, completionID string, created int64, events []channels.ChatEvent, streamErr error) error {
	enc := NewEncoder(w)
	if err := enc.Open(); err != nil {
		return err
	}
	sentRole := false
	for _, event := range events {
		if event.Type != EventDelta || event.Delta == "" {
			continue
		}
		delta := map[string]any{"content": event.Delta}
		if !sentRole {
			delta["role"] = "assistant"
			sentRole = true
		}
		if err := enc.Data(OpenAIChunk(model, completionID, created, delta, nil)); err != nil {
			return err
		}
	}
	if streamErr != nil {
		return enc.Error(OpenAIStreamError(streamErr))
	}
	if !sentRole {
		if err := enc.Data(OpenAIChunk(model, completionID, created, map[string]any{"role": "assistant", "content": ""}, nil)); err != nil {
			return err
		}
	}
	if err := enc.Data(OpenAIChunk(model, completionID, created, map[string]any{}, "stop")); err != nil {
		return err
	}
	return enc.Done()
}

func WriteAnthropicStream(w io.Writer, model, messageID string, events []channels.ChatEvent, streamErr error) error {
	enc := NewEncoder(w)
	if messageID == "" {
		messageID = NewMessageID()
	}
	if err := enc.Event("message_start", map[string]any{
		"type": "message_start",
		"message": map[string]any{
			"id":            messageID,
			"type":          "message",
			"role":          "assistant",
			"model":         model,
			"content":       []any{},
			"stop_reason":   nil,
			"stop_sequence": nil,
			"usage":         map[string]any{"input_tokens": 0, "output_tokens": 0},
		},
	}); err != nil {
		return err
	}
	if err := enc.Event("content_block_start", map[string]any{
		"type":          "content_block_start",
		"index":         0,
		"content_block": map[string]any{"type": "text", "text": ""},
	}); err != nil {
		return err
	}
	for _, event := range events {
		if event.Type != EventDelta || event.Delta == "" {
			continue
		}
		if err := enc.Event("content_block_delta", map[string]any{
			"type":  "content_block_delta",
			"index": 0,
			"delta": map[string]any{"type": "text_delta", "text": event.Delta},
		}); err != nil {
			return err
		}
	}
	if streamErr != nil {
		_ = enc.Event("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
		_ = enc.Event("message_stop", map[string]any{"type": "message_stop"})
		return enc.ErrorEvent("error", AnthropicStreamError(streamErr))
	}
	if err := enc.Event("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0}); err != nil {
		return err
	}
	if err := enc.Event("message_delta", map[string]any{
		"type":  "message_delta",
		"delta": map[string]any{"stop_reason": "end_turn", "stop_sequence": nil},
		"usage": map[string]any{"output_tokens": 0},
	}); err != nil {
		return err
	}
	return enc.Event("message_stop", map[string]any{"type": "message_stop"})
}

func CollectDeltaText(events []channels.ChatEvent) string {
	var b strings.Builder
	for _, event := range events {
		if event.Type == EventDelta {
			b.WriteString(event.Delta)
		}
	}
	if b.Len() > 0 {
		return b.String()
	}
	if len(events) == 0 {
		return ""
	}
	return events[len(events)-1].Text
}

func safeErrorMessage(err error) string {
	if err == nil {
		return "request failed"
	}
	return observability.RedactAuth(err.Error(), 300)
}

func randomHex(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return hex.EncodeToString([]byte(fmt.Sprintf("%d", time.Now().UnixNano())))
	}
	return hex.EncodeToString(buf)
}

func asString(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	default:
		return strings.TrimSpace(fmt.Sprint(typed))
	}
}

func asBool(value any) bool {
	switch typed := value.(type) {
	case bool:
		return typed
	case string:
		switch strings.ToLower(strings.TrimSpace(typed)) {
		case "1", "true", "yes", "on":
			return true
		}
	}
	return false
}

func stringSlice(value any) []string {
	items, ok := value.([]any)
	if !ok {
		if typed, ok := value.([]string); ok {
			return append([]string(nil), typed...)
		}
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		text := strings.TrimSpace(asString(item))
		if text != "" {
			out = append(out, text)
		}
	}
	return out
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}
