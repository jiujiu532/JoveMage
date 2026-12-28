package accounts

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/channels"
)

func TestEffectiveStatus_PriorityAndMutualExclusion(t *testing.T) {
	reg := channels.Default()
	asOf := time.Date(2026, 12, 28, 8, 0, 0, 0, time.UTC)

	t.Run("disabled beats abnormal and limited and runtime cooldown", func(t *testing.T) {
		raw := map[string]any{
			"id":                    "acc-dis-1",
			"access_token":          "tok-dis-1",
			"source_type":           "web",
			"enabled":               false,
			"status":                "异常",
			"verification_required": true,
		}
		snap := AccountSnapshot{
			ID:                   "acc-dis-1",
			AccessToken:          "tok-dis-1",
			SourceType:           "web",
			ChannelID:            "chatgpt",
			Status:               StatusAbnormal,
			VerificationRequired: true,
			ImageCooldownUntil:   asOf.Add(10 * time.Minute),
		}
		cls := ClassifyEffectiveAccount(raw, &snap, reg, asOf)
		if cls.EffectiveStatus != EffectiveStatusDisabled || cls.ReasonCode != ReasonAccountDisabled {
			t.Fatalf("got (%s, %s), want (disabled, account_disabled)", cls.EffectiveStatus, cls.ReasonCode)
		}
	})

	t.Run("abnormal incomplete beats limited cooldown", func(t *testing.T) {
		raw := map[string]any{
			"id":          "acc-inc-1",
			"source_type": "web",
			"status":      "正常",
		}
		cls := ClassifyEffectiveAccount(raw, nil, reg, asOf)
		if cls.EffectiveStatus != EffectiveStatusAbnormal || cls.ReasonCode != ReasonAccountIncomplete {
			t.Fatalf("got (%s, %s), want (abnormal, account_incomplete)", cls.EffectiveStatus, cls.ReasonCode)
		}

		rawExplicit := map[string]any{
			"id":           "acc-inc-2",
			"access_token": "tok-inc-2",
			"source_type":  "web",
			"status":       "incomplete",
		}
		cls2 := ClassifyEffectiveAccount(rawExplicit, nil, reg, asOf)
		if cls2.EffectiveStatus != EffectiveStatusAbnormal || cls2.ReasonCode != ReasonAccountIncomplete {
			t.Fatalf("got (%s, %s), want (abnormal, account_incomplete)", cls2.EffectiveStatus, cls2.ReasonCode)
		}
	})

	t.Run("abnormal status and error kinds beat limited", func(t *testing.T) {
		cases := []struct {
			name       string
			raw        map[string]any
			wantReason string
		}{
			{
				name:       "invalid status",
				raw:        map[string]any{"access_token": "tok-1", "status": "invalid", "verification_required": true},
				wantReason: ReasonAccountInvalid,
			},
			{
				name:       "abnormal status",
				raw:        map[string]any{"access_token": "tok-2", "status": "异常"},
				wantReason: ReasonAccountAbnormal,
			},
			{
				name:       "snlm0e_refresh_failed",
				raw:        map[string]any{"access_token": "tok-3", "status": "正常", "status_reason_code": "snlm0e_refresh_failed"},
				wantReason: ReasonSNLM0ERefreshFailed,
			},
			{
				name:       "last_error_kind auth_invalid",
				raw:        map[string]any{"access_token": "tok-4", "status": "正常", "last_error_kind": "auth_invalid"},
				wantReason: ReasonAccountInvalid,
			},
			{
				name:       "last_error_kind parse_failure",
				raw:        map[string]any{"access_token": "tok-5", "status": "正常", "last_error_kind": "parse_failure"},
				wantReason: ReasonParseFailure,
			},
			{
				name:       "last_error_kind upstream_error",
				raw:        map[string]any{"access_token": "tok-6", "status": "正常", "last_error_kind": "upstream_error"},
				wantReason: ReasonUpstreamError,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				cls := ClassifyEffectiveAccount(tc.raw, nil, reg, asOf)
				if cls.EffectiveStatus != EffectiveStatusAbnormal || cls.ReasonCode != tc.wantReason {
					t.Fatalf("%s: got (%s, %s), want (abnormal, %s)", tc.name, cls.EffectiveStatus, cls.ReasonCode, tc.wantReason)
				}
			})
		}
	})

	t.Run("verification pause uses account_verification_required never pending_verification", func(t *testing.T) {
		raw := map[string]any{
			"id":           "acc-ver",
			"access_token": "tok-ver",
			"source_type":  "codex",
			"status":       "正常",
			"quota":        50,
		}
		snap := AccountSnapshot{
			ID:                   "acc-ver",
			AccessToken:          "tok-ver",
			SourceType:           "codex",
			ChannelID:            "chatgpt",
			Status:               StatusNormal,
			Quota:                50,
			VerificationRequired: true,
			ImageCooldownUntil:   asOf.Add(5 * time.Minute),
		}
		cls := ClassifyEffectiveAccount(raw, &snap, reg, asOf)
		if cls.EffectiveStatus != EffectiveStatusLimited || cls.ReasonCode != ReasonAccountVerificationRequired {
			t.Fatalf("got (%s, %s), want (limited, account_verification_required)", cls.EffectiveStatus, cls.ReasonCode)
		}
		if cls.ReasonCode == "pending_verification" {
			t.Fatalf("must never use image task pending_verification naming")
		}
	})

	t.Run("cooldown active vs exact expiry vs expired", func(t *testing.T) {
		raw := map[string]any{
			"id":           "acc-cd",
			"access_token": "tok-cd",
			"source_type":  "web",
			"status":       "正常",
			"quota":        10,
		}
		snapImg := AccountSnapshot{
			ID:                 "acc-cd",
			AccessToken:        "tok-cd",
			SourceType:         "web",
			ChannelID:          "chatgpt",
			Status:             StatusNormal,
			Quota:              10,
			ImageCooldownUntil: asOf.Add(1 * time.Second),
		}
		if cls := ClassifyEffectiveAccount(raw, &snapImg, reg, asOf); cls.EffectiveStatus != EffectiveStatusLimited || cls.ReasonCode != ReasonImageCooldown {
			t.Fatalf("active image cooldown: got (%s, %s)", cls.EffectiveStatus, cls.ReasonCode)
		}
		// 到期边界（asOf == until）视为冷却结束，恢复 normal
		if cls := ClassifyEffectiveAccount(raw, &snapImg, reg, asOf.Add(1*time.Second)); cls.EffectiveStatus != EffectiveStatusNormal || cls.ReasonCode != ReasonNormal {
			t.Fatalf("expired image cooldown: got (%s, %s)", cls.EffectiveStatus, cls.ReasonCode)
		}

		snapUpload := AccountSnapshot{
			ID:                  "acc-cd",
			AccessToken:         "tok-cd",
			SourceType:          "web",
			ChannelID:           "chatgpt",
			Status:              StatusNormal,
			Quota:               10,
			UploadCooldownUntil: asOf.Add(30 * time.Second),
		}
		if cls := ClassifyEffectiveAccount(raw, &snapUpload, reg, asOf); cls.EffectiveStatus != EffectiveStatusLimited || cls.ReasonCode != ReasonUploadCooldown {
			t.Fatalf("active upload cooldown: got (%s, %s)", cls.EffectiveStatus, cls.ReasonCode)
		}
		if cls := ClassifyEffectiveAccount(raw, &snapUpload, reg, asOf.Add(31*time.Second)); cls.EffectiveStatus != EffectiveStatusNormal {
			t.Fatalf("expired upload cooldown: got (%s, %s)", cls.EffectiveStatus, cls.ReasonCode)
		}
	})

	t.Run("lane backoff and explicit limited", func(t *testing.T) {
		rawLane := map[string]any{
			"access_token": "tok-lane",
			"status":       "正常",
			"quota":        10,
			"lane_backoff_summary": map[string]any{
				"active": true,
				"lanes":  []any{"pro"},
			},
		}
		if cls := ClassifyEffectiveAccount(rawLane, nil, reg, asOf); cls.EffectiveStatus != EffectiveStatusLimited || cls.ReasonCode != ReasonLaneBackoff {
			t.Fatalf("lane backoff: got (%s, %s)", cls.EffectiveStatus, cls.ReasonCode)
		}

		rawInactiveLane := map[string]any{
			"access_token": "tok-lane-off",
			"status":       "正常",
			"quota":        10,
			"lane_backoff_summary": map[string]any{
				"active": false,
				"lanes":  []any{"pro"},
			},
		}
		if cls := ClassifyEffectiveAccount(rawInactiveLane, nil, reg, asOf); cls.EffectiveStatus != EffectiveStatusNormal {
			t.Fatalf("inactive lane backoff should be normal, got (%s, %s)", cls.EffectiveStatus, cls.ReasonCode)
		}
	})
}

