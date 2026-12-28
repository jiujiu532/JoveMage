package observability

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRedactAuthMasksSecrets(t *testing.T) {
	t.Parallel()
	input := strings.Join([]string{
		`access_token=eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.aaa.bbb`,
		`Authorization: Bearer abcdef`,
		`sk-abcdefghijklmnopqrstuvwxyz`,
		`https://proxyuser:hunter2@proxy.example/path`,
		`http://singletokensecret@proxy.example:8080`,
		`http://emptysecret:@proxy.example:8080`,
		`http://:onlypasssecret@proxy.example:8080`,
		`socks4://s4user:s4pass@10.0.0.1:1080`,
		`?api_key=secret-value`,
		`password: hunter2`,
	}, " ")
	got := RedactAuth(input, 1000)
	for _, leak := range []string{
		"abcdef", "proxyuser", "hunter2", "singletokensecret",
		"emptysecret", "onlypasssecret", "s4user", "s4pass",
		"secret-value", "abcdefghijklmnopqrstuvwxyz",
	} {
		if strings.Contains(got, leak) {
			t.Fatalf("secret %q leaked in %q", leak, got)
		}
	}
	if !strings.Contains(got, "[REDACTED]") {
		t.Fatalf("expected redaction marker, got %q", got)
	}
}

func TestSanitizeMasksBase64AndTokens(t *testing.T) {
	t.Parallel()
	payload := map[string]any{
		"event":    "image_result",
		"token":    "abcdefghijklmnopqrstuvwxyz",
		"b64_json": strings.Repeat("A", 80) + "==",
		"prompt":   "data:image/png;base64," + strings.Repeat("B", 64),
	}
	got := SanitizeValue(payload).(map[string]any)
	if got["token"] != "abcdefghij..." {
		t.Fatalf("token mask = %#v", got["token"])
	}
	if strings.Contains(got["b64_json"].(string), strings.Repeat("A", 80)) {
		t.Fatalf("b64 leaked: %#v", got["b64_json"])
	}
	if strings.Contains(got["prompt"].(string), strings.Repeat("B", 64)) {
		t.Fatalf("data url leaked: %#v", got["prompt"])
	}
}

func TestSanitizeMasksBareBase64(t *testing.T) {
	t.Parallel()
	bare := strings.Repeat("/v7+", 16) // 64 bytes, contains +/, valid base64
	got := SanitizeValue(bare).(string)
	if strings.Contains(got, bare) {
		t.Fatalf("bare base64 leaked: %q", got)
	}
	if !strings.Contains(got, "base64 len=") {
		t.Fatalf("expected base64 mask, got %q", got)
	}

	nested := SanitizeValue(map[string]any{"note": bare}).(map[string]any)
	if strings.Contains(nested["note"].(string), bare) {
		t.Fatalf("nested bare base64 leaked: %#v", nested["note"])
	}

	short := strings.Repeat("A", 32) + "=="
	if SanitizeValue(short).(string) != short {
		t.Fatalf("short non-matching string should stay: %q", SanitizeValue(short))
	}
	alpha := strings.Repeat("Ab", 40)
	if SanitizeValue(alpha).(string) != alpha {
		t.Fatalf("alphanumeric without +/= should stay: %q", SanitizeValue(alpha))
	}
}

func TestLoggerRingAndRedaction(t *testing.T) {
	logger := NewLogger([]string{"info", "warning", "error"})
	logger.capacity = 2
	logger.Info(map[string]any{"event": "first", "token": "super-secret-token"})
	logger.Info("second")
	logger.Info("third")
	logger.Debug("should-be-filtered")
	records := logger.Records(10)
	if len(records) != 2 {
		t.Fatalf("records = %#v", records)
	}
	if records[0].Message != "third" || records[1].Message != "second" {
		t.Fatalf("ring order = %#v", records)
	}
	logger.SetLevels([]string{"info"})
	logger.Info(`Bearer sk-abcdefghijklmnopqrstuvwxyz`)
	latest := logger.Records(1)
	if strings.Contains(latest[0].Message, "sk-abcdefghijklmnopqrstuvwxyz") {
		t.Fatalf("logger leaked key: %#v", latest[0])
	}
}

