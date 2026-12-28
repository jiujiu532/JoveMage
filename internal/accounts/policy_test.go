package accounts

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/policy"
	"github.com/jiujiu532/jovemage/internal/usage"
)

func TestPolicyHooksObserveWithoutMutatingPool(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	repo := NewMemoryRepository(
		AccountSnapshot{ID: "ff", AccessToken: "ff", SourceType: "vivify", ChannelID: "vivify", Status: StatusNormal, Quota: 4, LastRemoteChecked: now, Fields: map[string]any{"remaining_credits": 4}},
	)
	pool := NewPool(repo, PoolConfig{Now: func() time.Time { return now }, Concurrency: 1, NewID: sequentialID()})
	hooks := PolicyHooks{
		Channel:  "vivify",
		Resource: "image",
		Action:   usage.ActionImage,
		Meter:    channels.NewCreditsMeter(),
		Probe:    channels.NewCreditsProbe(channels.NewCreditsMeter()),
		Circuit:  policy.NewCircuitBreaker(policy.CircuitConfig{FailureThreshold: 2, Cooldown: time.Minute, Now: func() time.Time { return now }}),
		Ledger:   usage.NewLedger(),
	}

	before, _ := repo.Get("ff")
	if outcome := hooks.Probe.Probe(context.Background(), before.ProbeView()); outcome != channels.ProbeOK {
		t.Fatalf("probe = %s", outcome)
	}
	afterProbe, _ := repo.Get("ff")
	if afterProbe.Status != StatusNormal || afterProbe.Quota != 4 {
		t.Fatalf("probe mutated pool: %+v", afterProbe)
	}
	if !hooks.CanAfford(before, nil) {
		t.Fatal("unknown cost must pass")
	}
	if hooks.CanAfford(before, 9) {
		t.Fatal("4 credits cannot afford 9")
	}

	runner := NewRunner(pool)
	_, err := runner.Run(context.Background(), AttemptRequest{
		MaxAttempts: 1,
		TraceID:     "trace-ff-1",
		Hook:        hooks.OnEvent,
		Select:      SelectOptions{Filter: Filter{ChannelID: "vivify", SourceType: "vivify"}},
	}, func(context.Context, Reservation, AccountSnapshot) (any, Outcome, error) {
		return nil, ClassifyMeterError(hooks.Meter, errors.New("taste_exhausted")), nil
	})
	if err == nil {
		t.Fatal("expected exhausted")
	}
	account, _ := repo.Get("ff")
	if account.Status != StatusLimited {
		t.Fatalf("runner still owns exhausted transition, status=%s", account.Status)
	}
	// 单账号额度耗尽属于业务余额状态，不应误触发渠道级传输熔断器。
	if hooks.Circuit.Status("vivify", "image").FailCount != 0 {
		t.Fatalf("quota exhausted must not increment channel circuit fail count: %+v", hooks.Circuit.Status("vivify", "image"))
	}
	got := hooks.Ledger.Query(usage.Query{Limit: 10})
	if len(got) != 1 || got[0].Action != usage.ActionImage || got[0].Result != usage.ResultFailed {
		t.Fatalf("ledger = %+v", got)
	}
	if got[0].TraceID != "trace-ff-1" || got[0].AccountID == got[0].TraceID {
		t.Fatalf("trace must not be account id: %+v", got[0])
	}
	if got[0].ElapsedMS == nil {
		t.Fatalf("elapsed must be forwarded: %+v", got[0])
	}

	hooks.OnEvent(AttemptEvent{Stage: "complete", Kind: OutcomeUnavailable, AccountID: "ff", TraceID: "trace-ff-1", Attempt: 2, Failure: FailureUpstream})
	if hooks.Circuit.Status("vivify", "image").FailCount != 1 || hooks.CircuitOpen() {
		t.Fatalf("first transport failure should increment failCount to 1 without opening: %+v", hooks.Circuit.Status("vivify", "image"))
	}
	hooks.OnEvent(AttemptEvent{Stage: "complete", Kind: OutcomeUnavailable, AccountID: "ff", TraceID: "trace-ff-1", Attempt: 3, Failure: FailureUpstream})
	if !hooks.CircuitOpen() {
		t.Fatal("second transport failure should open circuit")
	}
	entries := hooks.Ledger.Query(usage.Query{Limit: 10})
	sawCircuit := false
	for _, entry := range entries {
		if entry.Action == usage.ActionCircuit && entry.Result == usage.ResultOpen && entry.TraceID == "trace-ff-1" {
			sawCircuit = true
			break
		}
	}
	if !sawCircuit {
		t.Fatalf("circuit ledger missing open event: %+v", entries)
	}
}