func TestEffectiveStatus_QuotaAndCreditsInvariants(t *testing.T) {
	reg := channels.Default()
	asOf := time.Date(2026, 12, 28, 8, 0, 0, 0, time.UTC)

	t.Run("unknown quota never limited", func(t *testing.T) {
		raw := map[string]any{
			"access_token":           "tok-unk",
			"source_type":            "web",
			"status":                 "正常",
			"quota":                  0,
			"image_quota_unknown":    true,
			"last_remote_checked_at": "2026-12-28T07:50:00Z",
		}
		cls := ClassifyEffectiveAccount(raw, nil, reg, asOf)
		if cls.EffectiveStatus != EffectiveStatusNormal || !cls.QuotaUnknown {
			t.Fatalf("unknown quota must be normal & QuotaUnknown=true, got %+v", cls)
		}
	})

	t.Run("unlimited negative quota never limited", func(t *testing.T) {
		raw := map[string]any{
			"access_token":           "tok-inf",
			"source_type":            "codex",
			"status":                 "正常",
			"quota":                  -1,
			"last_remote_checked_at": "",
		}
		snap, ok := SnapshotFromRaw(raw)
		if !ok {
			t.Fatalf("SnapshotFromRaw failed")
		}
		cls := ClassifyEffectiveAccount(raw, &snap, reg, asOf)
		if cls.EffectiveStatus != EffectiveStatusNormal || !cls.QuotaUnlimited {
			t.Fatalf("negative quota must be normal & QuotaUnlimited=true, got %+v", cls)
		}
	})

	t.Run("unconfirmed local zero never limited vs confirmed zero limited", func(t *testing.T) {
		unconfirmed := map[string]any{
			"access_token": "tok-unconf",
			"source_type":  "web",
			"status":       "正常",
			"quota":        0,
		}
		if cls := ClassifyEffectiveAccount(unconfirmed, nil, reg, asOf); cls.EffectiveStatus != EffectiveStatusNormal {
			t.Fatalf("unconfirmed local zero must stay normal, got %+v", cls)
		}

		confirmedByProbe := map[string]any{
			"access_token":      "tok-conf-1",
			"source_type":       "web",
			"status":            "正常",
			"quota":             0,
			"last_probe_result": "exhausted",
		}
		if cls := ClassifyEffectiveAccount(confirmedByProbe, nil, reg, asOf); cls.EffectiveStatus != EffectiveStatusLimited || cls.ReasonCode != ReasonQuotaExhausted {
			t.Fatalf("confirmed zero by probe must be limited/quota_exhausted, got %+v", cls)
		}

		confirmedByCheck := map[string]any{
			"access_token":           "tok-conf-2",
			"source_type":            "web",
			"status":                 "正常",
			"quota":                  0,
			"last_remote_checked_at": "2026-12-28T07:55:00Z",
		}
		if cls := ClassifyEffectiveAccount(confirmedByCheck, nil, reg, asOf); cls.EffectiveStatus != EffectiveStatusLimited || cls.ReasonCode != ReasonQuotaExhausted {
			t.Fatalf("confirmed zero by checked_at must be limited/quota_exhausted, got %+v", cls)
		}

		confirmedByMS := map[string]any{
			"access_token":           "tok-conf-3",
			"source_type":            "web",
			"status":                 "正常",
			"quota":                  0,
			"last_remote_checked_ms": 1766908500000,
		}
		if cls := ClassifyEffectiveAccount(confirmedByMS, nil, reg, asOf); cls.EffectiveStatus != EffectiveStatusLimited || cls.ReasonCode != ReasonQuotaExhausted {
			t.Fatalf("confirmed zero by checked_ms must be limited/quota_exhausted, got %+v", cls)
		}
	})

	t.Run("vivify and igly credits thresholds and unknown credits", func(t *testing.T) {
		vivifyLow := map[string]any{
			"session_token":     "viv-low",
			"source_type":       "vivify",
			"status":            "正常",
			"remaining_credits": VivifyMinCreditCost - 1,
		}
		if cls := ClassifyEffectiveAccount(vivifyLow, nil, reg, asOf); cls.EffectiveStatus != EffectiveStatusLimited || cls.ReasonCode != ReasonCreditsInsufficient {
			t.Fatalf("vivify below min cost: got %+v", cls)
		}

		vivifyOK := map[string]any{
			"session_token":     "viv-ok",
			"source_type":       "vivify",
			"status":            "正常",
			"remaining_credits": VivifyMinCreditCost,
		}
		if cls := ClassifyEffectiveAccount(vivifyOK, nil, reg, asOf); cls.EffectiveStatus != EffectiveStatusNormal || cls.QuotaValue != VivifyMinCreditCost {
			t.Fatalf("vivify at min cost: got %+v", cls)
		}

		vivifyUnknown := map[string]any{
			"session_token":       "viv-unk",
			"source_type":         "vivify",
			"status":              "正常",
			"image_quota_unknown": true,
		}
		if cls := ClassifyEffectiveAccount(vivifyUnknown, nil, reg, asOf); cls.EffectiveStatus != EffectiveStatusNormal || !cls.QuotaUnknown {
			t.Fatalf("vivify unknown credits must stay normal & unknown, got %+v", cls)
		}

		iglyLow := map[string]any{
			"cookie":            "sid=igly-low",
			"source_type":       "igly",
			"status":            "正常",
			"remaining_credits": IglyMinCreditCost - 1,
		}
		if cls := ClassifyEffectiveAccount(iglyLow, nil, reg, asOf); cls.EffectiveStatus != EffectiveStatusLimited || cls.ReasonCode != ReasonCreditsInsufficient {
			t.Fatalf("igly below min cost: got %+v", cls)
		}

		iglyOK := map[string]any{
			"cookie":            "sid=igly-ok",
			"source_type":       "igly",
			"status":            "正常",
			"remaining_credits": IglyMinCreditCost,
		}
		if cls := ClassifyEffectiveAccount(iglyOK, nil, reg, asOf); cls.EffectiveStatus != EffectiveStatusNormal || cls.QuotaValue != IglyMinCreditCost {
			t.Fatalf("igly at min cost: got %+v", cls)
		}

		iglyUnconfirmedZero := map[string]any{
			"cookie":      "sid=igly-unconf",
			"source_type": "igly",
			"status":      "正常",
			"quota":       0,
		}
		if cls := ClassifyEffectiveAccount(iglyUnconfirmedZero, nil, reg, asOf); cls.EffectiveStatus != EffectiveStatusNormal {
			t.Fatalf("igly unconfirmed local zero must stay normal, got %+v", cls)
		}
	})

	t.Run("credits image_quota_unknown beats stale remaining_credits for vivify and igly", func(t *testing.T) {
		raws := []map[string]any{
			{
				"id":                  "viv-unk-stale-zero",
				"session_token":       "viv-s-0",
				"source_type":         "vivify",
				"status":              "正常",
				"image_quota_unknown": true,
				"remaining_credits":   0,
			},
			{
				"id":                  "viv-unk-stale-low",
				"session_token":       "viv-s-low",
				"source_type":         "vivify",
				"status":              "正常",
				"image_quota_unknown": true,
				"remaining_credits":   VivifyMinCreditCost - 1,
			},
			{
				"id":                  "viv-unk-stale-high",
				"session_token":       "viv-s-high",
				"source_type":         "vivify",
				"status":              "正常",
				"image_quota_unknown": true,
				"remaining_credits":   120,
			},
			{
				"id":                  "igly-unk-stale-low",
				"cookie":              "sid=igly-s-low",
				"source_type":         "igly",
				"status":              "正常",
				"image_quota_unknown": true,
				"remaining_credits":   IglyMinCreditCost - 1,
			},
			{
				"id":                  "igly-unk-stale-nested",
				"cookie":              "sid=igly-s-nested",
				"source_type":         "igly",
				"status":              "正常",
				"image_quota_unknown": true,
				"credits":             map[string]any{"remaining": 2},
			},
		}

		for _, raw := range raws {
			cls := ClassifyEffectiveAccount(raw, nil, reg, asOf)
			if cls.EffectiveStatus != EffectiveStatusNormal || cls.ReasonCode != ReasonNormal || !cls.QuotaUnknown || cls.QuotaKnown {
				t.Fatalf("account %v with image_quota_unknown=true must be normal/unknown (not limited or known credits), got %+v", raw["id"], cls)
			}
		}

		// 同时间戳运行态快照（!runtimeProbeNewer）带 ImageQuotaUnknown=true 且 raw 残留旧 remaining_credits=0
		checkedAt := asOf.Add(-5 * time.Minute)
		rawWithSnap := map[string]any{
			"id":                     "viv-unk-rt",
			"session_token":          "viv-s-rt",
			"source_type":            "vivify",
			"status":                 "正常",
			"image_quota_unknown":    true,
			"remaining_credits":      0,
			"last_remote_checked_at": checkedAt.Format(time.RFC3339),
		}
		snap, ok := SnapshotFromRaw(rawWithSnap)
		if !ok {
			t.Fatalf("SnapshotFromRaw failed for viv-unk-rt")
		}
		if cls := ClassifyEffectiveAccount(rawWithSnap, &snap, reg, asOf); cls.EffectiveStatus != EffectiveStatusNormal || !cls.QuotaUnknown {
			t.Fatalf("same-timestamp runtime unknown credits must stay normal/unknown, got %+v", cls)
		}

		summary := SummarizeAccounts(raws, nil, reg, asOf)
		if summary.ByStatus != (StatusCounts{Normal: len(raws)}) {
			t.Fatalf("summary by_status = %+v, want all %d normal", summary.ByStatus, len(raws))
		}
		if summary.TotalCredits != 0 {
			t.Fatalf("stale remaining_credits on unknown-quota accounts must not inflate total_credits, got %d", summary.TotalCredits)
		}
		if summary.UnknownQuotaCount != len(raws) {
			t.Fatalf("summary unknown_quota_count = %d, want %d", summary.UnknownQuotaCount, len(raws))
		}
		if viv := summary.ByChannel["vivify"]; viv.CreditsTotal == nil || *viv.CreditsTotal != 0 || viv.UnknownQuotaCount != 3 {
			t.Fatalf("vivify summary = %+v, want credits=0 unknown=3", viv)
		}
		if ig := summary.ByChannel["igly"]; ig.CreditsTotal == nil || *ig.CreditsTotal != 0 || ig.UnknownQuotaCount != 2 {
			t.Fatalf("igly summary = %+v, want credits=0 unknown=2", ig)
		}
	})
}

