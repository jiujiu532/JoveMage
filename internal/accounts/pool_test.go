package accounts

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSnapshotFromRawUsesOpaqueIdentityWhenIDMissing(t *testing.T) {
	token := "tok-account-identity-secret"
	first, ok := SnapshotFromRaw(map[string]any{"access_token": token, "source_type": "web"})
	if !ok {
		t.Fatal("expected snapshot")
	}
	second, ok := SnapshotFromRaw(map[string]any{"access_token": token, "source_type": "web"})
	if !ok {
		t.Fatal("expected second snapshot")
	}
	if first.ID == token || first.ID == "" || first.ID != second.ID {
		t.Fatalf("identity = %q, second = %q", first.ID, second.ID)
	}
	if !strings.HasPrefix(first.ID, "token:") {
		t.Fatalf("identity prefix = %q", first.ID)
	}
	if first.AccessToken != token {
		t.Fatalf("provider credential changed = %q", first.AccessToken)
	}

	explicit, ok := SnapshotFromRaw(map[string]any{"access_token": token, "id": "stable-id", "source_type": "web"})
	if !ok || explicit.ID != "stable-id" {
		t.Fatalf("explicit identity = %+v, ok=%v", explicit, ok)
	}
}

func TestSnapshotFromRawAcceptsCookieAndSessionRetainedAccount(t *testing.T) {
	cookie := "sid=secret-cookie; ccs=other-secret"
	first, ok := SnapshotFromRaw(map[string]any{"cookie": cookie, "source_type": "vivify"})
	if !ok {
		t.Fatal("expected cookie-only vivify snapshot")
	}
	if first.AccessToken != "" {
		t.Fatalf("cookie-only must not carry access token: %q", first.AccessToken)
	}
	if strings.Contains(first.ID, cookie) || strings.Contains(first.ID, "secret-cookie") {
		t.Fatalf("identity must not contain plaintext cookie: %q", first.ID)
	}
	if !strings.HasPrefix(first.ID, "token:") {
		t.Fatalf("identity prefix = %q", first.ID)
	}
	second, ok := SnapshotFromRaw(map[string]any{"cookie": cookie, "source_type": "vivify"})
	if !ok || second.ID != first.ID {
		t.Fatalf("cookie identity must be stable: %q vs %q", first.ID, second.ID)
	}
	other, ok := SnapshotFromRaw(map[string]any{"cookie": "sid=another-secret", "source_type": "vivify"})
	if !ok || other.ID == first.ID {
		t.Fatalf("different cookies must differ: %q vs %q", first.ID, other.ID)
	}
	// 结构化 cookie 也要生成稳定 token:<10hex> identity。
	structured := map[string]any{
		"cookie":      []any{map[string]any{"name": "sid", "value": "structured-secret"}},
		"source_type": "igly",
	}
	structFirst, ok := SnapshotFromRaw(structured)
	if !ok {
		t.Fatal("expected structured cookie snapshot")
	}
	if strings.Contains(structFirst.ID, "structured-secret") || !strings.HasPrefix(structFirst.ID, "token:") {
		t.Fatalf("structured cookie identity = %q", structFirst.ID)
	}
	structSecond, ok := SnapshotFromRaw(map[string]any{
		"cookie":      []any{map[string]any{"name": "sid", "value": "structured-secret"}},
		"source_type": "igly",
	})
	if !ok || structSecond.ID != structFirst.ID {
		t.Fatalf("structured cookie identity must be stable: %q vs %q", structFirst.ID, structSecond.ID)
	}
	if !ok || structSecond.ID == first.ID {
		t.Fatalf("structured and string cookie must differ: %q vs %q", structFirst.ID, first.ID)
	}
	// session_token 同样生成稳定 token:<10hex> identity。
	sessFirst, ok := SnapshotFromRaw(map[string]any{"session_token": "sess-secret-1", "source_type": "vivify"})
	if !ok || !strings.HasPrefix(sessFirst.ID, "token:") || strings.Contains(sessFirst.ID, "sess-secret-1") {
		t.Fatalf("session_token snapshot = %+v ok=%v", sessFirst, ok)
	}
	// 已删除四渠道一律拒绝入快照。
	for _, deleted := range []string{"firefly", "gptimage2", "elss", "tokshub"} {
		if _, ok := SnapshotFromRaw(map[string]any{"access_token": "tok", "source_type": deleted}); ok {
			t.Fatalf("deleted channel %q must be rejected by SnapshotFromRaw", deleted)
		}
	}
}

