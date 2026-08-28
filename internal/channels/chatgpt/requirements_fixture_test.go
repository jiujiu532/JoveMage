package chatgpt

// requirements/sentinel/PoW/Turnstile 边界的本地闭环测试。
//
// 本文件把 `RequirementsClient` 经 loopback `fixtureTransport` 打到
// `scripts/chatgpt_upstream_fixture.py` 的 requirements 端点，覆盖
// prepare→(PoW/Turnstile)→finalize 的完整流程；`req_proof` 场景由 fixture 用
// SHA3-512 重算 proof token 有效性，形成真正的 Go 生成 / Python 校验闭环。
//
// 约束：只使用 loopback Python HTTP fixture（子进程）+ 真实 loopback HTTP；
// 不访问真实外网；不运行 Docker/数据库；不修改产品代码。找不到 python 时
// 相关用例会 `t.Skip`。

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jiujiu532/jovemage/internal/transport"
)

func requirementsFixtureClient(t *testing.T, scenario string, solver SolverPort) *RequirementsClient {
	t.Helper()
	f := startFixture(t, "text_ok")
	client := NewRequirementsClient(newFixtureTransport(f, scenario), solver)
	client.PoW = SHA3PoWSolver{}
	return client
}

func TestRequirementsAgainstFixtureHappyPath(t *testing.T) {
	client := requirementsFixtureClient(t, "req_ok", nil)
	reqs, err := client.Resolve(context.Background(), map[string]any{"access_token": "fixture-token"}, Fingerprint{UserAgent: "UA-fixture"})
	if err != nil {
		t.Fatal(err)
	}
	if reqs.Token != "fixture-sentinel-token" {
		t.Fatalf("token = %q", reqs.Token)
	}
	if reqs.PrepareToken != "fixture-prepare-token" {
		t.Fatalf("prepare token = %q", reqs.PrepareToken)
	}
	if reqs.ProofToken != "" || reqs.TurnstileToken != "" {
		t.Fatalf("unexpected challenge tokens = %+v", reqs)
	}
}

