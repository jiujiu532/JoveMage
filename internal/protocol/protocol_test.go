package protocol

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestErrorEnvelopes(t *testing.T) {
	t.Parallel()

	// /v1/images/generations 使用标准 OpenAI 错误信封。
	images := PayloadFor("/v1/images/generations", "密钥无效或已失效，请重新登录", http.StatusUnauthorized).(map[string]any)
	errObj := images["error"].(map[string]any)
	if errObj["message"] != "密钥无效或已失效，请重新登录" {
		t.Fatalf("openai message = %#v", errObj["message"])
	}
	if errObj["type"] != "authentication_error" || errObj["code"] != "invalid_api_key" {
		t.Fatalf("openai type/code = %#v", errObj)
	}
	if _, exists := errObj["param"]; !exists {
		t.Fatal("openai envelope must include param")
	}

	// 已移除的 /v1/messages（例如命中 404 时）以及 /v1 根路径同样统一走 OpenAI 错误信封，不再返回 Anthropic 信封。
	if got := KindForPath("/v1/messages"); got != EnvelopeOpenAI {
		t.Fatalf("KindForPath(/v1/messages) = %v, want EnvelopeOpenAI", got)
	}
	if got := KindForPath("/v1"); got != EnvelopeOpenAI {
		t.Fatalf("KindForPath(/v1) = %v, want EnvelopeOpenAI", got)
	}
	removedMessages := PayloadFor("/v1/messages", "not found", http.StatusNotFound).(map[string]any)
	if _, hasTopType := removedMessages["type"]; hasTopType {
		t.Fatalf("/v1/messages must not return anthropic top-level type field: %#v", removedMessages)
	}
	msgErrObj := removedMessages["error"].(map[string]any)
	if msgErrObj["type"] != "invalid_request_error" || msgErrObj["code"] != "bad_request" || msgErrObj["message"] != "not found" {
		t.Fatalf("/v1/messages openai error = %#v", msgErrObj)
	}
	if _, exists := msgErrObj["param"]; !exists {
		t.Fatal("/v1/messages openai envelope must include param")
	}

	// 非 /v1 路径使用 FastAPI detail 信封（注意 /v10 等非 /v1 子路径同样走 detail）。
	if got := KindForPath("/v10/test"); got != EnvelopeFastAPI {
		t.Fatalf("KindForPath(/v10/test) = %v, want EnvelopeFastAPI", got)
	}
	fastapi := PayloadFor("/auth/login", map[string]any{"error": "密钥无效或已失效，请重新登录"}, http.StatusUnauthorized).(map[string]any)
	if _, ok := fastapi["detail"]; !ok {
		t.Fatalf("non-v1 must use detail envelope: %#v", fastapi)
	}

	// WriteError 按请求路径自动输出对应 JSON 响应。
	req := httptest.NewRequest(http.MethodPost, "/v1/images/edits", nil)
	rec := httptest.NewRecorder()
	WriteError(rec, req, http.StatusBadRequest, "invalid image")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("WriteError status = %d", rec.Code)
	}
}
