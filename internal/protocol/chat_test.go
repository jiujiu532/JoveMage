package protocol

import (
	"errors"
	"strings"
	"testing"

	"github.com/jiujiu532/jovemage/internal/channels"
)

func TestDecodeChatBodyRequiresMessagesOrPrompt(t *testing.T) {
	t.Parallel()
	if _, err := DecodeChatBody([]byte(`{"model":"gpt-5"}`)); err == nil {
		t.Fatal("expected missing messages error")
	}
	body, err := DecodeChatBody([]byte(`{"model":"gpt-5","prompt":"hi"}`))
	if err != nil {
		t.Fatal(err)
	}
	if body.Model != "gpt-5" || len(body.Messages) != 1 || body.Messages[0].Role != "user" {
		t.Fatalf("body = %+v", body)
	}
	if body.ImageRequested {
		t.Fatal("text prompt must not be treated as image")
	}
}

func TestDecodeChatBodyDetectsImageAndSystem(t *testing.T) {
	t.Parallel()
	body, err := DecodeChatBody([]byte(`{"model":"gpt-image-2","messages":[{"role":"user","content":"draw"}]}`))
	if err != nil || !body.ImageRequested {
		t.Fatalf("image model = %+v err=%v", body, err)
	}
	body, err = DecodeChatBody([]byte(`{"model":"gpt-5","modalities":["image"],"messages":[{"role":"user","content":"draw"}]}`))
	if err != nil || !body.ImageRequested {
		t.Fatalf("modalities image = %+v err=%v", body, err)
	}
	body, err = DecodeChatBody([]byte(`{"model":"gpt-5","system":"be brief","messages":[{"role":"user","content":"hi"}]}`))
	if err != nil || len(body.Messages) != 2 || body.Messages[0].Role != "system" {
		t.Fatalf("system prepend = %+v err=%v", body, err)
	}
	body, err = DecodeChatBody([]byte(`{"model":"plus-codex-gpt-image-2","messages":[{"role":"user","content":"draw"}]}`))
	if err != nil || !body.ImageRequested {
		t.Fatalf("prefixed image model = %+v err=%v", body, err)
	}
	body, err = DecodeChatBody([]byte(`{"model":"gpt-5","system_hints":["picture_v2"],"messages":[{"role":"user","content":"draw"}]}`))
	if err != nil || !body.ImageRequested {
		t.Fatalf("picture_v2 hint = %+v err=%v", body, err)
	}
	body, err = DecodeChatBody([]byte(`{"model":"gpt-5","tools":[{"type":"image_generation"}],"messages":[{"role":"user","content":"draw"}]}`))
	if err != nil || !body.ImageRequested {
		t.Fatalf("image_generation tool = %+v err=%v", body, err)
	}
}

func TestDecodeChatBodyDetectsImageContentParts(t *testing.T) {
	t.Parallel()
	imageBodies := []string{
		`{"model":"gpt-5","messages":[{"role":"user","content":[{"type":"text","text":"what is this?"},{"type":"image_url","image_url":{"url":"https://example.com/a.png"}}]}]}`,
		`{"model":"gpt-5","messages":[{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg=="}]}]}`,
		`{"model":"gpt-5","messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg=="}}]}]}`,
		`{"model":"gpt-5","messages":[{"role":"user","content":[{"type":"image_file","image_file":{"file_id":"file-abc"}}]}]}`,
		`{"model":"gpt-5","messages":[{"role":"user","content":[{"image_url":"https://example.com/b.png"}]}]}`,
	}
	for _, raw := range imageBodies {
		body, err := DecodeChatBody([]byte(raw))
		if err != nil {
			t.Fatalf("decode image part %s err=%v", raw, err)
		}
		if !body.ImageRequested {
			t.Fatalf("image content part not detected: %s", raw)
		}
	}

	textBodies := []string{
		`{"model":"gpt-5","messages":[{"role":"user","content":"describe this image"}]}`,
		`{"model":"gpt-5","messages":[{"role":"user","content":[{"type":"text","text":"plain text part"}]}]}`,
		`{"model":"gpt-5","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[{"type":"text","text":"ok"}]}]}`,
	}
	for _, raw := range textBodies {
		body, err := DecodeChatBody([]byte(raw))
		if err != nil {
			t.Fatalf("decode text body %s err=%v", raw, err)
		}
		if body.ImageRequested {
			t.Fatalf("text content must not be image: %s", raw)
		}
	}
}

