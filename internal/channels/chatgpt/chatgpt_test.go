package chatgpt

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/transport"
	"github.com/jiujiu532/jovemage/internal/usage"
)

func TestDescriptorMatchesRegistryContract(t *testing.T) {
	t.Parallel()
	got := NewDescriptor()
	if got.ID != "chatgpt" || !got.IsDefault || got.CredentialType != "token" || got.MeterKind != "quota" {
		t.Fatalf("descriptor = %+v", got)
	}
	if got.Owner != "chatgpt2api" || got.CredentialField != "access_token" || got.SettingsPanel != "chatgpt" {
		t.Fatalf("identity = %+v", got)
	}
	if got.Registerable || got.NeedsTurnstile {
		t.Fatalf("descriptor must disable registerable and turnstile: %+v", got)
	}
	for _, cap := range []string{"image", "edit"} {
		if !contains(got.Capabilities, cap) {
			t.Fatalf("missing capability %s: %v", cap, got.Capabilities)
		}
	}
	if contains(got.Capabilities, "chat") || contains(got.Capabilities, "search") || contains(got.Capabilities, "video") {
		t.Fatalf("plugin descriptor must not advertise removed chat/search/video capabilities: %v", got.Capabilities)
	}
	if len(got.ImageModels) != 1 || got.ImageModels[0] != DefaultImageModelName {
		t.Fatalf("plugin default image models must expose [%s], got: %v", DefaultImageModelName, got.ImageModels)
	}
	customDesc := (Plugin{ImageModelName: "gpt-image-3"}).Descriptor()
	if len(customDesc.ImageModels) != 1 || customDesc.ImageModels[0] != "gpt-image-3" {
		t.Fatalf("custom plugin descriptor image models = %v, want [gpt-image-3]", customDesc.ImageModels)
	}
	reg, ok := channels.Default().Get("chatgpt")
	if !ok || reg.ID != got.ID || reg.MeterKind != got.MeterKind {
		t.Fatalf("registry chatgpt = %+v", reg)
	}
	if reg.Registerable || reg.NeedsTurnstile {
		t.Fatalf("registry chatgpt must not expose registration/turnstile: %+v", reg)
	}
	if !contains(reg.Capabilities, "image") || !contains(reg.Capabilities, "edit") {
		t.Fatalf("product catalog still owns image/edit: %+v", reg.Capabilities)
	}
	pluginReg := channels.New(got)
	for _, modelID := range got.ImageModels {
		if pluginReg.ChannelForModel(modelID) != "chatgpt" {
			t.Fatalf("chatgpt model %q did not resolve to chatgpt", modelID)
		}
	}
	if pluginReg.ChannelForModel("gpt-5") != channels.UnknownID || channels.Default().ChannelForModel("gpt-5") != channels.UnknownID {
		t.Fatal("non-image models must resolve to UnknownID without falling back to chatgpt")
	}
}