func TestSnapshotFromRawRejectsNoCredential(t *testing.T) {
	if _, ok := SnapshotFromRaw(map[string]any{"source_type": "vivify"}); ok {
		t.Fatal("snapshot without token or cookie must be rejected")
	}
	if _, ok := SnapshotFromRaw(map[string]any{"source_type": "vivify", "cookie": ""}); ok {
		t.Fatal("snapshot with empty cookie must be rejected")
	}
}

func TestAccountsFromRawKeepsCookieOnlyAndTokenAccounts(t *testing.T) {
	items := []map[string]any{
		{"cookie": "sid=aaa", "source_type": "vivify", "status": "正常"},
		{"access_token": "tok-1", "source_type": "web", "status": "正常"},
		{"source_type": "vivify"},
		{"cookie": "", "source_type": "vivify"},
	}
	got := AccountsFromRaw(items)
	if len(got) != 2 {
		t.Fatalf("accounts = %d, want 2", len(got))
	}
	ids := map[string]bool{}
	for _, account := range got {
		ids[account.Identity()] = true
		if strings.Contains(account.Identity(), "aaa") || strings.Contains(account.Identity(), "tok-1") {
			t.Fatalf("identity leaked credential: %q", account.Identity())
		}
	}
	if len(ids) != 2 {
		t.Fatalf("identities must be distinct: %#v", ids)
	}
}

func TestMemoryRepositoryKeepsCookieOnlyAccount(t *testing.T) {
	repo := NewMemoryRepository()
	repo.Put(AccountSnapshot{SourceType: "vivify", ChannelID: "vivify", Status: StatusNormal, Fields: map[string]any{"cookie": "sid=repo-cookie"}})
	accounts := repo.List()
	if len(accounts) != 1 {
		t.Fatalf("repo accounts = %d, want 1", len(accounts))
	}
	got := accounts[0]
	if got.AccessToken != "" || got.ID == "" {
		t.Fatalf("cookie-only repo account = %+v", got)
	}
	if strings.Contains(got.Identity(), "repo-cookie") {
		t.Fatalf("repo identity leaked cookie: %q", got.Identity())
	}
}

func TestEvaluateFreshnessBoundary(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	freshness := 60 * time.Second
	accounts := []AccountSnapshot{
		{ID: "boundary", AccessToken: "boundary", Status: StatusNormal, Quota: 3, LastRemoteChecked: now.Add(-freshness)},
		{ID: "outside", AccessToken: "outside", Status: StatusNormal, Quota: 5, LastRemoteChecked: now.Add(-freshness - time.Microsecond)},
		{ID: "invalid", AccessToken: "invalid", Status: StatusNormal, Quota: 7},
		{ID: "future", AccessToken: "future", Status: StatusNormal, Quota: 11, LastRemoteChecked: now.Add(time.Second)},
		{ID: "fresh", AccessToken: "fresh", Status: StatusNormal, Quota: 4, LastRemoteChecked: now},
		{ID: "limited", AccessToken: "limited", Status: StatusLimited, Quota: 0, LastRemoteChecked: now},
	}

	metrics := Evaluate(accounts, now, freshness)
	if metrics.CurrentAvailable != 2 || metrics.CurrentQuota != 7 {
		t.Fatalf("current = %d/%d", metrics.CurrentAvailable, metrics.CurrentQuota)
	}
	if metrics.UnconfirmedAvailable != 3 {
		t.Fatalf("unconfirmed = %d", metrics.UnconfirmedAvailable)
	}
	if metrics.EstimatedAvailable != 5 || metrics.EstimatedQuota != 30 {
		t.Fatalf("estimated = %d/%d", metrics.EstimatedAvailable, metrics.EstimatedQuota)
	}
}