func TestCallRecorderCompletesOnce(t *testing.T) {
	recorder := NewCallRecorder()
	started, _ := recorder.Start(context.Background(), CallInfo{Endpoint: "/v1/chat/completions", ChannelID: "chatgpt"})
	started.Complete(200, nil)
	started.Complete(500, context.Canceled)
	snap := recorder.Snapshot()
	if len(snap) != 1 || snap[0].Status != 200 || snap[0].ChannelID != "chatgpt" {
		t.Fatalf("snapshot = %#v", snap)
	}
	if snap[0].Error != "" {
		t.Fatalf("second Complete must not overwrite: %#v", snap[0])
	}
}

func TestCallRecorderStartSetsTime(t *testing.T) {
	recorder := NewCallRecorder()
	started, _ := recorder.Start(context.Background(), CallInfo{CallID: "call-t", Endpoint: "/v1/chat/completions"})
	started.Complete(200, nil)
	started, _ = recorder.Start(context.Background(), CallInfo{CallID: "call-e", Time: "2026-08-26 12:00:00", Endpoint: "/v1/chat/completions"})
	started.Complete(200, nil)
	snap := recorder.Snapshot()
	if len(snap) != 2 {
		t.Fatalf("snapshot = %#v", snap)
	}
	if snap[0].Time == "" {
		t.Fatalf("Start must auto-fill timestamp, got %#v", snap[0])
	}
	if snap[1].Time != "2026-08-26 12:00:00" {
		t.Fatalf("explicit Time must be preserved, got %#v", snap[1])
	}
}

func TestSanitizeIDAcceptsSafeOpaqueFormat(t *testing.T) {
	t.Parallel()
	for _, value := range []string{
		"abc-123",
		"req_abc_123",
		strings.Repeat("a", maxRequestIDLength),
		"  trimmed-value  ",
	} {
		if got := sanitizeID(value); got == "" {
			t.Fatalf("sanitizeID(%q) should be accepted", value)
		}
	}
}

func TestSanitizeIDRejectsCredentialsAndInjection(t *testing.T) {
	t.Parallel()
	for _, value := range []string{
		"",
		"   ",
		strings.Repeat("a", maxRequestIDLength+1),
		"Bearer abcdef",
		"bearer token-value",
		"eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.aaa.bbb",
		"req-id\r\nX-Injected: 1",
		"req-id\nX-Injected: 1",
		"space in id",
		"dot.value",
		"slash/id",
		"query?x=1",
	} {
		if got := sanitizeID(value); got != "" {
			t.Fatalf("sanitizeID(%q) must be rejected, got %q", value, got)
		}
	}
}

func TestIDsFromRequestSanitizesInvalidHeaders(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	req.Header.Set(RequestIDHeader, "Bearer sk-secret")
	req.Header.Set(TraceIDHeader, "eyJhbGciOiJIUzI1NiJ9.aaa.bbb")
	requestID, traceID := IDsFromRequest(req)
	if requestID == "" || strings.Contains(requestID, "sk-secret") {
		t.Fatalf("invalid request id must be regenerated, got %q", requestID)
	}
	if traceID != requestID {
		t.Fatalf("invalid trace id must fall back to request id, got %q", traceID)
	}
}

func TestIDsFromRequestPreservesValidOpaqueIDs(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	req.Header.Set(RequestIDHeader, "req-valid-123")
	req.Header.Set(TraceIDHeader, "trace_valid_456")
	requestID, traceID := IDsFromRequest(req)
	if requestID != "req-valid-123" || traceID != "trace_valid_456" {
		t.Fatalf("valid ids must be preserved: %q %q", requestID, traceID)
	}
}