func TestSummarizeAccounts_AggregationSeparationAndZeroSecrets(t *testing.T) {
	reg := channels.Default()
	asOf := time.Date(2026, 12, 28, 8, 30, 0, 0, time.UTC)

	raws := []map[string]any{
		{
			"id":            "cg-web-1",
			"access_token":  "secret-access-token-1",
			"refresh_token": "secret-refresh-token-1",
			"email":         "alice@example.com",
			"proxy":         "http://user:pass@proxy.local:8080",
			"source_type":   "web",
			"status":        "正常",
			"quota":         25,
		},
		{
			"id":           "cg-codex-1",
			"access_token": "secret-access-token-2",
			"source_type":  "codex",
			"status":       "正常",
			"quota":        -1,
		},
		{
			"id":                  "cg-web-unk",
			"access_token":        "secret-access-token-3",
			"source_type":         "web",
			"status":              "正常",
			"image_quota_unknown": true,
		},
		{
			"id":           "cg-disabled",
			"access_token": "secret-access-token-4",
			"source_type":  "web",
			"status":       "禁用",
			"quota":        999,
		},
		{
			"id":                "viv-1",
			"session_token":     "secret-vivify-session",
			"source_type":       "vivify",
			"status":            "正常",
			"remaining_credits": 120,
		},
		{
			"id":                "viv-low",
			"session_token":     "secret-vivify-low",
			"source_type":       "vivify",
			"status":            "正常",
			"remaining_credits": 3,
		},
		{
			"id":                "igly-1",
			"cookie":            "secret_cookie=xyz",
			"source_type":       "igly",
			"status":            "正常",
			"remaining_credits": 80,
		},
		{
			"id":          "igly-abn",
			"cookie":      "secret_cookie=bad",
			"source_type": "igly",
			"status":      "异常",
		},
	}

	summary := SummarizeAccounts(raws, nil, reg, asOf)
	if summary.AsOf != "2026-12-28T08:30:00Z" {
		t.Fatalf("as_of = %q", summary.AsOf)
	}
	if summary.Total != 8 {
		t.Fatalf("total = %d, want 8", summary.Total)
	}
	if summary.ByStatus != (StatusCounts{Normal: 5, Limited: 1, Abnormal: 1, Disabled: 1}) {
		t.Fatalf("by_status = %+v", summary.ByStatus)
	}
	// quota 与 credits 单位严格分离，且禁用账号的 999 不计入
	if summary.TotalQuota != 25 {
		t.Fatalf("total_quota = %d, want 25", summary.TotalQuota)
	}
	if summary.TotalCredits != 203 { // 120 + 3 + 80
		t.Fatalf("total_credits = %d, want 203", summary.TotalCredits)
	}
	if summary.UnlimitedQuotaCount != 1 {
		t.Fatalf("unlimited_quota_count = %d, want 1", summary.UnlimitedQuotaCount)
	}
	if summary.UnknownQuotaCount != 2 { // cg-web-unk + igly-abn (no credits/quota)
		t.Fatalf("unknown_quota_count = %d, want 2", summary.UnknownQuotaCount)
	}

	cg := summary.ByChannel["chatgpt"]
	if cg.Total != 4 || cg.Meter != "quota" || cg.QuotaTotal == nil || *cg.QuotaTotal != 25 || cg.CreditsTotal != nil {
		t.Fatalf("chatgpt summary = %+v", cg)
	}
	viv := summary.ByChannel["vivify"]
	if viv.Total != 2 || viv.Meter != "credits" || viv.CreditsTotal == nil || *viv.CreditsTotal != 123 || viv.QuotaTotal != nil {
		t.Fatalf("vivify summary = %+v", viv)
	}
	ig := summary.ByChannel["igly"]
	if ig.Total != 2 || ig.Meter != "credits" || ig.CreditsTotal == nil || *ig.CreditsTotal != 80 || ig.QuotaTotal != nil {
		t.Fatalf("igly summary = %+v", ig)
	}

	encoded, err := json.Marshal(summary)
	if err != nil {
		t.Fatalf("marshal summary: %v", err)
	}
	body := string(encoded)
	for _, secret := range []string{
		"secret-access-token", "secret-refresh-token", "secret-vivify-session",
		"secret_cookie", "alice@example.com", "proxy.local", "user:pass",
	} {
		if strings.Contains(body, secret) {
			t.Fatalf("summary leaked secret %q in %s", secret, body)
		}
	}
}