func TestPoolRoundRobinAndFilters(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	repo := NewMemoryRepository(
		AccountSnapshot{ID: "a", AccessToken: "a", SourceType: "web", Status: StatusNormal, Quota: 1, LastRemoteChecked: now},
		AccountSnapshot{ID: "b", AccessToken: "b", SourceType: "web", Status: StatusNormal, Quota: 1, LastRemoteChecked: now},
		AccountSnapshot{ID: "c", AccessToken: "c", SourceType: "igly", ChannelID: "igly", Status: StatusNormal, Quota: 1, LastRemoteChecked: now},
		AccountSnapshot{ID: "d", AccessToken: "d", SourceType: "web", Status: StatusDisabled, Quota: 9, LastRemoteChecked: now},
	)
	pool := NewPool(repo, PoolConfig{Now: func() time.Time { return now }, Concurrency: 2, NewID: sequentialID()})

	var got []string
	for i := 0; i < 3; i++ {
		res, err := pool.Select(context.Background(), SelectOptions{})
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, res.AccountID)
		pool.Release(res)
	}
	if want := []string{"a", "b", "a"}; !equalStrings(got, want) {
		t.Fatalf("round-robin = %v, want %v", got, want)
	}

	res, err := pool.Select(context.Background(), SelectOptions{Filter: Filter{SourceType: "igly", ChannelID: "igly"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.AccountID != "c" {
		t.Fatalf("igly select = %s", res.AccountID)
	}
	pool.Release(res)

	_, err = pool.Select(context.Background(), SelectOptions{Filter: Filter{ChannelID: "vivify"}})
	if !errors.Is(err, ErrNoSelectableAccount) {
		t.Fatalf("missing channel error = %v", err)
	}
}

func TestPoolEmptyFilterExcludesBypassAndAllowsTextLimited(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	repo := NewMemoryRepository(
		AccountSnapshot{ID: "viv", AccessToken: "viv", SourceType: "vivify", ChannelID: "vivify", Status: StatusNormal, Quota: 9, LastRemoteChecked: now},
		AccountSnapshot{ID: "limited", AccessToken: "limited", SourceType: "web", Status: StatusLimited, Quota: 0, LastRemoteChecked: now},
	)
	pool := NewPool(repo, PoolConfig{Now: func() time.Time { return now }, NewID: sequentialID()})

	_, err := pool.Select(context.Background(), SelectOptions{})
	if !errors.Is(err, ErrQuotaExhausted) {
		t.Fatalf("empty image filter should not mix bypass, got %v", err)
	}

	res, err := pool.Select(context.Background(), SelectOptions{Filter: Filter{Mode: SelectModeText}})
	if err != nil {
		t.Fatal(err)
	}
	if res.AccountID != "limited" {
		t.Fatalf("text pool should allow limited chatgpt account, got %s", res.AccountID)
	}
	if res.LeaseID != 0 {
		t.Fatalf("text select must not occupy image slot, lease=%d", res.LeaseID)
	}
}

func TestPoolPreferCurrentSkipsUnconfirmed(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	repo := NewMemoryRepository(
		AccountSnapshot{ID: "stale", AccessToken: "stale", Status: StatusNormal, Quota: 5, LastRemoteChecked: now.Add(-10 * time.Minute)},
		AccountSnapshot{ID: "fresh", AccessToken: "fresh", Status: StatusNormal, Quota: 2, LastRemoteChecked: now},
	)
	pool := NewPool(repo, PoolConfig{Now: func() time.Time { return now }, Freshness: 5 * time.Minute, NewID: sequentialID()})
	res, err := pool.Select(context.Background(), SelectOptions{Prefer: AvailabilityCurrent})
	if err != nil {
		t.Fatal(err)
	}
	if res.AccountID != "fresh" {
		t.Fatalf("prefer current = %s", res.AccountID)
	}
	pool.Release(res)
}

func TestPoolReleaseIsIdempotent(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	repo := NewMemoryRepository(
		AccountSnapshot{ID: "only", AccessToken: "only", Status: StatusNormal, Quota: 3, LastRemoteChecked: now},
	)
	pool := NewPool(repo, PoolConfig{Now: func() time.Time { return now }, Concurrency: 1, NewID: sequentialID()})
	first, err := pool.Select(context.Background(), SelectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	second, err := pool.Select(context.Background(), SelectOptions{Wait: true, WaitEvery: 5 * time.Millisecond, MaxWait: 30 * time.Millisecond})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("slot full = %v res=%+v", err, second)
	}

	pool.Release(first)
	pool.Release(first)
	pool.Release(Reservation{AccountID: "only"})
	if pool.InFlight("only") != 0 {
		t.Fatalf("duplicate release leaked: %d", pool.InFlight("only"))
	}

	again, err := pool.Select(context.Background(), SelectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if again.AccountID != "only" {
		t.Fatalf("after idempotent release got %s", again.AccountID)
	}
	pool.Release(again)
}

func TestPoolSlotReleaseOnSuccessFailureAndTimeout(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	repo := NewMemoryRepository(
		AccountSnapshot{ID: "only", AccessToken: "only", Status: StatusNormal, Quota: 3, LastRemoteChecked: now},
	)
	pool := NewPool(repo, PoolConfig{Now: func() time.Time { return now }, Concurrency: 1, NewID: sequentialID()})
	first, err := pool.Select(context.Background(), SelectOptions{})
	if err != nil {
		t.Fatal(err)
	}

	started := make(chan struct{})
	resCh := make(chan Reservation, 1)
	errCh := make(chan error, 1)
	go func() {
		close(started)
		res, waitErr := pool.Select(context.Background(), SelectOptions{Wait: true, WaitEvery: 5 * time.Millisecond, MaxWait: time.Second})
		resCh <- res
		errCh <- waitErr
	}()
	<-started
	time.Sleep(20 * time.Millisecond)
	if pool.InFlight("only") != 1 {
		t.Fatal("second select must wait on full slot")
	}
	pool.Release(first)
	if err := <-errCh; err != nil {
		t.Fatalf("waiter = %v", err)
	}
	waiter := <-resCh
	if pool.InFlight("only") != 1 {
		t.Fatalf("waiter should hold the slot, inflight=%d", pool.InFlight("only"))
	}

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	second, err := pool.Select(ctx, SelectOptions{Wait: true, WaitEvery: 5 * time.Millisecond})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("full slot timeout = %v res=%+v", err, second)
	}
	pool.Release(waiter)
	if pool.InFlight("only") != 0 {
		t.Fatalf("release after waiter leftover = %d", pool.InFlight("only"))
	}
}

func TestSuccessOutcomeKeepsQuotaAndUnknown(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	account := AccountSnapshot{ID: "keep", AccessToken: "keep", Status: StatusNormal, Quota: 7, ImageQuotaUnknown: false, LastRemoteChecked: now.Add(-time.Hour)}
	next := ApplyTransition(account, SuccessOutcome().Transition, now)
	if next.Quota != 7 || next.ImageQuotaUnknown {
		t.Fatalf("success mutated quota/unknown: %+v", next)
	}
	if next.LastRemoteChecked != now {
		t.Fatalf("checked at = %s", next.LastRemoteChecked)
	}
}

func TestAttemptRunnerRotatesAndReleases(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	repo := NewMemoryRepository(
		AccountSnapshot{ID: "bad", AccessToken: "bad", Status: StatusNormal, Quota: 1, LastRemoteChecked: now},
		AccountSnapshot{ID: "good", AccessToken: "good", Status: StatusNormal, Quota: 1, LastRemoteChecked: now},
	)
	pool := NewPool(repo, PoolConfig{Now: func() time.Time { return now }, Concurrency: 1, NewID: sequentialID()})
	runner := NewRunner(pool)
	var seen []string
	result, err := runner.Run(context.Background(), AttemptRequest{MaxAttempts: 3}, func(_ context.Context, res Reservation, _ AccountSnapshot) (any, Outcome, error) {
		seen = append(seen, res.AccountID)
		if res.AccountID == "bad" {
			return nil, ExhaustedOutcome("taste_exhausted"), nil
		}
		return "ok", SuccessOutcome(), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.AccountID != "good" || result.Attempts != 2 {
		t.Fatalf("result = %+v", result)
	}
	if !equalStrings(seen, []string{"bad", "good"}) {
		t.Fatalf("rotation = %v", seen)
	}
	if pool.InFlight("bad") != 0 || pool.InFlight("good") != 0 {
		t.Fatalf("slots leaked: %+v", pool.Slots())
	}
	good, _ := repo.Get("good")
	if good.Quota != 1 || good.ImageQuotaUnknown {
		t.Fatalf("success must keep quota/unknown: %+v", good)
	}
}

func TestAttemptRunnerWaitsForCallbackBeforeRelease(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	repo := NewMemoryRepository(
		AccountSnapshot{ID: "one", AccessToken: "one", Status: StatusNormal, Quota: 1, LastRemoteChecked: now},
	)
	pool := NewPool(repo, PoolConfig{Now: func() time.Time { return now }, Concurrency: 1, NewID: sequentialID()})
	runner := NewRunner(pool)

	entered := make(chan struct{})
	hold := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, err := runner.Run(ctx, AttemptRequest{MaxAttempts: 1}, func(ctx context.Context, _ Reservation, _ AccountSnapshot) (any, Outcome, error) {
			close(entered)
			<-ctx.Done()
			<-hold
			return nil, CanceledOutcome(ctx.Err().Error()), ctx.Err()
		})
		errCh <- err
	}()
	<-entered
	cancel()
	time.Sleep(20 * time.Millisecond)
	if pool.InFlight("one") != 1 {
		t.Fatalf("must keep reservation until callback returns, inflight=%d", pool.InFlight("one"))
	}
	close(hold)
	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel err = %v", err)
	}
	if pool.InFlight("one") != 0 {
		t.Fatalf("released after callback, inflight=%d", pool.InFlight("one"))
	}
}

func TestAttemptRunnerReleasesOnCancelTimeoutAndPanic(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	repo := NewMemoryRepository(
		AccountSnapshot{ID: "one", AccessToken: "one", Status: StatusNormal, Quota: 1, LastRemoteChecked: now},
		AccountSnapshot{ID: "two", AccessToken: "two", Status: StatusNormal, Quota: 1, LastRemoteChecked: now},
	)
	pool := NewPool(repo, PoolConfig{Now: func() time.Time { return now }, Concurrency: 1, NewID: sequentialID()})
	runner := NewRunner(pool)

	t.Run("panic", func(t *testing.T) {
		result, err := runner.Run(context.Background(), AttemptRequest{MaxAttempts: 1}, func(context.Context, Reservation, AccountSnapshot) (any, Outcome, error) {
			panic("secret-token-should-not-dump-stack")
		})
		if err == nil {
			t.Fatal("expected panic error")
		}
		if strings.Contains(result.Outcome.Message, "goroutine") || strings.Contains(err.Error(), "goroutine") {
			t.Fatalf("panic message leaked stack: %v", err)
		}
		if pool.InFlight("one") != 0 {
			t.Fatalf("panic leaked slot: %d", pool.InFlight("one"))
		}
	})

	t.Run("timeout", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
		defer cancel()
		_, err := runner.Run(ctx, AttemptRequest{MaxAttempts: 1}, func(ctx context.Context, _ Reservation, _ AccountSnapshot) (any, Outcome, error) {
			<-ctx.Done()
			return nil, TimeoutOutcome(ctx.Err().Error()), ctx.Err()
		})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("timeout err = %v", err)
		}
		if pool.InFlight("one") != 0 || pool.InFlight("two") != 0 {
			t.Fatalf("timeout leaked slots: %+v", pool.Slots())
		}
	})
}

func sequentialID() func() string {
	var mu sync.Mutex
	n := 0
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		n++
		return time.Date(2026, 1, 1, 0, 0, 0, n, time.UTC).Format("20060102150405.000000000")
	}
}

func equalStrings(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}