func TestPolicyHooksTraceIDsDoNotCollideOnSameAccount(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	repo := NewMemoryRepository(
		AccountSnapshot{ID: "shared", AccessToken: "shared", SourceType: "vivify", ChannelID: "vivify", Status: StatusNormal, Quota: 9, LastRemoteChecked: now, Fields: map[string]any{"remaining_credits": 9}},
	)
	pool := NewPool(repo, PoolConfig{Now: func() time.Time { return now }, Concurrency: 1, NewID: sequentialID()})
	hooks := PolicyHooks{Channel: "vivify", Resource: "image", Action: usage.ActionImage, Ledger: usage.NewLedger()}
	runner := NewRunner(pool)

	for _, trace := range []string{"trace-a", "trace-b"} {
		result, err := runner.Run(context.Background(), AttemptRequest{
			MaxAttempts: 1,
			TraceID:     trace,
			Hook:        hooks.OnEvent,
			Select:      SelectOptions{Filter: Filter{ChannelID: "vivify", SourceType: "vivify"}},
		}, func(context.Context, Reservation, AccountSnapshot) (any, Outcome, error) {
			return "ok", SuccessOutcome(), nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if result.TraceID != trace || result.AccountID != "shared" {
			t.Fatalf("result identity = %+v", result)
		}
	}

	a := hooks.Ledger.Query(usage.Query{TraceID: "trace-a", Limit: 10})
	b := hooks.Ledger.Query(usage.Query{TraceID: "trace-b", Limit: 10})
	if len(a) != 1 || len(b) != 1 {
		t.Fatalf("split = a:%d b:%d", len(a), len(b))
	}
	if a[0].AccountID != "shared" || b[0].AccountID != "shared" {
		t.Fatal("same account")
	}
	if a[0].TraceID == b[0].TraceID {
		t.Fatal("traces collided")
	}

	hooks.OnEvent(AttemptEvent{Stage: "complete", Kind: OutcomeSuccess, AccountID: "shared", Attempt: 3})
	all := hooks.Ledger.Query(usage.Query{Limit: 10})
	if len(all) != 3 {
		t.Fatalf("expected generated unique trace, got %#v", all)
	}
	ids := map[string]struct{}{}
	for _, item := range all {
		ids[item.TraceID] = struct{}{}
		if item.TraceID == "" || item.TraceID == "attempt" || item.TraceID == "shared" {
			t.Fatalf("blank traces must get unique ids, got %q", item.TraceID)
		}
	}
	if len(ids) != 3 {
		t.Fatalf("unique traces = %#v", ids)
	}
}

func TestClientCancelOverridesUpstreamAndReleasesProbe(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	repo := NewMemoryRepository(AccountSnapshot{ID: "one", AccessToken: "one", Status: StatusNormal, Quota: 3, LastRemoteChecked: now})
	pool := NewPool(repo, PoolConfig{Now: func() time.Time { return now }, Concurrency: 1, NewID: sequentialID()})
	breaker := policy.NewCircuitBreaker(policy.CircuitConfig{FailureThreshold: 1, Cooldown: time.Minute, Now: func() time.Time { return now }})
	breaker.RecordFailure("vivify", "image")
	now = now.Add(time.Minute)
	if !breaker.Allow("vivify", "image") {
		t.Fatal("hold half-open probe")
	}
	hooks := PolicyHooks{Channel: "vivify", Resource: "image", Circuit: breaker, Ledger: usage.NewLedger()}
	ctx, cancel := context.WithCancel(context.Background())
	entered := make(chan struct{})
	errCh := make(chan error, 1)
	go func() {
		_, err := NewRunner(pool).Run(ctx, AttemptRequest{MaxAttempts: 1, TraceID: "client-cancel", Hook: hooks.OnEvent}, func(ctx context.Context, _ Reservation, _ AccountSnapshot) (any, Outcome, error) {
			close(entered)
			<-ctx.Done()
			return nil, UnavailableOutcome("upstream 502"), errors.New("upstream 502")
		})
		errCh <- err
	}()
	<-entered
	cancel()
	err := <-errCh
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("client cancel must win over upstream, err=%v", err)
	}
	account, _ := repo.Get("one")
	if account.Fields["last_remote_check_result"] != nil {
		t.Fatalf("client cancel must not write last_remote_check_result: %+v", account.Fields)
	}
	if breaker.Status("vivify", "image").FailCount != 1 {
		t.Fatalf("cancel must not increment failCount: %+v", breaker.Status("vivify", "image"))
	}
	if breaker.Status("vivify", "image").ProbeHeld {
		t.Fatal("cancel must ReleaseProbe")
	}
}

func TestClientTimeoutDoesNotWriteAccountTransition(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	repo := NewMemoryRepository(AccountSnapshot{ID: "one", AccessToken: "one", Status: StatusNormal, Quota: 3, LastRemoteChecked: now})
	pool := NewPool(repo, PoolConfig{Now: func() time.Time { return now }, Concurrency: 1, NewID: sequentialID()})
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Millisecond)
	defer cancel()
	_, err := NewRunner(pool).Run(ctx, AttemptRequest{MaxAttempts: 1}, func(ctx context.Context, _ Reservation, _ AccountSnapshot) (any, Outcome, error) {
		<-ctx.Done()
		return nil, UnavailableOutcome("upstream boom"), errors.New("upstream boom")
	})
	if err == nil {
		t.Fatal("expected timeout/cancel")
	}
	account, _ := repo.Get("one")
	if account.Fields["last_remote_check_result"] != nil {
		t.Fatalf("client timeout must not write last_remote_check_result: %+v", account.Fields)
	}
	if account.Status != StatusNormal {
		t.Fatalf("status mutated: %s", account.Status)
	}
}

