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

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/transport"
)

// fakeSolver 返回固定 turnstile token，供本地闭环测试使用。
type fakeSolver struct {
	token string
	err   error
}

func (f fakeSolver) Solve(ctx context.Context, dx, sourceP string) (string, error) {
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if f.err != nil {
		return "", f.err
	}
	return f.token, nil
}

// fakePoW 返回固定 proof token；token 为空时使用结构合法的占位值。
type fakePoW struct {
	token string
	err   error
}

func (f fakePoW) SolveProof(ctx context.Context, seed, difficulty, userAgent string) (string, error) {
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if f.err != nil {
		return "", f.err
	}
	if f.token != "" {
		return f.token, nil
	}
	return proofTokenPrefix + "ZW5jb2RlZC1zb2x1dGlvbg", nil
}

func prepareResponse(overrides map[string]any) transport.Response {
	payload := map[string]any{
		"arkose":        map[string]any{"required": false},
		"proofofwork":   map[string]any{"required": false, "seed": "", "difficulty": ""},
		"turnstile":     map[string]any{"required": false},
		"prepare_token": "prep-token",
		"uuid":          "u-1",
	}
	for key, value := range overrides {
		payload[key] = value
	}
	return transport.Response{Status: 200, Body: transport.JSONBody(payload)}
}

func finalizeResponse(overrides map[string]any) transport.Response {
	payload := map[string]any{
		"token":    "final-token",
		"so_token": "so-token",
		"uuid":     "u-1",
	}
	for key, value := range overrides {
		payload[key] = value
	}
	return transport.Response{Status: 200, Body: transport.JSONBody(payload)}
}

// requirementsRoundTrip 组装一个同时响应 prepare/finalize 的 fake transport。
func requirementsRoundTrip(prepareResp, finalizeResp transport.Response, mutate func(*transport.Request)) *transport.FakeTransport {
	return transport.NewFakeTransport(func(_ context.Context, req transport.Request) (transport.Response, error) {
		if mutate != nil {
			mutate(&req)
		}
		switch {
		case strings.HasSuffix(req.URL, "/prepare"):
			return prepareResp, nil
		case strings.HasSuffix(req.URL, "/finalize"):
			return finalizeResp, nil
		}
		return transport.Response{Status: 404, Body: []byte(`{"error":"not found"}`)}, nil
	})
}

func TestRequirementsClientHappyPath(t *testing.T) {
	t.Parallel()
	ft := requirementsRoundTrip(prepareResponse(nil), finalizeResponse(nil), nil)
	client := NewRequirementsClient(ft, nil)
	reqs, err := client.Resolve(context.Background(), map[string]any{"access_token": "tok-1"}, Fingerprint{UserAgent: "UA-1"})
	if err != nil {
		t.Fatal(err)
	}
	if reqs.Token != "final-token" || reqs.SOToken != "so-token" || reqs.PrepareToken != "prep-token" {
		t.Fatalf("requirements = %+v", reqs)
	}
	if reqs.ProofToken != "" || reqs.TurnstileToken != "" {
		t.Fatalf("unexpected tokens = %+v", reqs)
	}

	calls := ft.Snapshot()
	if len(calls) != 2 {
		t.Fatalf("calls = %d", len(calls))
	}
	prepare := calls[0]
	if !strings.HasSuffix(prepare.URL, RequirementsPath+"/prepare") {
		t.Fatalf("prepare url = %s", prepare.URL)
	}
	if prepare.Headers["Authorization"] != "Bearer tok-1" {
		t.Fatalf("auth header = %q", prepare.Headers["Authorization"])
	}
	if prepare.Headers["User-Agent"] != "UA-1" {
		t.Fatalf("user-agent = %q", prepare.Headers["User-Agent"])
	}
	var prepareBody map[string]any
	if err := json.Unmarshal(prepare.Body, &prepareBody); err != nil {
		t.Fatal(err)
	}
	p, _ := prepareBody["p"].(string)
	if !strings.HasPrefix(p, requirementsTokenPrefix) {
		t.Fatalf("p token = %q", p)
	}

	finalize := calls[1]
	if !strings.HasSuffix(finalize.URL, RequirementsPath+"/finalize") {
		t.Fatalf("finalize url = %s", finalize.URL)
	}
	var finalizeBody map[string]any
	if err := json.Unmarshal(finalize.Body, &finalizeBody); err != nil {
		t.Fatal(err)
	}
	if finalizeBody["prepare_token"] != "prep-token" {
		t.Fatalf("finalize body = %#v", finalizeBody)
	}
	if finalizeBody["proof_token"] != "" || finalizeBody["turnstile_token"] != "" {
		t.Fatalf("finalize must send empty proof/turnstile: %#v", finalizeBody)
	}
}