func TestRequirementsAgainstFixtureProofOfWork(t *testing.T) {
	client := requirementsFixtureClient(t, "req_proof", nil)
	reqs, err := client.Resolve(context.Background(), map[string]any{"access_token": "fixture-token"}, Fingerprint{UserAgent: "UA-fixture"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(reqs.ProofToken, proofTokenPrefix) || reqs.ProofToken == proofTokenPrefix {
		t.Fatalf("proof token = %q", reqs.ProofToken)
	}
	if reqs.Token != "fixture-sentinel-token-proof" {
		t.Fatalf("token = %q", reqs.Token)
	}
}

func TestRequirementsAgainstFixtureTurnstileUsesSolver(t *testing.T) {
	client := requirementsFixtureClient(t, "req_turnstile", fakeSolver{token: "fake-turnstile"})
	reqs, err := client.Resolve(context.Background(), map[string]any{"access_token": "fixture-token"}, Fingerprint{})
	if err != nil {
		t.Fatal(err)
	}
	if reqs.TurnstileToken != "fake-turnstile" {
		t.Fatalf("turnstile = %q", reqs.TurnstileToken)
	}
	if reqs.Token != "fixture-sentinel-token-turnstile" {
		t.Fatalf("token = %q", reqs.Token)
	}
}

func TestRequirementsAgainstFixtureTurnstileWithoutSolver(t *testing.T) {
	client := requirementsFixtureClient(t, "req_turnstile", nil)
	_, err := client.Resolve(context.Background(), map[string]any{"access_token": "fixture-token"}, Fingerprint{})
	if !errors.Is(err, ErrTurnstileUnavailable) {
		t.Fatalf("err = %v, want ErrTurnstileUnavailable", err)
	}
}

func TestRequirementsAgainstFixtureArkose(t *testing.T) {
	client := requirementsFixtureClient(t, "req_arkose", nil)
	_, err := client.Resolve(context.Background(), map[string]any{"access_token": "fixture-token"}, Fingerprint{})
	if !errors.Is(err, ErrArkoseRequired) {
		t.Fatalf("err = %v, want ErrArkoseRequired", err)
	}
}

func TestRequirementsAgainstFixturePrepareErrors(t *testing.T) {
	cases := []struct {
		scenario string
		want     Kind
		code     int
	}{
		{scenario: "req_prepare_401", want: KindAuth, code: http.StatusUnauthorized},
		{scenario: "req_prepare_429", want: KindQuota, code: http.StatusTooManyRequests},
		{scenario: "req_prepare_500", want: KindTemporary, code: http.StatusServiceUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.scenario, func(t *testing.T) {
			client := requirementsFixtureClient(t, tc.scenario, nil)
			_, err := client.Resolve(context.Background(), map[string]any{"access_token": "fixture-token"}, Fingerprint{})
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

func TestRequirementsAgainstFixtureFinalizeErrors(t *testing.T) {
	client := requirementsFixtureClient(t, "req_finalize_500", nil)
	_, err := client.Resolve(context.Background(), map[string]any{"access_token": "fixture-token"}, Fingerprint{})
	var cerr *Error
	if !errors.As(err, &cerr) || cerr.Kind != KindTemporary {
		t.Fatalf("err = %T %v, want KindTemporary", err, err)
	}
	if HTTPStatus(err) != http.StatusServiceUnavailable {
		t.Fatalf("status = %d", HTTPStatus(err))
	}
}

func TestRequirementsAgainstFixtureMissingToken(t *testing.T) {
	client := requirementsFixtureClient(t, "req_missing_token", nil)
	_, err := client.Resolve(context.Background(), map[string]any{"access_token": "fixture-token"}, Fingerprint{})
	if !errors.Is(err, ErrMissingRequirementsToken) {
		t.Fatalf("err = %v, want ErrMissingRequirementsToken", err)
	}
}

func TestRequirementsAgainstFixtureMalformedPrepare(t *testing.T) {
	client := requirementsFixtureClient(t, "req_malformed", nil)
	_, err := client.Resolve(context.Background(), map[string]any{"access_token": "fixture-token"}, Fingerprint{})
	if err == nil {
		t.Fatal("expected malformed response error")
	}
	var cerr *Error
	if !errors.As(err, &cerr) || cerr.Kind != KindTemporary {
		t.Fatalf("err = %T %v, want KindTemporary", err, err)
	}
}

func TestRequirementsAgainstFixtureAnonPath(t *testing.T) {
	client := requirementsFixtureClient(t, "req_ok", nil)
	reqs, err := client.Resolve(context.Background(), map[string]any{"email": "anon@example.com"}, Fingerprint{})
	if err != nil {
		t.Fatal(err)
	}
	if reqs.Token != "fixture-sentinel-token" {
		t.Fatalf("token = %q", reqs.Token)
	}
}

func TestRequirementsClientWiresHeadersIntoConversation(t *testing.T) {
	reqs := Requirements{
		Token:          "tok-req",
		ProofToken:     "tok-proof",
		TurnstileToken: "tok-turnstile",
		SOToken:        "tok-so",
	}
	headers := ConversationHeaders(reqs, map[string]string{"Authorization": "Bearer abc"})
	for key, want := range map[string]string{
		"OpenAI-Sentinel-Chat-Requirements-Token": "tok-req",
		"OpenAI-Sentinel-Proof-Token":             "tok-proof",
		"OpenAI-Sentinel-Turnstile-Token":         "tok-turnstile",
		"OpenAI-Sentinel-SO-Token":                "tok-so",
		"Authorization":                           "Bearer abc",
	} {
		if headers[key] != want {
			t.Fatalf("header %s = %q, want %q", key, headers[key], want)
		}
	}
}

// 确保 RequirementsClient 满足 RequirementsPort。
var _ RequirementsPort = (*RequirementsClient)(nil)

// transport 断言：fixtureTransport 来自 fixture_parity_test.go（同包）。
var _ transport.Transport = (*fixtureTransport)(nil)