func TestClientTimeoutDoesNotTripCircuitButUpstreamTimeoutDoes(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	breaker := policy.NewCircuitBreaker(policy.CircuitConfig{FailureThreshold: 1, Cooldown: time.Minute, Now: func() time.Time { return now }})
	hooks := PolicyHooks{Channel: "vivify", Resource: "image", Circuit: breaker, Ledger: usage.NewLedger()}

	hooks.OnEvent(AttemptEvent{Stage: "complete", Kind: OutcomeTimeout, TraceID: "client-1", AccountID: "ff", Failure: FailureClient})
	if hooks.CircuitOpen() || breaker.Status("vivify", "image").FailCount != 0 {
		t.Fatalf("client timeout must not count: %+v", breaker.Status("vivify", "image"))
	}
	hooks.OnEvent(AttemptEvent{Stage: "cancel", Kind: OutcomeCanceled, TraceID: "client-2", AccountID: "ff", Failure: FailureClient})
	if breaker.Status("vivify", "image").FailCount != 0 {
		t.Fatal("client cancel must not count")
	}
	hooks.OnEvent(AttemptEvent{Stage: "complete", Kind: OutcomeTimeout, TraceID: "up-1", AccountID: "ff", Failure: FailureUpstream, Elapsed: 12 * time.Millisecond})
	if !hooks.CircuitOpen() {
		t.Fatal("upstream timeout must trip circuit")
	}
	entries := hooks.Ledger.Query(usage.Query{TraceID: "up-1", Limit: 10})
	if len(entries) == 0 {
		t.Fatal("upstream timeout still records usage")
	}
}

func TestMeterViewDoesNotInventCreditsFromZeroQuota(t *testing.T) {
	meter := channels.NewCreditsMeter()
	plain := AccountSnapshot{ID: "web", AccessToken: "tok", Status: StatusNormal, Quota: 0}
	view := plain.MeterView()
	if _, ok := view["remaining_credits"]; ok {
		t.Fatalf("must not invent remaining_credits: %#v", view)
	}
	if _, ok := view["quota"]; ok {
		t.Fatalf("must not invent quota: %#v", view)
	}
	if !meter.CanAfford(view, channels.IntPtr(6)) {
		t.Fatal("missing credits fields must pass through")
	}

	credits := AccountSnapshot{
		ID:          "ff",
		AccessToken: "tok",
		Status:      StatusNormal,
		Quota:       0,
		Fields:      map[string]any{"remaining_credits": 0},
	}
	if meter.CanAfford(credits.MeterView(), channels.IntPtr(1)) {
		t.Fatal("explicit zero credits must reject known cost")
	}

	chatgpt := AccountSnapshot{
		ID:          "web",
		AccessToken: "tok",
		SourceType:  "web",
		Status:      StatusNormal,
		Quota:       0,
		Fields:      map[string]any{"quota": 0, "source_type": "web"},
	}
	view = chatgpt.MeterView()
	if _, ok := view["quota"]; ok {
		t.Fatalf("chatgpt quota must not be exposed as credits: %#v", view)
	}
	if !meter.CanAfford(view, channels.IntPtr(6)) {
		t.Fatal("chatgpt quota must not be treated as credits")
	}
}