func TestRequirementsClientUsesAnonPathWithoutAccessToken(t *testing.T) {
	t.Parallel()
	ft := requirementsRoundTrip(prepareResponse(nil), finalizeResponse(nil), nil)
	client := NewRequirementsClient(ft, nil)
	if _, err := client.Resolve(context.Background(), map[string]any{"email": "anon"}, Fingerprint{}); err != nil {
		t.Fatal(err)
	}
	prepare := ft.Snapshot()[0]
	if !strings.HasSuffix(prepare.URL, AnonRequirementsPath+"/prepare") {
		t.Fatalf("anon prepare url = %s", prepare.URL)
	}
	if strings.TrimSpace(prepare.Headers["Authorization"]) != "" {
		t.Fatalf("anon request must not carry Bearer: %q", prepare.Headers["Authorization"])
	}
}

func TestRequirementsClientProofOfWork(t *testing.T) {
	t.Parallel()
	prepare := prepareResponse(map[string]any{
		"proofofwork": map[string]any{"required": true, "seed": "seed-1", "difficulty": "00ff"},
	})
	ft := requirementsRoundTrip(prepare, finalizeResponse(nil), nil)
	client := NewRequirementsClient(ft, nil)
	client.PoW = SHA3PoWSolver{}
	reqs, err := client.Resolve(context.Background(), map[string]any{"access_token": "tok-1"}, Fingerprint{UserAgent: "UA-1"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(reqs.ProofToken, proofTokenPrefix) {
		t.Fatalf("proof token = %q", reqs.ProofToken)
	}
	if reqs.Token != "final-token" {
		t.Fatalf("requirements = %+v", reqs)
	}
	var finalizeBody map[string]any
	if err := json.Unmarshal(ft.Snapshot()[1].Body, &finalizeBody); err != nil {
		t.Fatal(err)
	}
	if finalizeBody["proof_token"] != reqs.ProofToken {
		t.Fatalf("finalize proof = %#v want %q", finalizeBody, reqs.ProofToken)
	}
}

func TestRequirementsClientTurnstileUsesSolver(t *testing.T) {
	t.Parallel()
	prepare := prepareResponse(map[string]any{
		"turnstile": map[string]any{"required": true, "dx": "fixture-dx"},
	})
	ft := requirementsRoundTrip(prepare, finalizeResponse(nil), nil)
	client := NewRequirementsClient(ft, fakeSolver{token: "turnstile-solved"})
	reqs, err := client.Resolve(context.Background(), map[string]any{"access_token": "tok-1"}, Fingerprint{})
	if err != nil {
		t.Fatal(err)
	}
	if reqs.TurnstileToken != "turnstile-solved" {
		t.Fatalf("turnstile = %q", reqs.TurnstileToken)
	}
	var finalizeBody map[string]any
	if err := json.Unmarshal(ft.Snapshot()[1].Body, &finalizeBody); err != nil {
		t.Fatal(err)
	}
	if finalizeBody["turnstile_token"] != "turnstile-solved" {
		t.Fatalf("finalize turnstile = %#v", finalizeBody)
	}
}

func TestRequirementsClientTurnstileWithoutSolver(t *testing.T) {
	t.Parallel()
	prepare := prepareResponse(map[string]any{
		"turnstile": map[string]any{"required": true, "dx": "fixture-dx"},
	})
	ft := requirementsRoundTrip(prepare, finalizeResponse(nil), nil)
	client := NewRequirementsClient(ft, nil) // no solver
	_, err := client.Resolve(context.Background(), map[string]any{"access_token": "tok-1"}, Fingerprint{})
	if !errors.Is(err, ErrTurnstileUnavailable) {
		t.Fatalf("err = %v, want ErrTurnstileUnavailable", err)
	}
	if len(ft.Snapshot()) != 1 {
		t.Fatalf("finalize must not be called without solver: %d calls", len(ft.Snapshot()))
	}
}

func TestRequirementsClientArkoseRequired(t *testing.T) {
	t.Parallel()
	prepare := prepareResponse(map[string]any{
		"arkose": map[string]any{"required": true},
	})
	ft := requirementsRoundTrip(prepare, finalizeResponse(nil), nil)
	client := NewRequirementsClient(ft, nil)
	_, err := client.Resolve(context.Background(), map[string]any{"access_token": "tok-1"}, Fingerprint{})
	if !errors.Is(err, ErrArkoseRequired) {
		t.Fatalf("err = %v, want ErrArkoseRequired", err)
	}
	if len(ft.Snapshot()) != 1 {
		t.Fatalf("finalize must not be called after arkose: %d calls", len(ft.Snapshot()))
	}
}

func TestRequirementsClientClassifiesPrepareHTTPErrors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		status int
		body   string
		want   Kind
		code   int
	}{
		{name: "auth", status: 401, body: `{"error":"invalid_token"}`, want: KindAuth, code: http.StatusUnauthorized},
		{name: "quota", status: 429, body: `{"error":{"type":"insufficient_quota"}}`, want: KindQuota, code: http.StatusTooManyRequests},
		{name: "upstream", status: 500, body: `{"error":"boom"}`, want: KindTemporary, code: http.StatusServiceUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ft := requirementsRoundTrip(transport.Response{Status: tc.status, Body: []byte(tc.body)}, finalizeResponse(nil), nil)
			client := NewRequirementsClient(ft, nil)
			_, err := client.Resolve(context.Background(), map[string]any{"access_token": "tok-1"}, Fingerprint{})
			if err == nil {
				t.Fatal("expected error")
			}
			var cerr *Error
			if !errors.As(err, &cerr) || cerr.Kind != tc.want {
				t.Fatalf("err = %T %v, want kind %s", err, err, tc.want)
			}
			if HTTPStatus(err) != tc.code {
				t.Fatalf("status = %d, want %d", HTTPStatus(err), tc.code)
			}
		})
	}
}

