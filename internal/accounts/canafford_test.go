package accounts

import (
	"context"
	"errors"
	"testing"
	"time"
)

// 这些测试直接覆盖 AttemptRunner 的 CanAfford 预筛：
// 选中账号后、invoke 前如果本地余额不足，必须按额度耗尽轮换且不发起 provider。

func TestRunnerCanAffordRejectsKnownZeroQuotaWithoutInvoke(t *testing.T) {
	now := time.Date(2026, 8, 26, 12, 0, 0, 0, time.UTC)
	repo := NewMemoryRepository(
		AccountSnapshot{ID: "web", AccessToken: "tok", SourceType: "web", ChannelID: "chatgpt", Status: StatusNormal, Quota: 0, LastRemoteChecked: now},
	)
	pool := NewPool(repo, PoolConfig{Now: func() time.Time { return now }, Concurrency: 1, NewID: sequentialID()})
	invoked := false
	_, err := NewRunner(pool).Run(context.Background(), AttemptRequest{
		MaxAttempts: 2,
		TraceID:     "quota-0",
		CanAfford: func(account AccountSnapshot) bool {
			return account.Quota >= 1
		},
	}, func(context.Context, Reservation, AccountSnapshot) (any, Outcome, error) {
		invoked = true
		return "ok", SuccessOutcome(), nil
	})
	if !errors.Is(err, ErrQuotaExhausted) {
		t.Fatalf("expected quota exhausted, got %v", err)
	}
	if invoked {
		t.Fatal("provider must not be invoked for zero-quota account")
	}
	account, _ := repo.Get("web")
	if account.Status != StatusLimited || account.Quota != 0 {
		t.Fatalf("account must be marked limited with zero quota: %+v", account)
	}
	if pool.InFlight("web") != 0 {
		t.Fatalf("slot leaked: %+v", pool.Slots())
	}
}

