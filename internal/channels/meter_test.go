package channels

import (
	"context"
	"errors"
	"testing"
)

func TestBaseMeterUnknownPassesThrough(t *testing.T) {
	t.Parallel()
	meter := BaseMeter{}
	if meter.CostOf(map[string]any{"model": "firefly-image"}) != nil {
		t.Fatal("unknown cost must be nil")
	}
	if meter.BalanceOf(map[string]any{"remaining_credits": 0}) != nil {
		t.Fatal("base meter must not invent a balance")
	}
	if meter.MinCost() != 1 {
		t.Fatalf("min cost = %d", meter.MinCost())
	}
	if !meter.CanAfford(map[string]any{"remaining_credits": 0}, IntPtr(999)) {
		t.Fatal("unknown balance must pass through")
	}
	if meter.IsExhausted(errors.New("taste_exhausted")) {
		t.Fatal("base meter must not classify exhausted")
	}
}

func TestCreditsMeterUnknownCostPassesAndKnownCostFilters(t *testing.T) {
	t.Parallel()
	meter := NewCreditsMeter()
	poor := map[string]any{"remaining_credits": 0, "credits": map[string]any{"available": 0}}
	if meter.CostOf(nil) != nil {
		t.Fatal("firefly-style cost is unknown")
	}
	if !meter.CanAfford(poor, nil) {
		t.Fatal("unknown cost must pass through even with zero credits")
	}
	if meter.CanAfford(poor, IntPtr(1)) {
		t.Fatal("known cost must reject empty credits")
	}

	rich := map[string]any{"credits": map[string]any{"remaining": 8}}
	if got := meter.BalanceOf(rich); got == nil || *got != 8 {
		t.Fatalf("balance = %v", got)
	}
	priced := CreditsMeterWithCost(6)
	if !priced.CanAfford(rich, priced.CostOf(nil)) {
		t.Fatal("8 credits should afford 6")
	}
	if priced.CanAfford(map[string]any{"remaining_credits": 5}, priced.CostOf(nil)) {
		t.Fatal("5 credits should not afford 6")
	}
}

func TestCreditsMeterReadsNestedBalanceAndQuotaFallback(t *testing.T) {
	t.Parallel()
	meter := NewCreditsMeter()
	if got := meter.BalanceOf(map[string]any{"quota": "3"}); got == nil || *got != 3 {
		t.Fatalf("quota fallback = %v", got)
	}
	if got := meter.BalanceOf(map[string]any{"credits_balance": map[string]any{"available": 4.9}}); got == nil || *got != 4 {
		t.Fatalf("credits_balance = %v", got)
	}
	if meter.BalanceOf(map[string]any{"remaining_credits": ""}) != nil {
		t.Fatal("empty remaining_credits should be unknown")
	}
	if meter.BalanceOf(nil) != nil {
		t.Fatal("nil account should be unknown")
	}
}

func TestCreditsMeterExhaustedClassification(t *testing.T) {
	t.Parallel()
	meter := NewCreditsMeter()
	if !meter.IsExhausted(ErrCreditsExhausted) {
		t.Fatal("sentinel exhausted")
	}
	if !meter.IsExhausted(errors.New("FireflyQuotaExhausted: taste_exhausted")) {
		t.Fatal("taste_exhausted text")
	}
	if meter.IsExhausted(errors.New("upstream 503")) {
		t.Fatal("temporary error is not exhausted")
	}
	if meter.IsExhausted(nil) {
		t.Fatal("nil error")
	}
}

func TestCreditsMeterDoesNotMutateAccount(t *testing.T) {
	t.Parallel()
	meter := NewCreditsMeter()
	account := map[string]any{"remaining_credits": 2, "status": "正常"}
	_ = meter.CanAfford(account, IntPtr(1))
	if account["status"] != "正常" || account["remaining_credits"] != 2 {
		t.Fatalf("meter mutated account: %#v", account)
	}
}

func TestBaseProbeDefaultUnreachable(t *testing.T) {
	t.Parallel()
	probe := BaseProbe{}
	if got := probe.Probe(context.Background(), nil); got != ProbeUnreachable {
		t.Fatalf("nil account = %s", got)
	}
	if got := probe.Probe(context.Background(), map[string]any{"status": "异常", "access_token": "tok"}); got != ProbeUnreachable {
		t.Fatalf("implemented-looking account still unreachable = %s", got)
	}
}

func TestCreditsProbeFourStatesWithoutNetwork(t *testing.T) {
	t.Parallel()
	probe := NewCreditsProbe(NewCreditsMeter())

	if got := probe.Probe(context.Background(), nil); got != ProbeInvalid {
		t.Fatalf("nil = %s", got)
	}
	if got := probe.Probe(context.Background(), map[string]any{"status": "正常"}); got != ProbeInvalid {
		t.Fatalf("missing credential = %s", got)
	}
	if got := probe.Probe(context.Background(), map[string]any{"access_token": "ims-token"}); got != ProbeUnreachable {
		t.Fatalf("token without local balance = %s", got)
	}
	if got := probe.Probe(context.Background(), map[string]any{
		"access_token":      "ims-token",
		"remaining_credits": 0,
	}); got != ProbeExhausted {
		t.Fatalf("zero credits = %s", got)
	}
	if got := probe.Probe(context.Background(), map[string]any{
		"cookie":            "adobe-session",
		"remaining_credits": 12,
	}); got != ProbeOK {
		t.Fatalf("cookie+credits = %s", got)
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if got := probe.Probe(canceled, map[string]any{"access_token": "ims-token", "remaining_credits": 9}); got != ProbeUnreachable {
		t.Fatalf("canceled ctx = %s", got)
	}
}

func TestCreditsProbeDoesNotWriteStatus(t *testing.T) {
	t.Parallel()
	probe := NewCreditsProbe(nil)
	account := map[string]any{"access_token": "ims-token", "remaining_credits": 0, "status": "正常"}
	if got := probe.Probe(context.Background(), account); got != ProbeExhausted {
		t.Fatalf("outcome = %s", got)
	}
	if account["status"] != "正常" {
		t.Fatalf("probe wrote status: %#v", account)
	}
}

func TestNormalizeProbeOutcomeDefaultsUnreachable(t *testing.T) {
	t.Parallel()
	if NormalizeProbeOutcome("OK") != ProbeOK {
		t.Fatal("ok")
	}
	if NormalizeProbeOutcome("nope") != ProbeUnreachable {
		t.Fatal("unknown must be unreachable")
	}
}