func TestMeterViewStripsSecretsAndProviderViewKeepsOnlyRequiredFields(t *testing.T) {
	t.Parallel()
	account := AccountSnapshot{
		ID:          "chatgpt",
		AccessToken: "access-secret",
		SourceType:  "web",
		Status:      StatusNormal,
		Fields: map[string]any{
			"access_token":      "access-secret",
			"refresh_token":     "refresh-secret",
			"cookie":            "sid=cookie-secret",
			"password":          "password-secret",
			"api_key":           "key-secret",
			"proxy":             "socks5://user:proxy-secret@127.0.0.1:1",
			"quota":             0,
			"remaining_credits": 4,
			"unknown":           "must-not-leak",
			"fp": map[string]any{
				"oai-device-id": "device-1",
				"user-agent":    "UA-1",
			},
		},
	}
	meter := account.MeterView()
	for _, key := range []string{"access_token", "refresh_token", "cookie", "password", "api_key", "proxy", "quota", "unknown"} {
		if _, ok := meter[key]; ok {
			t.Fatalf("meter view leaked %q: %#v", key, meter)
		}
	}
	if meter["remaining_credits"] != 4 || meter["has_credential"] != true {
		t.Fatalf("meter facts = %#v", meter)
	}
	provider := account.ProviderView()
	if provider["access_token"] != "access-secret" || provider["refresh_token"] != "refresh-secret" || provider["proxy"] == nil {
		t.Fatalf("provider credential view = %#v", provider)
	}
	if provider["password"] != nil || provider["unknown"] != nil {
		t.Fatalf("provider view leaked unrelated fields = %#v", provider)
	}
	if provider["cookie"] != "sid=cookie-secret" {
		t.Fatalf("provider view must keep private cookie = %#v", provider)
	}
	fp, ok := provider["fp"].(map[string]any)
	if !ok || fp["oai-device-id"] != "device-1" {
		t.Fatalf("provider fingerprint = %#v", provider["fp"])
	}
}

func TestQuotaViewPreservesTypedZeroAndQuotaMeterRejectsIt(t *testing.T) {
	account := AccountSnapshot{ID: "chatgpt", AccessToken: "access-secret", Quota: 0}
	view := account.QuotaView()
	if view["quota"] != 0 {
		t.Fatalf("typed zero quota = %#v", view)
	}
	hooks := PolicyHooks{Meter: quotaMeterForTest{}}
	if hooks.CanAfford(account, 1) {
		t.Fatal("zero quota must not afford a known request")
	}
}

type quotaMeterForTest struct{}

func (quotaMeterForTest) CostOf(any) *int { return channels.IntPtr(1) }
func (quotaMeterForTest) BalanceOf(account map[string]any) *int {
	if value, ok := account["quota"].(int); ok {
		return &value
	}
	return nil
}
func (quotaMeterForTest) MinCost() int { return 1 }
func (quotaMeterForTest) CanAfford(account map[string]any, cost *int) bool {
	balance := quotaMeterForTest{}.BalanceOf(account)
	return balance != nil && cost != nil && *balance >= *cost
}
func (quotaMeterForTest) IsExhausted(error) bool { return false }
func (quotaMeterForTest) UsesQuotaView() bool    { return true }