func TestWriteOpenAIStreamSuccessAndEmpty(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	events := []channels.ChatEvent{
		{Type: EventDelta, Delta: "hello"},
		{Type: EventDelta, Delta: " world"},
	}
	if err := WriteOpenAIStream(&b, "gpt-5", "chatcmpl-test", 1, events, nil); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	if !strings.HasPrefix(out, ": stream-open\n\n") {
		t.Fatalf("missing stream-open: %q", out)
	}
	if !strings.Contains(out, `"role":"assistant"`) || !strings.Contains(out, `"content":"hello"`) {
		t.Fatalf("missing first chunk: %q", out)
	}
	if !strings.Contains(out, `"finish_reason":"stop"`) || !strings.HasSuffix(out, "data: [DONE]\n\n") {
		t.Fatalf("missing stop/done: %q", out)
	}

	b.Reset()
	if err := WriteOpenAIStream(&b, "gpt-5", "chatcmpl-empty", 1, nil, nil); err != nil {
		t.Fatal(err)
	}
	empty := b.String()
	if !strings.Contains(empty, `"content":""`) || !strings.Contains(empty, "[DONE]") {
		t.Fatalf("empty stream = %q", empty)
	}
}

func TestWriteOpenAIStreamMidErrorOmitsDone(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	events := []channels.ChatEvent{{Type: EventDelta, Delta: "partial"}}
	if err := WriteOpenAIStream(&b, "gpt-5", "chatcmpl-err", 1, events, errors.New("upstream mid-stream failure")); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	if strings.Contains(out, "[DONE]") {
		t.Fatalf("mid-stream error must not send [DONE]: %q", out)
	}
	if !strings.Contains(out, `"error"`) {
		t.Fatalf("missing error frame: %q", out)
	}
}

func TestWriteAnthropicStreamEventsAndMidError(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	events := []channels.ChatEvent{{Type: EventDelta, Delta: "hi"}}
	if err := WriteAnthropicStream(&b, "gpt-5", "msg_ok", events, nil); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, needle := range []string{"event: message_start", "event: content_block_start", "event: content_block_delta", "event: message_stop"} {
		if !strings.Contains(out, needle) {
			t.Fatalf("missing %s in %q", needle, out)
		}
	}
	if strings.Contains(out, "[DONE]") {
		t.Fatalf("anthropic stream must not send [DONE]: %q", out)
	}

	b.Reset()
	if err := WriteAnthropicStream(&b, "gpt-5", "msg_err", events, errors.New("upstream mid-stream failure")); err != nil {
		t.Fatal(err)
	}
	failed := b.String()
	if !strings.Contains(failed, "event: content_block_stop") || !strings.Contains(failed, "event: message_stop") || !strings.Contains(failed, "event: error") {
		t.Fatalf("missing close/error events: %q", failed)
	}
	if strings.Contains(failed, "[DONE]") {
		t.Fatalf("anthropic mid-stream error must not send [DONE]: %q", failed)
	}
	idxStop := strings.Index(failed, "event: message_stop")
	idxErr := strings.Index(failed, "event: error")
	if idxStop < 0 || idxErr < idxStop {
		t.Fatalf("error must follow message_stop: %q", failed)
	}
}

func TestOpenAIAndAnthropicJSONShapes(t *testing.T) {
	t.Parallel()
	openai := OpenAICompletion("gpt-5", "hello", "chatcmpl-x", 1)
	if openai["object"] != "chat.completion" {
		t.Fatalf("openai object = %#v", openai["object"])
	}
	choices := openai["choices"].([]any)
	message := choices[0].(map[string]any)["message"].(map[string]any)
	if message["role"] != "assistant" || message["content"] != "hello" {
		t.Fatalf("message = %#v", message)
	}
	anthropic := AnthropicMessage("gpt-5", "hello", "msg_x")
	if anthropic["type"] != "message" || anthropic["stop_reason"] != "end_turn" {
		t.Fatalf("anthropic = %#v", anthropic)
	}
}