func TestNormalizeCredentialAndFingerprint(t *testing.T) {
	t.Parallel()
	token := fakeJWT(map[string]any{"user_id": "user-1", "exp": 9999999999})
	cred, err := NormalizeCredential(map[string]any{
		"access_token":  token,
		"refresh_token": "rt-secret",
		"fp": map[string]any{
			"user-agent":     "UA-1",
			"oai-device-id":  "did-1",
			"oai-session-id": "sid-1",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if cred.AccessToken != token || cred.RefreshToken != "rt-secret" || cred.DeviceID != "did-1" || cred.UserAgent != "UA-1" {
		t.Fatalf("cred = %+v", cred)
	}
	if _, err := NormalizeCredential(map[string]any{}); err == nil {
		t.Fatal("empty credential must fail")
	}
	alias := TokenAlias("new-token", token)
	if ResolveAlias(token, alias) != "new-token" {
		t.Fatalf("alias = %#v", alias)
	}
}

func TestRefreshUsesFakeTransportAndFixedClientID(t *testing.T) {
	t.Parallel()
	token := fakeJWT(map[string]any{"user_id": "user-9", "exp": 9999999999})
	transportLayer := transport.NewFakeTransport(func(_ context.Context, req transport.Request) (transport.Response, error) {
		if req.URL != OAuthTokenURL {
			t.Fatalf("url = %s", req.URL)
		}
		form := string(req.Body)
		if !strings.Contains(form, "client_id="+OAuthClientID) || !strings.Contains(form, "grant_type=refresh_token") {
			t.Fatalf("form = %s", form)
		}
		if strings.Contains(form, "rt-secret") == false {
			t.Fatalf("missing refresh token")
		}
		if req.Timeout != time.Duration(OAuthTimeoutSeconds)*time.Second {
			t.Fatalf("oauth timeout = %s", req.Timeout)
		}
		if req.Headers["User-Agent"] != OAuthUserAgent {
			t.Fatalf("oauth ua = %s", req.Headers["User-Agent"])
		}
		return transport.Response{Status: 200, Body: transport.JSONBody(map[string]any{
			"access_token":  token,
			"refresh_token": "rt-rotated",
			"expires_in":    3600,
		})}, nil
	})
	result, err := Refresher{Transport: transportLayer}.Refresh(context.Background(), map[string]any{
		"refresh_token": "rt-secret",
		"access_token":  "old-token",
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.AccessToken != token || result.RefreshToken != "rt-rotated" {
		t.Fatalf("refresh = %+v", result)
	}
	diag := ClassifyHTTP(401, nil, "Bearer "+token+" refresh_token=rt-secret", "refresh failed")
	if strings.Contains(diag.Error(), token) || strings.Contains(diag.Error(), "rt-secret") {
		t.Fatalf("diagnostic leaked secrets: %s", diag.Error())
	}
}

// TestRefreshPrefersAccountClientIDAndFallsBackToDefault 验证 Minor：
// ChatGPT OAuth Refresh 优先使用账号自带 client_id，为空时回退默认 OAuthClientID。
func TestRefreshPrefersAccountClientIDAndFallsBackToDefault(t *testing.T) {
	t.Parallel()
	token := fakeJWT(map[string]any{"user_id": "user-custom-cid", "exp": 9999999999})
	var capturedClientID string
	tr := transport.NewFakeTransport(func(_ context.Context, req transport.Request) (transport.Response, error) {
		capturedClientID = req.Form.Get("client_id")
		return transport.Response{Status: 200, Body: transport.JSONBody(map[string]any{
			"access_token":  token,
			"refresh_token": "rt-next",
		})}, nil
	})

	if _, err := (Refresher{Transport: tr}).Refresh(context.Background(), map[string]any{
		"refresh_token": "rt-custom",
		"client_id":     "app_custom_client_xyz",
	}); err != nil {
		t.Fatalf("refresh with custom client_id failed: %v", err)
	}
	if capturedClientID != "app_custom_client_xyz" {
		t.Fatalf("client_id = %q, want app_custom_client_xyz", capturedClientID)
	}

	if _, err := (Refresher{Transport: tr}).Refresh(context.Background(), map[string]any{
		"refresh_token": "rt-default",
		"client_id":     "   ",
	}); err != nil {
		t.Fatalf("refresh with blank client_id failed: %v", err)
	}
	if capturedClientID != OAuthClientID {
		t.Fatalf("fallback client_id = %q, want %q", capturedClientID, OAuthClientID)
	}
}

// TestRefreshPrefersJWTClientIDAndCodexFallback 验证 OAuth 刷新优先采用账号 client_id、
// 其次解析 access_token JWT 中的 client_id，缺失时对 Codex 账号回退 CodexOAuthClientID，普通账号回退 OAuthClientID。
func TestRefreshPrefersJWTClientIDAndCodexFallback(t *testing.T) {
	t.Parallel()
	refreshedToken := fakeJWT(map[string]any{"user_id": "user-jwt-cid", "exp": 9999999999})
	var capturedClientID string
	tr := transport.NewFakeTransport(func(_ context.Context, req transport.Request) (transport.Response, error) {
		capturedClientID = req.Form.Get("client_id")
		return transport.Response{Status: 200, Body: transport.JSONBody(map[string]any{
			"access_token":  refreshedToken,
			"refresh_token": "rt-rotated",
		})}, nil
	})
	refresher := Refresher{Transport: tr}

	codexJWT := fakeJWT(map[string]any{"client_id": CodexOAuthClientID, "user_id": "u-codex"})
	customJWT := fakeJWT(map[string]any{"client_id": "app_from_jwt_claim_123", "user_id": "u-jwt"})

	// 1. 账号无显式 client_id 时，读取 access_token JWT 中的 Codex client_id
	if _, err := refresher.Refresh(context.Background(), map[string]any{
		"access_token":  codexJWT,
		"refresh_token": "rt-codex-jwt",
	}); err != nil {
		t.Fatalf("refresh with codex jwt client_id failed: %v", err)
	}
	if capturedClientID != CodexOAuthClientID {
		t.Fatalf("jwt codex client_id = %q, want %q", capturedClientID, CodexOAuthClientID)
	}

	// 2. 账号无显式 client_id 时，读取任意自定义 JWT client_id
	if _, err := refresher.Refresh(context.Background(), map[string]any{
		"access_token":  customJWT,
		"refresh_token": "rt-custom-jwt",
	}); err != nil {
		t.Fatalf("refresh with custom jwt client_id failed: %v", err)
	}
	if capturedClientID != "app_from_jwt_claim_123" {
		t.Fatalf("jwt custom client_id = %q, want app_from_jwt_claim_123", capturedClientID)
	}

	// 3. 账号显式 client_id 优先于 JWT client_id
	if _, err := refresher.Refresh(context.Background(), map[string]any{
		"client_id":     "app_account_explicit_999",
		"access_token":  codexJWT,
		"refresh_token": "rt-explicit",
	}); err != nil {
		t.Fatalf("refresh with explicit client_id failed: %v", err)
	}
	if capturedClientID != "app_account_explicit_999" {
		t.Fatalf("explicit client_id = %q, want app_account_explicit_999", capturedClientID)
	}

	// 4. 无 client_id 与 JWT client_id 但标记 is_codex=true 时回退 CodexOAuthClientID
	if _, err := refresher.Refresh(context.Background(), map[string]any{
		"is_codex":      true,
		"refresh_token": "rt-codex-flag",
	}); err != nil {
		t.Fatalf("refresh with is_codex fallback failed: %v", err)
	}
	if capturedClientID != CodexOAuthClientID {
		t.Fatalf("is_codex fallback client_id = %q, want %q", capturedClientID, CodexOAuthClientID)
	}

	// 5. 无 client_id 与 JWT client_id 但 source_type=codex 时回退 CodexOAuthClientID
	if _, err := refresher.Refresh(context.Background(), map[string]any{
		"source_type":   "codex",
		"refresh_token": "rt-codex-src",
	}); err != nil {
		t.Fatalf("refresh with source_type=codex fallback failed: %v", err)
	}
	if capturedClientID != CodexOAuthClientID {
		t.Fatalf("source_type=codex fallback client_id = %q, want %q", capturedClientID, CodexOAuthClientID)
	}

	// 6. JWT 嵌套 https://api.openai.com/auth.client_id 也应被 DecodeJWTClientID 与 Refresh 正确识别
	nestedCodexJWT := fakeJWT(map[string]any{
		"https://api.openai.com/auth": map[string]any{
			"client_id": CodexOAuthClientID,
		},
	})
	if got := DecodeJWTClientID(nestedCodexJWT); got != CodexOAuthClientID {
		t.Fatalf("DecodeJWTClientID nested auth claim = %q, want %q", got, CodexOAuthClientID)
	}
	if _, err := refresher.Refresh(context.Background(), map[string]any{
		"access_token":  nestedCodexJWT,
		"refresh_token": "rt-nested-jwt",
	}); err != nil {
		t.Fatalf("refresh with nested jwt client_id failed: %v", err)
	}
	if capturedClientID != CodexOAuthClientID {
		t.Fatalf("nested jwt client_id = %q, want %q", capturedClientID, CodexOAuthClientID)
	}
}

func TestRefreshTerminalAndRetryableErrors(t *testing.T) {
	t.Parallel()
	terminal := transport.NewFakeTransport(func(context.Context, transport.Request) (transport.Response, error) {
		return transport.Response{Status: 400, Body: []byte(`{"error":"invalid_grant","error_description":"session has ended"}`)}, nil
	})
	_, err := Refresher{Transport: terminal}.Refresh(context.Background(), map[string]any{"refresh_token": "dead"})
	var cerr *Error
	if !errors.As(err, &cerr) || !cerr.Terminal || cerr.Code != "invalid_grant" {
		t.Fatalf("terminal = %+v err=%v", cerr, err)
	}
	if Classify(err).Kind != accounts.OutcomeInvalid {
		t.Fatalf("terminal outcome = %+v", Classify(err))
	}

	retryable := transport.NewFakeTransport(func(context.Context, transport.Request) (transport.Response, error) {
		return transport.Response{Status: 429, Body: []byte(`{"error":"temporarily_unavailable"}`)}, nil
	})
	_, err = Refresher{Transport: retryable}.Refresh(context.Background(), map[string]any{"refresh_token": "live"})
	if !errors.As(err, &cerr) || cerr.Terminal || Classify(err).Kind != accounts.OutcomeUnavailable {
		t.Fatalf("retryable = %+v err=%v", cerr, err)
	}

	rateLimitedGrant := transport.NewFakeTransport(func(context.Context, transport.Request) (transport.Response, error) {
		return transport.Response{Status: 429, Body: []byte(`{"error":"invalid_grant","error_description":"session has ended"}`)}, nil
	})
	_, err = Refresher{Transport: rateLimitedGrant}.Refresh(context.Background(), map[string]any{"refresh_token": "throttled"})
	if !errors.As(err, &cerr) || cerr.Terminal {
		t.Fatalf("429 invalid_grant must stay retryable: %+v err=%v", cerr, err)
	}
	if Classify(err).Kind != accounts.OutcomeUnavailable {
		t.Fatalf("429 invalid_grant outcome = %+v", Classify(err))
	}
}

func TestIsTerminalRefreshExcludesRetryableStatuses(t *testing.T) {
	t.Parallel()
	if IsTerminalRefresh(429, "invalid_grant", "session has ended") {
		t.Fatal("429 must not be terminal")
	}
	if IsTerminalRefresh(408, "invalid_grant", "session has ended") {
		t.Fatal("408 must not be terminal")
	}
	if IsTerminalRefresh(503, "invalid_refresh_token", "") {
		t.Fatal("5xx must not be terminal")
	}
	if !IsTerminalRefresh(400, "invalid_grant", "session has ended") {
		t.Fatal("400 invalid_grant is terminal")
	}
}

func TestQuotaMeterAndProbeFourStates(t *testing.T) {
	t.Parallel()
	meter := NewQuotaMeter()
	if meter.CostOf(nil) != nil {
		t.Fatal("quota cost is unknown")
	}
	if got := meter.BalanceOf(map[string]any{"quota": 4}); got == nil || *got != 4 {
		t.Fatalf("quota = %v", got)
	}
	if meter.BalanceOf(map[string]any{"quota": 0, "image_quota_unknown": true}) != nil {
		t.Fatal("unknown image quota must not invent a balance")
	}
	probe := NewQuotaProbe(meter)
	if probe.Probe(context.Background(), map[string]any{"access_token": "tok", "quota": 3}) != channels.ProbeOK {
		t.Fatal("ok")
	}
	if probe.Probe(context.Background(), map[string]any{"access_token": "tok", "quota": 0}) != channels.ProbeExhausted {
		t.Fatal("exhausted")
	}
	if probe.Probe(context.Background(), map[string]any{}) != channels.ProbeInvalid {
		t.Fatal("invalid")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if probe.Probe(ctx, map[string]any{"access_token": "tok"}) != channels.ProbeUnreachable {
		t.Fatal("canceled probe")
	}
}

func TestHistoryReplaySkipRules(t *testing.T) {
	t.Parallel()
	events := ParseConversationPayloads([]string{
		assistantPayload("prev answer"),
		assistantPayload("new answer"),
		"[DONE]",
	}, "prev answer", []string{"prev answer"})
	if deltas := eventDeltas(events); len(deltas) != 1 || deltas[0] != "new answer" {
		t.Fatalf("deltas = %#v events=%#v", deltas, eventTypes(events))
	}

	restated := ParseConversationPayloads([]string{
		assistantPayload("same as before"),
		"[DONE]",
	}, "same as before", []string{"same as before"})
	if deltas := eventDeltas(restated); len(deltas) != 1 || deltas[0] != "same as before" {
		t.Fatalf("restated = %#v", deltas)
	}
	if !restated[len(restated)-1].Terminal {
		t.Fatal("done must be terminal")
	}

	multi := ParseConversationPayloads([]string{
		assistantPayload("first"),
		assistantPayload("second"),
		assistantPayload("third new"),
		"[DONE]",
	}, "firstsecond", []string{"first", "second"})
	if deltas := eventDeltas(multi); len(deltas) != 1 || deltas[0] != "third new" {
		t.Fatalf("multi = %#v", deltas)
	}
}

func TestImageToolEventKeepsOutputAndIgnoresUserUpload(t *testing.T) {
	t.Parallel()
	userFile := "file_00000000aaaaaaaaaaaaaaaaaaaaaaaa"
	toolFile := "file_00000000bbbbbbbbbbbbbbbbbbbbbbbb"
	payloads := []string{
		mustJSON(map[string]any{
			"conversation_id": "conv-1",
			"type":            "server_ste_metadata",
			"metadata":        map[string]any{"tool_invoked": true, "turn_use_case": "image gen"},
		}),
		mustJSON(map[string]any{
			"conversation_id": "conv-1",
			"message": map[string]any{
				"author": map[string]any{"role": "user"},
				"content": map[string]any{
					"content_type": "multimodal_text",
					"parts": []any{
						map[string]any{"content_type": "image_asset_pointer", "asset_pointer": "file-service://" + userFile},
					},
				},
			},
		}),
		mustJSON(map[string]any{
			"conversation_id": "conv-1",
			"message": map[string]any{
				"author":   map[string]any{"role": "tool"},
				"metadata": map[string]any{"async_task_type": "image_gen"},
				"content": map[string]any{
					"content_type": "multimodal_text",
					"parts": []any{
						map[string]any{"content_type": "image_asset_pointer", "asset_pointer": "file-service://" + toolFile},
						"sediment://sed-9",
					},
				},
			},
		}),
		"[DONE]",
	}
	events := ParseConversationPayloads(payloads, "", nil)
	state := LastState(events)
	if state.ConversationID != "conv-1" || state.TurnUseCase != "image gen" {
		t.Fatalf("state = %+v", state)
	}
	if contains(state.FileIDs, userFile) {
		t.Fatalf("user upload leaked into outputs: %#v", state.FileIDs)
	}
	if !contains(state.FileIDs, toolFile) || !contains(state.SedimentIDs, "sed-9") {
		t.Fatalf("missing generated ids files=%#v sediment=%#v", state.FileIDs, state.SedimentIDs)
	}
}

func TestSanitizePrivateUseAnnotations(t *testing.T) {
	t.Parallel()
	raw := "see " + string(rune(0xE200)) + "url" + string(rune(0xE202)) + "OpenAI" + string(rune(0xE202)) + "https://openai.com" + string(rune(0xE201))
	got := SanitizeOutputText(raw)
	if got != "see OpenAI (https://openai.com)" {
		t.Fatalf("sanitized = %q", got)
	}
}

func TestBuildConversationPayloadKeepsHints(t *testing.T) {
	t.Parallel()
	payload := BuildConversationPayload(channels.ChatRequest{
		Model:       "gpt-5",
		Prompt:      "hello",
		SystemHints: []string{SearchHint},
	})
	if payload.Action != "next" || payload.Model != "gpt-5" || !payload.ForceUseSSE {
		t.Fatalf("payload = %+v", payload)
	}
	if len(payload.Messages) != 1 || !HasHint(payload.SystemHints, SearchHint) {
		t.Fatalf("messages/hints = %#v %#v", payload.Messages, payload.SystemHints)
	}
}

func TestConversationPathSplitsTextAndImage(t *testing.T) {
	t.Parallel()
	textURL := ConversationURL(channels.ChatRequest{Model: "gpt-5", Prompt: "hi", Mode: ModeText})
	if !strings.HasSuffix(textURL, TextConversationPath) || strings.Contains(textURL, "/f/conversation") {
		t.Fatalf("text url = %s", textURL)
	}
	searchURL := ConversationURL(channels.ChatRequest{Model: "gpt-5", SystemHints: []string{SearchHint}})
	if !strings.HasSuffix(searchURL, TextConversationPath) {
		t.Fatalf("search url = %s", searchURL)
	}
	imageByMode := ConversationURL(channels.ChatRequest{Model: "gpt-5", Mode: ModeImage})
	if !strings.HasSuffix(imageByMode, ImageConversationPath) {
		t.Fatalf("image mode url = %s", imageByMode)
	}
	imageByHint := ConversationURL(channels.ChatRequest{SystemHints: []string{ImageHint}})
	if !strings.HasSuffix(imageByHint, ImageConversationPath) {
		t.Fatalf("picture hint url = %s", imageByHint)
	}
	imageByModel := ConversationURL(channels.ChatRequest{Model: DefaultImageModelName})
	if !strings.HasSuffix(imageByModel, ImageConversationPath) {
		t.Fatalf("image model url = %s", imageByModel)
	}

	var seen []string
	plugin := New(transport.NewFakeTransport(func(_ context.Context, req transport.Request) (transport.Response, error) {
		seen = append(seen, req.URL)
		return transport.Response{Status: 200, Stream: transport.NewPayloadStream([]string{assistantPayload("ok"), "[DONE]"})}, nil
	}))
	if _, err := plugin.Complete(context.Background(), channels.ChatRequest{AccessToken: "tok", Prompt: "hi", Model: "gpt-5"}); err != nil {
		t.Fatal(err)
	}
	if _, err := plugin.Complete(context.Background(), channels.ChatRequest{AccessToken: "tok", Prompt: "draw", Mode: ModeImage}); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 2 || !strings.HasSuffix(seen[0], TextConversationPath) || !strings.HasSuffix(seen[1], ImageConversationPath) {
		t.Fatalf("stream urls = %#v", seen)
	}
}

func TestStreamSinkReceivesDeltaBeforeDone(t *testing.T) {
	t.Parallel()
	plugin := New(transport.NewFakeTransport(func(context.Context, transport.Request) (transport.Response, error) {
		return transport.Response{Status: 200, Stream: transport.NewPayloadStream([]string{
			assistantPayload("hello world"),
			"[DONE]",
		})}, nil
	}))
	types := make([]string, 0)
	err := plugin.Stream(context.Background(), channels.ChatRequest{AccessToken: "tok", Prompt: "hi"}, func(event channels.ChatEvent) error {
		types = append(types, event.Type)
		if event.Type == EventDone && !contains(types, EventDelta) {
			t.Fatal("sink received [DONE] before delta")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(types) < 2 || types[0] != EventDelta || types[len(types)-1] != EventDone {
		t.Fatalf("sink types = %#v", types)
	}
}

func TestLastStateKeepsUnsanitizedRawText(t *testing.T) {
	t.Parallel()
	raw := "see " + string(rune(0xE200)) + "url" + string(rune(0xE202)) + "OpenAI" + string(rune(0xE202)) + "https://openai.com" + string(rune(0xE201))
	events := ParseConversationPayloads([]string{assistantPayload(raw), "[DONE]"}, "", nil)
	state := LastState(events)
	if state.RawText != raw {
		t.Fatalf("raw text = %q", state.RawText)
	}
	if state.Text != "see OpenAI (https://openai.com)" {
		t.Fatalf("sanitized text = %q", state.Text)
	}
}

func TestFakeTextStreamAndAttemptRunnerTrace(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	repo := accounts.NewMemoryRepository(accounts.AccountSnapshot{
		ID: "cg-a", AccessToken: "tok-a", SourceType: "web", ChannelID: "chatgpt", Status: accounts.StatusNormal, Quota: 8, LastRemoteChecked: now,
	})
	pool := accounts.NewPool(repo, accounts.PoolConfig{Now: func() time.Time { return now }, Concurrency: 1})
	hooks := accounts.PolicyHooks{Channel: ChannelID, Resource: "chat", Action: usage.ActionChat, Meter: NewQuotaMeter(), Ledger: usage.NewLedger()}
	plugin := New(transport.NewFakeTransport(func(_ context.Context, req transport.Request) (transport.Response, error) {
		if !strings.HasSuffix(req.URL, TextConversationPath) {
			t.Fatalf("url = %s", req.URL)
		}
		if !strings.HasPrefix(req.Headers["Authorization"], "Bearer ") {
			t.Fatalf("headers = %#v", req.Headers)
		}
		return transport.Response{Status: 200, Stream: transport.NewPayloadStream([]string{
			mustJSON(map[string]any{"conversation_id": "conv-ok", "message": map[string]any{"author": map[string]any{"role": "assistant"}, "content": map[string]any{"content_type": "text", "parts": []any{"hello world"}}}}),
			"[DONE]",
		})}, nil
	}))
	result, err := accounts.NewRunner(pool).Run(context.Background(), accounts.AttemptRequest{
		MaxAttempts: 1,
		TraceID:     "trace-cg",
		Hook:        hooks.OnEvent,
		Select:      accounts.SelectOptions{Filter: accounts.Filter{ChannelID: "chatgpt"}},
	}, func(ctx context.Context, res accounts.Reservation, account accounts.AccountSnapshot) (any, accounts.Outcome, error) {
		return plugin.AttemptChat(ctx, res, account, channels.ChatRequest{Prompt: "hi", Model: "gpt-5"})
	})
	if err != nil {
		t.Fatal(err)
	}
	chat, ok := result.Value.(channels.ChatResult)
	if !ok || chat.Text != "hello world" || chat.ConversationID != "conv-ok" {
		t.Fatalf("chat = %#v", result.Value)
	}
	if result.Outcome.UpstreamID != "conv-ok" {
		t.Fatalf("upstream = %+v", result.Outcome)
	}
	entries := hooks.Ledger.Query(usage.Query{Limit: 10})
	if len(entries) != 1 || entries[0].Channel != "chatgpt" || entries[0].TraceID != "trace-cg" || entries[0].UpstreamID != "conv-ok" {
		t.Fatalf("ledger = %+v", entries)
	}
	account, _ := repo.Get("cg-a")
	if account.Status != accounts.StatusNormal {
		t.Fatalf("plugin must not invent extra status writes beyond runner outcome: %s", account.Status)
	}
}

func TestFakeBlockedStreamDoesNotRotate(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	repo := accounts.NewMemoryRepository(
		accounts.AccountSnapshot{ID: "cg-a", AccessToken: "tok-a", SourceType: "web", ChannelID: "chatgpt", Status: accounts.StatusNormal, Quota: 8, LastRemoteChecked: now},
		accounts.AccountSnapshot{ID: "cg-b", AccessToken: "tok-b", SourceType: "web", ChannelID: "chatgpt", Status: accounts.StatusNormal, Quota: 8, LastRemoteChecked: now},
	)
	pool := accounts.NewPool(repo, accounts.PoolConfig{Now: func() time.Time { return now }, Concurrency: 1})
	plugin := New(transport.NewFakeTransport(func(context.Context, transport.Request) (transport.Response, error) {
		return transport.Response{Status: 200, Stream: transport.NewPayloadStream([]string{
			mustJSON(map[string]any{"type": "moderation", "moderation_response": map[string]any{"blocked": true}, "conversation_id": "conv-block"}),
			"[DONE]",
		})}, nil
	}))
	result, err := accounts.NewRunner(pool).Run(context.Background(), accounts.AttemptRequest{
		MaxAttempts: 3,
		Select:      accounts.SelectOptions{Filter: accounts.Filter{ChannelID: "chatgpt"}},
	}, func(ctx context.Context, res accounts.Reservation, account accounts.AccountSnapshot) (any, accounts.Outcome, error) {
		return plugin.AttemptChat(ctx, res, account, channels.ChatRequest{Prompt: "blocked"})
	})
	if err == nil || result.Attempts != 1 {
		t.Fatalf("blocked should stop: %+v err=%v", result, err)
	}
	var cerr *Error
	if !errors.As(err, &cerr) || cerr.Kind != KindBlocked {
		t.Fatalf("err=%v", err)
	}
}

func TestContextCancelStopsStream(t *testing.T) {
	t.Parallel()
	plugin := New(transport.NewFakeTransport(func(context.Context, transport.Request) (transport.Response, error) {
		return transport.Response{Status: 200, Stream: transport.NewPayloadStreamWithDelay(time.Second, []string{assistantPayload("slow"), "[DONE]"})}, nil
	}))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err := plugin.Complete(ctx, channels.ChatRequest{AccessToken: "tok", Prompt: "hi"})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cancel = %v", err)
	}
	if Classify(err).Kind != accounts.OutcomeTimeout {
		t.Fatalf("outcome = %+v", Classify(err))
	}
}

func TestHTTPStatusMapsQuotaAndAuth(t *testing.T) {
	t.Parallel()
	if HTTPStatus(QuotaError("insufficient_quota", 429)) != http.StatusTooManyRequests {
		t.Fatal("quota")
	}
	if HTTPStatus(AuthError("bad token", 401)) != http.StatusUnauthorized {
		t.Fatal("auth")
	}
	if HTTPStatus(TemporaryError("upstream", 0)) != http.StatusServiceUnavailable {
		t.Fatal("temporary")
	}
}

func assistantPayload(text string) string {
	return mustJSON(map[string]any{
		"message": map[string]any{
			"author":  map[string]any{"role": "assistant"},
			"content": map[string]any{"content_type": "text", "parts": []any{text}},
		},
	})
}

func eventDeltas(events []channels.ChatEvent) []string {
	out := make([]string, 0)
	for _, event := range events {
		if event.Type == EventDelta {
			out = append(out, event.Delta)
		}
	}
	return out
}

func eventTypes(events []channels.ChatEvent) []string {
	out := make([]string, 0, len(events))
	for _, event := range events {
		out = append(out, event.Type)
	}
	return out
}

func mustJSON(value any) string {
	raw, _ := json.Marshal(value)
	return string(raw)
}

func fakeJWT(claims map[string]any) string {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`))
	payload, _ := json.Marshal(claims)
	return header + "." + base64.RawURLEncoding.EncodeToString(payload) + ".sig"
}