func TestProbeViewKeepsPrivateCookieShapes(t *testing.T) {
	account := AccountSnapshot{
		SourceType: "vivify",
		Fields: map[string]any{
			"cookie":            []any{map[string]any{"name": "sid", "value": "cookie-secret"}},
			"remaining_credits": 2,
		},
	}
	meter := account.MeterView()
	if _, ok := meter["cookie"]; ok {
		t.Fatalf("meter leaked cookie: %#v", meter)
	}
	probe := account.ProbeView()
	cookies, ok := probe["cookie"].([]any)
	if !ok || len(cookies) != 1 {
		t.Fatalf("probe cookie = %#v", probe["cookie"])
	}
	if outcome := channels.NewCreditsProbe(nil).Probe(context.Background(), probe); outcome != channels.ProbeOK {
		t.Fatalf("structured cookie probe = %s", outcome)
	}
}

func TestProviderViewKeepsStructuredCookie(t *testing.T) {
	account := AccountSnapshot{
		SourceType: "vivify",
		Fields: map[string]any{
			"cookie": []any{map[string]any{"name": "sid", "value": "cookie-secret"}},
		},
	}
	meter := account.MeterView()
	if _, ok := meter["cookie"]; ok {
		t.Fatalf("meter leaked cookie: %#v", meter)
	}
	provider := account.ProviderView()
	cookies, ok := provider["cookie"].([]any)
	if !ok || len(cookies) != 1 {
		t.Fatalf("provider cookie = %#v", provider["cookie"])
	}
	first, ok := cookies[0].(map[string]any)
	if !ok || first["name"] != "sid" || first["value"] != "cookie-secret" {
		t.Fatalf("structured cookie not preserved: %#v", cookies[0])
	}
}

func TestProbeRejectsHasCredentialWithoutCredential(t *testing.T) {
	probe := channels.NewCreditsProbe(nil)
	if outcome := probe.Probe(context.Background(), map[string]any{
		"has_credential":    true,
		"remaining_credits": 2,
	}); outcome != channels.ProbeInvalid {
		t.Fatalf("fake credential probe = %s", outcome)
	}
}

func TestProviderViewCopiesFieldAccessTokenWithoutAccountID(t *testing.T) {
	account := AccountSnapshot{Fields: map[string]any{
		"access_token": "access-secret",
		"account_id":   "eyJcredential.jwt.secret",
		"proxy":        "http://user:password@127.0.0.1:8080",
	}}
	provider := account.ProviderView()
	if provider["access_token"] != "access-secret" {
		t.Fatalf("field access token = %#v", provider)
	}
	if _, ok := provider["account_id"]; ok {
		t.Fatalf("credential account id leaked: %#v", provider)
	}
}

func TestOutcomeFromProbeDoesNotTouchRepository(t *testing.T) {
	repo := NewMemoryRepository(AccountSnapshot{ID: "a", AccessToken: "a", Status: StatusNormal, Quota: 3})
	before, _ := repo.Get("a")
	_ = OutcomeFromProbe(channels.ProbeInvalid, "missing cookie")
	_ = OutcomeFromProbe(channels.ProbeExhausted, "insufficient credits")
	_ = OutcomeFromProbe(channels.ProbeUnreachable, "timeout")
	after, _ := repo.Get("a")
	if after.Status != before.Status || after.Quota != before.Quota {
		t.Fatalf("probe outcome helper wrote repo: %+v", after)
	}
}

func TestRunnerForwardsTraceThroughAllStages(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	repo := NewMemoryRepository(AccountSnapshot{ID: "one", AccessToken: "one", Status: StatusNormal, Quota: 1, LastRemoteChecked: now})
	pool := NewPool(repo, PoolConfig{Now: func() time.Time { return now }, Concurrency: 1, NewID: sequentialID()})
	var stages []AttemptEvent
	_, err := NewRunner(pool).Run(context.Background(), AttemptRequest{
		MaxAttempts: 1,
		TraceID:     "call-9",
		Hook:        func(event AttemptEvent) { stages = append(stages, event) },
	}, func(context.Context, Reservation, AccountSnapshot) (any, Outcome, error) {
		return "ok", SuccessOutcome(), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(stages) < 2 {
		t.Fatalf("stages = %+v", stages)
	}
	for _, event := range stages {
		if event.TraceID != "call-9" {
			t.Fatalf("missing trace on %+v", event)
		}
	}
	if !strings.Contains(stages[0].Stage+stages[1].Stage, "reserve") {
		t.Fatalf("expected reserve stage, got %+v", stages)
	}
}
