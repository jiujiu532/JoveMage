package protocol

import (
	"errors"
	"strings"
	"testing"
)

func TestErrorEnvelopes(t *testing.T) {
	t.Parallel()
	openai := PayloadFor("/v1/chat/completions", "密钥无效或已失效，请重新登录", 401).(map[string]any)
	errObj := openai["error"].(map[string]any)
	if errObj["message"] != "密钥无效或已失效，请重新登录" {
		t.Fatalf("openai message = %#v", errObj["message"])
	}
	if errObj["type"] != "authentication_error" || errObj["code"] != "invalid_api_key" {
		t.Fatalf("openai type/code = %#v", errObj)
	}
	if _, exists := errObj["param"]; !exists {
		t.Fatal("openai envelope must include param")
	}

	anthropic := PayloadFor("/v1/messages", "bad request", 400).(map[string]any)
	if anthropic["type"] != "error" {
		t.Fatalf("anthropic type = %#v", anthropic["type"])
	}
	nested := anthropic["error"].(map[string]any)
	if nested["type"] != "invalid_request_error" || nested["message"] != "bad request" {
		t.Fatalf("anthropic error = %#v", nested)
	}

	fastapi := PayloadFor("/auth/login", map[string]any{"error": "密钥无效或已失效，请重新登录"}, 401).(map[string]any)
	if _, ok := fastapi["detail"]; !ok {
		t.Fatalf("non-v1 must use detail envelope: %#v", fastapi)
	}
}

func TestSSESuccessIncludesDoneAndOpen(t *testing.T) {
	t.Parallel()
	out := EncodeOpenAI([]any{map[string]any{"id": "c1"}}, nil)
	if !strings.HasPrefix(out, ": stream-open\n\n") {
		t.Fatalf("missing stream-open: %q", out)
	}
	if !strings.Contains(out, "data: {\"id\":\"c1\"}\n\n") {
		t.Fatalf("missing data frame: %q", out)
	}
	if !strings.HasSuffix(out, "data: [DONE]\n\n") {
		t.Fatalf("missing [DONE]: %q", out)
	}
}

func TestSSEMidstreamErrorOmitsDone(t *testing.T) {
	t.Parallel()
	out := EncodeOpenAI([]any{map[string]any{"id": "c1"}}, errors.New("upstream mid-stream failure"))
	if strings.Contains(out, "[DONE]") {
		t.Fatalf("mid-stream error must not send [DONE]: %q", out)
	}
	if !strings.Contains(out, `"error"`) {
		t.Fatalf("missing error frame: %q", out)
	}
}