func TestPool_RuntimeSnapshotMap_SkipsTombstones(t *testing.T) {
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	var nilPool *Pool
	if got := nilPool.RuntimeSnapshotMap(); got != nil {
		t.Fatalf("nil pool should return nil, got %+v", got)
	}

	repo := NewMemoryRepository(
		AccountSnapshot{ID: "acc-live", AccessToken: "tok-live", SourceType: "web", ChannelID: "chatgpt", Status: StatusNormal, Quota: 12},
		AccountSnapshot{ID: "acc-tomb", AccessToken: "tok-tomb", SourceType: "web", ChannelID: "chatgpt", Status: StatusNormal, Quota: 8},
	)
	pool := NewPool(repo, PoolConfig{
		Concurrency: 2,
		Now:         func() time.Time { return now },
	})

	// 占住 acc-tomb 槽位后同步移除使其成为 tombstone
	res, err := pool.Select(context.Background(), SelectOptions{
		Filter: Filter{ChannelID: "chatgpt", ExcludeIDs: []string{"acc-live"}, RequireSlot: true},
	})
	if err != nil {
		t.Fatalf("select acc-tomb: %v", err)
	}
	if err := pool.Reconcile(context.Background(), []map[string]any{
		{"id": "acc-live", "access_token": "tok-live", "source_type": "web", "channel_id": "chatgpt", "status": StatusNormal, "quota": 12},
	}, 2); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	pool.RecordImageCooldown("acc-live", 5*time.Minute, "429")

	snapMap := pool.RuntimeSnapshotMap()
	if len(snapMap) != 1 {
		t.Fatalf("RuntimeSnapshotMap len = %d, want 1 (%+v)", len(snapMap), snapMap)
	}
	live, ok := snapMap["acc-live"]
	if !ok {
		t.Fatalf("missing acc-live in RuntimeSnapshotMap")
	}
	if _, hasTomb := snapMap["acc-tomb"]; hasTomb {
		t.Fatalf("tombstone acc-tomb must not be exported")
	}
	if !live.InImageCooldown(now) {
		t.Fatalf("expected acc-live to carry live cooldown")
	}
	pool.Release(res)
}