func TestRequirementsClientFinalizeMissingToken(t *testing.T) {
	t.Parallel()
	ft := requirementsRoundTrip(prepareResponse(nil), finalizeResponse(map[string]any{"token": ""}), nil)
	client := NewRequirementsClient(ft, nil)
	_, err := client.Resolve(context.Background(), map[string]any{"access_token": "tok-1"}, Fingerprint{})
	if !errors.Is(err, ErrMissingRequirementsToken) {
		t.Fatalf("err = %v, want ErrMissingRequirementsToken", err)
	}
}

func TestRequirementsClientMalformedPrepareBody(t *testing.T) {
	t.Parallel()
	ft := requirementsRoundTrip(transport.Response{Status: 200, Body: []byte("not-json")}, finalizeResponse(nil), nil)
	client := NewRequirementsClient(ft, nil)
	_, err := client.Resolve(context.Background(), map[string]any{"access_token": "tok-1"}, Fingerprint{})
	if err == nil {
		t.Fatal("expected error for malformed prepare body")
	}
	var cerr *Error
	if !errors.As(err, &cerr) || cerr.Kind != KindTemporary {
		t.Fatalf("err = %T %v", err, err)
	}
}

func TestRequirementsClientRespectsContextCancel(t *testing.T) {
	t.Parallel()
	ft := transport.NewFakeTransport(func(ctx context.Context, _ transport.Request) (transport.Response, error) {
		<-ctx.Done()
		return transport.Response{}, ctx.Err()
	})
	client := NewRequirementsClient(ft, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err := client.Resolve(ctx, map[string]any{"access_token": "tok-1"}, Fingerprint{})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want DeadlineExceeded", err)
	}
}

func TestBuildLegacyRequirementsTokenShape(t *testing.T) {
	t.Parallel()
	token := BuildLegacyRequirementsToken("UA-test", nil, "")
	if !strings.HasPrefix(token, requirementsTokenPrefix) {
		t.Fatalf("token = %q", token)
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(token, requirementsTokenPrefix))
	if err != nil {
		t.Fatal(err)
	}
	var config []any
	if err := json.Unmarshal(raw, &config); err != nil {
		t.Fatalf("p token payload is not a JSON array: %v", err)
	}
	if len(config) != 25 {
		t.Fatalf("config length = %d, want 25", len(config))
	}
}

func TestSHA3PoWSolverSolvesLocalDifficulty(t *testing.T) {
	t.Parallel()
	token, err := SHA3PoWSolver{}.SolveProof(context.Background(), "seed-fixture", "00ff", "UA-test")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(token, proofTokenPrefix) {
		t.Fatalf("proof token = %q", token)
	}
}

func TestRequirementsClientDoesNotLeakCredentials(t *testing.T) {
	t.Parallel()
	secret := "tok-super-secret-123"
	ft := requirementsRoundTrip(transport.Response{Status: 500, Body: []byte(`{"error":"Bearer ` + secret + ` leaked"}`)}, finalizeResponse(nil), nil)
	client := NewRequirementsClient(ft, nil)
	_, err := client.Resolve(context.Background(), map[string]any{"access_token": secret}, Fingerprint{})
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("error leaked credential: %v", err)
	}
}

// arkoseResolver 模拟上游要求 arkose 的 resolver，验证对话 client 不会吞掉该错误。
type arkoseResolver struct{}

func (arkoseResolver) Resolve(context.Context, map[string]any, Fingerprint) (Requirements, error) {
	return Requirements{}, ErrArkoseRequired
}

func TestClientPropagatesArkoseRequired(t *testing.T) {
	t.Parallel()
	ft := transport.NewFakeTransport(func(context.Context, transport.Request) (transport.Response, error) {
		t.Fatal("transport must not be called when requirements resolution fails")
		return transport.Response{}, nil
	})
	client := Client{Transport: ft, Requirements: arkoseResolver{}}
	_, err := client.Complete(context.Background(), channels.ChatRequest{AccessToken: "tok-1", Prompt: "hi"})
	if !errors.Is(err, ErrArkoseRequired) {
		t.Fatalf("err = %v, want ErrArkoseRequired", err)
	}
}