func TestRunnerCanAffordRotatesToAffordableAccount(t *testing.T) {
	now := time.Date(2026, 8, 26, 12, 0, 0, 0, time.UTC)
	repo := NewMemoryRepository(
		AccountSnapshot{ID: "poor", AccessToken: "poor", SourceType: "web", ChannelID: "chatgpt", Status: StatusNormal, Quota: 0, LastRemoteChecked: now},
		AccountSnapshot{ID: "rich", AccessToken: "rich", SourceType: "web", ChannelID: "chatgpt", Status: StatusNormal, Quota: 3, LastRemoteChecked: now},
	)
	pool := NewPool(repo, PoolConfig{Now: func() time.Time { return now }, Concurrency: 1, NewID: sequentialID()})
	var invoked []string
	result, err := NewRunner(pool).Run(context.Background(), AttemptRequest{
		MaxAttempts: 3,
		TraceID:     "rotate-quota",
		CanAfford: func(account AccountSnapshot) bool {
			return account.Quota >= 1
		},
	}, func(_ context.Context, res Reservation, _ AccountSnapshot) (any, Outcome, error) {
		invoked = append(invoked, res.AccountID)
		return "ok", SuccessOutcome(), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.AccountID != "rich" || result.Attempts != 2 {
		t.Fatalf("result = %+v", result)
	}
	if !equalStrings(invoked, []string{"rich"}) {
		t.Fatalf("invoked = %v", invoked)
	}
	if pool.InFlight("poor") != 0 || pool.InFlight("rich") != 0 {
		t.Fatalf("slots leaked: %+v", pool.Slots())
	}
}

func TestRunnerCanAffordUnknownBalancePassesThrough(t *testing.T) {
	now := time.Date(2026, 8, 26, 12, 0, 0, 0, time.UTC)
	repo := NewMemoryRepository(
		AccountSnapshot{ID: "unknown", AccessToken: "tok", SourceType: "web", ChannelID: "chatgpt", Status: StatusNormal, Quota: 0, ImageQuotaUnknown: true, LastRemoteChecked: now},
	)
	pool := NewPool(repo, PoolConfig{Now: func() time.Time { return now }, Concurrency: 1, NewID: sequentialID()})
	invoked := false
	_, err := NewRunner(pool).Run(context.Background(), AttemptRequest{
		MaxAttempts: 1,
		TraceID:     "unknown-quota",
		CanAfford: func(account AccountSnapshot) bool {
			if account.ImageQuotaUnknown {
				return true
			}
			return account.Quota >= 1
		},
	}, func(context.Context, Reservation, AccountSnapshot) (any, Outcome, error) {
		invoked = true
		return "ok", SuccessOutcome(), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !invoked {
		t.Fatal("unknown quota must pass through to provider")
	}
	account, _ := repo.Get("unknown")
	if account.Status != StatusNormal {
		t.Fatalf("unknown quota must not be marked limited: %+v", account)
	}
}

func TestRunnerAllAccountsExhaustedReturnsQuotaErrorNotUnavailable(t *testing.T) {
	now := time.Date(2026, 8, 26, 12, 0, 0, 0, time.UTC)
	repo := NewMemoryRepository(
		AccountSnapshot{ID: "a", AccessToken: "a", SourceType: "web", ChannelID: "chatgpt", Status: StatusNormal, Quota: 0, LastRemoteChecked: now},
		AccountSnapshot{ID: "b", AccessToken: "b", SourceType: "web", ChannelID: "chatgpt", Status: StatusNormal, Quota: 0, LastRemoteChecked: now},
	)
	pool := NewPool(repo, PoolConfig{Now: func() time.Time { return now }, Concurrency: 1, NewID: sequentialID()})
	invoked := false
	_, err := NewRunner(pool).Run(context.Background(), AttemptRequest{
		MaxAttempts: 4,
		TraceID:     "all-exhausted",
		CanAfford: func(account AccountSnapshot) bool {
			return account.Quota >= 1
		},
	}, func(context.Context, Reservation, AccountSnapshot) (any, Outcome, error) {
		invoked = true
		return "ok", SuccessOutcome(), nil
	})
	if !errors.Is(err, ErrQuotaExhausted) {
		t.Fatalf("all-exhausted must stay quota exhausted, got %v", err)
	}
	if errors.Is(err, ErrNoSelectableAccount) {
		t.Fatal("all-exhausted must not degrade to no-selectable-account")
	}
	if invoked {
		t.Fatal("no provider call expected")
	}
}

func TestRunnerMixedQuotaAndUnavailablePrefersUnavailable(t *testing.T) {
	now := time.Date(2026, 8, 26, 12, 0, 0, 0, time.UTC)
	repo := NewMemoryRepository(
		AccountSnapshot{ID: "poor", AccessToken: "poor", SourceType: "web", ChannelID: "chatgpt", Status: StatusNormal, Quota: 0, LastRemoteChecked: now},
		AccountSnapshot{ID: "flaky", AccessToken: "flaky", SourceType: "web", ChannelID: "chatgpt", Status: StatusNormal, Quota: 2, LastRemoteChecked: now},
	)
	pool := NewPool(repo, PoolConfig{Now: func() time.Time { return now }, Concurrency: 1, NewID: sequentialID()})
	_, err := NewRunner(pool).Run(context.Background(), AttemptRequest{
		MaxAttempts: 3,
		TraceID:     "mixed",
		CanAfford: func(account AccountSnapshot) bool {
			return account.Quota >= 1
		},
	}, func(context.Context, Reservation, AccountSnapshot) (any, Outcome, error) {
		return nil, UnavailableOutcome("upstream 503"), errors.New("upstream 503")
	})
	if errors.Is(err, ErrQuotaExhausted) {
		t.Fatalf("mixed failures must not claim quota exhausted, got %v", err)
	}
	if !errors.Is(err, ErrNoSelectableAccount) {
		t.Fatalf("mixed failures must degrade to no-selectable-account, got %v", err)
	}
}

func TestRunnerCanAffordSkipsPrecheckWhenNil(t *testing.T) {
	now := time.Date(2026, 8, 26, 12, 0, 0, 0, time.UTC)
	repo := NewMemoryRepository(
		AccountSnapshot{ID: "web", AccessToken: "tok", SourceType: "web", ChannelID: "chatgpt", Status: StatusNormal, Quota: 0, LastRemoteChecked: now},
	)
	pool := NewPool(repo, PoolConfig{Now: func() time.Time { return now }, Concurrency: 1, NewID: sequentialID()})
	invoked := false
	_, err := NewRunner(pool).Run(context.Background(), AttemptRequest{
		MaxAttempts: 1,
		TraceID:     "no-precheck",
	}, func(context.Context, Reservation, AccountSnapshot) (any, Outcome, error) {
		invoked = true
		return "ok", SuccessOutcome(), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !invoked {
		t.Fatal("nil CanAfford must skip the pre-check")
	}
}