func TestEffectiveStatus_UnlimitedQuotaWithHistoricalRemoteCheckAndRuntimePool(t *testing.T) {
	reg := channels.Default()
	checkedAt := time.Date(2026, 12, 28, 7, 50, 0, 0, time.UTC)
	asOf := time.Date(2026, 12, 28, 8, 0, 0, 0, time.UTC)

	rawUnlimited := map[string]any{
		"id":                     "acc-cg-unlim",
		"access_token":           "tok-cg-unlim",
		"source_type":            "codex",
		"status":                 "正常",
		"quota":                  -1,
		"last_remote_checked_at": checkedAt.Format(time.RFC3339),
	}

	t.Run("same timestamp runtime snapshot preserves unlimited normal and summary count", func(t *testing.T) {
		snap, ok := SnapshotFromRaw(rawUnlimited)
		if !ok {
			t.Fatalf("SnapshotFromRaw failed")
		}
		if snap.Quota != 0 || !snap.LastRemoteChecked.Equal(checkedAt) {
			t.Fatalf("unexpected SnapshotFromRaw baseline: quota=%d checked=%v", snap.Quota, snap.LastRemoteChecked)
		}

		repo := NewMemoryRepository(snap)
		pool := NewPool(repo, PoolConfig{
			Concurrency: 2,
			Now:         func() time.Time { return asOf },
		})
		runtimeMap := pool.RuntimeSnapshotMap()
		rtSnap := LookupRuntimeSnapshot(rawUnlimited, runtimeMap)
		if rtSnap == nil {
			t.Fatalf("expected runtime snapshot for acc-cg-unlim from Pool.RuntimeSnapshotMap()")
		}

		cls := ClassifyEffectiveAccount(rawUnlimited, rtSnap, reg, asOf)
		if cls.EffectiveStatus != EffectiveStatusNormal || cls.ReasonCode != ReasonNormal || !cls.QuotaUnlimited {
			t.Fatalf("historical checked unlimited account misclassified: %+v", cls)
		}

		summary := SummarizeAccounts([]map[string]any{rawUnlimited}, runtimeMap, reg, asOf)
		if summary.ByStatus != (StatusCounts{Normal: 1}) {
			t.Fatalf("summary by_status = %+v, want {Normal: 1}", summary.ByStatus)
		}
		if summary.UnlimitedQuotaCount != 1 {
			t.Fatalf("summary unlimited_quota_count = %d, want 1", summary.UnlimitedQuotaCount)
		}
		cg := summary.ByChannel["chatgpt"]
		if cg.UnlimitedQuotaCount == nil || *cg.UnlimitedQuotaCount != 1 {
			t.Fatalf("chatgpt unlimited_quota_count = %+v, want 1", cg.UnlimitedQuotaCount)
		}
	})

	t.Run("newer runtime probe overrides unlimited account", func(t *testing.T) {
		newerCheckedAt := checkedAt.Add(5 * time.Minute)

		t.Run("newer probe confirms exhausted zero", func(t *testing.T) {
			snap, ok := SnapshotFromRaw(rawUnlimited)
			if !ok {
				t.Fatalf("SnapshotFromRaw failed")
			}
			repo := NewMemoryRepository(snap)
			pool := NewPool(repo, PoolConfig{
				Concurrency: 2,
				Now:         func() time.Time { return asOf },
			})
			repo.Apply("acc-cg-unlim", func(cur AccountSnapshot) AccountSnapshot {
				cur.Quota = 0
				cur.ImageQuotaUnknown = false
				cur.LastRemoteChecked = newerCheckedAt
				return cur
			})
			runtimeMap := pool.RuntimeSnapshotMap()
			rtSnap := LookupRuntimeSnapshot(rawUnlimited, runtimeMap)
			cls := ClassifyEffectiveAccount(rawUnlimited, rtSnap, reg, asOf)
			if cls.EffectiveStatus != EffectiveStatusLimited || cls.ReasonCode != ReasonQuotaExhausted || cls.QuotaUnlimited {
				t.Fatalf("newer exhausted probe should override unlimited: got %+v", cls)
			}

			summary := SummarizeAccounts([]map[string]any{rawUnlimited}, runtimeMap, reg, asOf)
			if summary.ByStatus != (StatusCounts{Limited: 1}) || summary.UnlimitedQuotaCount != 0 {
				t.Fatalf("summary after newer exhausted probe = %+v, want limited=1 unlimited=0", summary)
			}
		})

		t.Run("newer probe sets positive finite quota", func(t *testing.T) {
			snap, ok := SnapshotFromRaw(rawUnlimited)
			if !ok {
				t.Fatalf("SnapshotFromRaw failed")
			}
			repo := NewMemoryRepository(snap)
			pool := NewPool(repo, PoolConfig{
				Concurrency: 2,
				Now:         func() time.Time { return asOf },
			})
			repo.Apply("acc-cg-unlim", func(cur AccountSnapshot) AccountSnapshot {
				cur.Quota = 18
				cur.ImageQuotaUnknown = false
				cur.LastRemoteChecked = newerCheckedAt
				return cur
			})
			runtimeMap := pool.RuntimeSnapshotMap()
			rtSnap := LookupRuntimeSnapshot(rawUnlimited, runtimeMap)
			cls := ClassifyEffectiveAccount(rawUnlimited, rtSnap, reg, asOf)
			if cls.EffectiveStatus != EffectiveStatusNormal || cls.QuotaUnlimited || !cls.QuotaKnown || cls.QuotaValue != 18 {
				t.Fatalf("newer positive probe should override unlimited: got %+v", cls)
			}
		})

		t.Run("newer probe marks quota unknown", func(t *testing.T) {
			snap, ok := SnapshotFromRaw(rawUnlimited)
			if !ok {
				t.Fatalf("SnapshotFromRaw failed")
			}
			repo := NewMemoryRepository(snap)
			pool := NewPool(repo, PoolConfig{
				Concurrency: 2,
				Now:         func() time.Time { return asOf },
			})
			repo.Apply("acc-cg-unlim", func(cur AccountSnapshot) AccountSnapshot {
				cur.Quota = 0
				cur.ImageQuotaUnknown = true
				cur.LastRemoteChecked = newerCheckedAt
				return cur
			})
			runtimeMap := pool.RuntimeSnapshotMap()
			rtSnap := LookupRuntimeSnapshot(rawUnlimited, runtimeMap)
			cls := ClassifyEffectiveAccount(rawUnlimited, rtSnap, reg, asOf)
			if cls.EffectiveStatus != EffectiveStatusNormal || cls.QuotaUnlimited || !cls.QuotaUnknown {
				t.Fatalf("newer unknown probe should override unlimited: got %+v", cls)
			}
		})

		t.Run("raw without checked timestamp overridden by first runtime probe", func(t *testing.T) {
			rawNoCheck := map[string]any{
				"id":           "acc-cg-unlim-nocheck",
				"access_token": "tok-cg-unlim-nocheck",
				"source_type":  "web",
				"status":       "正常",
				"quota":        -1,
			}
			snap, ok := SnapshotFromRaw(rawNoCheck)
			if !ok {
				t.Fatalf("SnapshotFromRaw failed")
			}
			repo := NewMemoryRepository(snap)
			pool := NewPool(repo, PoolConfig{
				Concurrency: 2,
				Now:         func() time.Time { return asOf },
			})
			repo.Apply("acc-cg-unlim-nocheck", func(cur AccountSnapshot) AccountSnapshot {
				cur.Quota = 0
				cur.ImageQuotaUnknown = false
				cur.LastRemoteChecked = newerCheckedAt
				return cur
			})
			runtimeMap := pool.RuntimeSnapshotMap()
			rtSnap := LookupRuntimeSnapshot(rawNoCheck, runtimeMap)
			cls := ClassifyEffectiveAccount(rawNoCheck, rtSnap, reg, asOf)
			if cls.EffectiveStatus != EffectiveStatusLimited || cls.ReasonCode != ReasonQuotaExhausted || cls.QuotaUnlimited {
				t.Fatalf("first runtime probe on unchecked unlimited account should override: got %+v", cls)
			}
		})
	})
}
