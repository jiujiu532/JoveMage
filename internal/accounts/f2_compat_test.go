package accounts

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit"
	"github.com/jiujiu532/jovemage/internal/transport"
)

func TestF2Compat_EffectiveClassificationQuotaStateAndZeroQuotaCount(t *testing.T) {
	reg := channels.Default()
	checkedAt := time.Date(2026, 12, 29, 7, 50, 0, 0, time.UTC)
	asOf := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)

	t.Run("QuotaState and QuotaValuePtr cover unlimited, known, confirmed zero, unconfirmed zero, unknown, credits", func(t *testing.T) {
		raws := []struct {
			name        string
			raw         map[string]any
			rt          *AccountSnapshot
			wantState   string
			wantVal     *int
			wantStatus  string
			wantMeter   string
		}{
			{
				name: "unlimited negative quota without runtime",
				raw: map[string]any{
					"id":           "cg-unlim-1",
					"access_token": "tok-u1",
					"source_type":  "codex",
					"status":       "正常",
					"quota":        -1,
				},
				wantState:  QuotaStateUnlimited,
				wantVal:    nil,
				wantStatus: EffectiveStatusNormal,
				wantMeter:  "quota",
			},
			{
				name: "unlimited negative quota with same timestamp runtime snapshot",
				raw: map[string]any{
					"id":                     "cg-unlim-2",
					"access_token":           "tok-u2",
					"source_type":            "web",
					"status":                 "正常",
					"quota":                  -1,
					"last_remote_checked_at": checkedAt.Format(time.RFC3339),
				},
				rt: &AccountSnapshot{
					ID:                "cg-unlim-2",
					AccessToken:       "tok-u2",
					SourceType:        "web",
					ChannelID:         "chatgpt",
					Status:            StatusNormal,
					Quota:             0,
					LastRemoteChecked: checkedAt,
				},
				wantState:  QuotaStateUnlimited,
				wantVal:    nil,
				wantStatus: EffectiveStatusNormal,
				wantMeter:  "quota",
			},
			{
				name: "unlimited overridden by newer runtime confirmed zero",
				raw: map[string]any{
					"id":                     "cg-unlim-over-0",
					"access_token":           "tok-u3",
					"source_type":            "web",
					"status":                 "正常",
					"quota":                  -1,
					"last_remote_checked_at": checkedAt.Format(time.RFC3339),
				},
				rt: &AccountSnapshot{
					ID:                "cg-unlim-over-0",
					AccessToken:       "tok-u3",
					SourceType:        "web",
					ChannelID:         "chatgpt",
					Status:            StatusNormal,
					Quota:             0,
					ImageQuotaUnknown: false,
					LastRemoteChecked: checkedAt.Add(3 * time.Minute),
				},
				wantState:  QuotaStateKnown,
				wantVal:    intPtrForTest(0),
				wantStatus: EffectiveStatusLimited,
				wantMeter:  "quota",
			},
			{
				name: "unconfirmed local zero must be unknown and nil value",
				raw: map[string]any{
					"id":           "cg-unconf-0",
					"access_token": "tok-unconf",
					"source_type":  "web",
					"status":       "正常",
					"quota":        0,
				},
				wantState:  QuotaStateUnknown,
				wantVal:    nil,
				wantStatus: EffectiveStatusNormal,
				wantMeter:  "quota",
			},
			{
				name: "confirmed zero by remote check",
				raw: map[string]any{
					"id":                     "cg-conf-0",
					"access_token":           "tok-conf0",
					"source_type":            "web",
					"status":                 "正常",
					"quota":                  0,
					"last_remote_checked_at": checkedAt.Format(time.RFC3339),
				},
				wantState:  QuotaStateKnown,
				wantVal:    intPtrForTest(0),
				wantStatus: EffectiveStatusLimited,
				wantMeter:  "quota",
			},
			{
				name: "explicit image_quota_unknown",
				raw: map[string]any{
					"id":                  "cg-unk",
					"access_token":        "tok-unk",
					"source_type":         "web",
					"status":              "正常",
					"quota":               0,
					"image_quota_unknown": true,
				},
				wantState:  QuotaStateUnknown,
				wantVal:    nil,
				wantStatus: EffectiveStatusNormal,
				wantMeter:  "quota",
			},
			{
				name: "vivify confirmed zero credits",
				raw: map[string]any{
					"id":                "viv-zero",
					"session_token":     "sess-v0",
					"source_type":       "vivify",
					"status":            "正常",
					"remaining_credits": 0,
				},
				wantState:  QuotaStateKnown,
				wantVal:    intPtrForTest(0),
				wantStatus: EffectiveStatusLimited,
				wantMeter:  "credits",
			},
			{
				name: "vivify unknown credits beats stale remaining_credits 0",
				raw: map[string]any{
					"id":                  "viv-unk",
					"session_token":       "sess-vunk",
					"source_type":         "vivify",
					"status":              "正常",
					"image_quota_unknown": true,
					"remaining_credits":   0,
				},
				wantState:  QuotaStateUnknown,
				wantVal:    nil,
				wantStatus: EffectiveStatusNormal,
				wantMeter:  "credits",
			},
			{
				name: "igly low non-zero credits",
				raw: map[string]any{
					"id":                "ig-low",
					"cookie":            "sid=ig-low",
					"source_type":       "igly",
					"status":            "正常",
					"remaining_credits": 4,
				},
				wantState:  QuotaStateKnown,
				wantVal:    intPtrForTest(4),
				wantStatus: EffectiveStatusLimited,
				wantMeter:  "credits",
			},
		}

		for _, tc := range raws {
			t.Run(tc.name, func(t *testing.T) {
				cls := ClassifyEffectiveAccount(tc.raw, tc.rt, reg, asOf)
				if cls.MeterKind != tc.wantMeter {
					t.Fatalf("MeterKind = %q, want %q", cls.MeterKind, tc.wantMeter)
				}
				if cls.EffectiveStatus != tc.wantStatus {
					t.Fatalf("EffectiveStatus = %q, want %q", cls.EffectiveStatus, tc.wantStatus)
				}
				if gotState := cls.QuotaState(); gotState != tc.wantState {
					t.Fatalf("QuotaState() = %q, want %q (cls=%+v)", gotState, tc.wantState, cls)
				}
				gotVal := cls.QuotaValuePtr()
				if tc.wantVal == nil {
					if gotVal != nil {
						t.Fatalf("QuotaValuePtr() = %d, want nil", *gotVal)
					}
				} else if gotVal == nil || *gotVal != *tc.wantVal {
					t.Fatalf("QuotaValuePtr() = %v, want %d", gotVal, *tc.wantVal)
				}
			})
		}
	})

	t.Run("SummarizeAccounts ZeroQuotaCount aligns with non-disabled aggregation scope", func(t *testing.T) {
		rawAccounts := []map[string]any{
			// chatgpt: 1 positive (12), 1 unlimited (-1), 1 confirmed zero, 1 unconfirmed zero, 1 unknown, 1 disabled confirmed zero
			{"id": "cg-pos", "access_token": "tok-cg-pos", "source_type": "web", "status": "正常", "quota": 12},
			{"id": "cg-unlim", "access_token": "tok-cg-unlim", "source_type": "codex", "status": "正常", "quota": -1},
			{"id": "cg-zero-ok", "access_token": "tok-cg-z1", "source_type": "web", "status": "正常", "quota": 0, "last_remote_checked_at": checkedAt.Format(time.RFC3339)},
			{"id": "cg-zero-unconf", "access_token": "tok-cg-z2", "source_type": "web", "status": "正常", "quota": 0},
			{"id": "cg-unk", "access_token": "tok-cg-unk", "source_type": "web", "status": "正常", "image_quota_unknown": true},
			{"id": "cg-dis-zero", "access_token": "tok-cg-dis", "source_type": "web", "status": "禁用", "quota": 0, "last_remote_checked_at": checkedAt.Format(time.RFC3339)},
			// vivify: 1 confirmed zero, 1 low non-zero (3), 1 unknown w/ stale 0, 1 disabled confirmed zero
			{"id": "viv-zero", "session_token": "v-z1", "source_type": "vivify", "status": "正常", "remaining_credits": 0},
			{"id": "viv-low", "session_token": "v-l1", "source_type": "vivify", "status": "正常", "remaining_credits": 3},
			{"id": "viv-unk", "session_token": "v-u1", "source_type": "vivify", "status": "正常", "image_quota_unknown": true, "remaining_credits": 0},
			{"id": "viv-dis-zero", "session_token": "v-d1", "source_type": "vivify", "status": "禁用", "remaining_credits": 0},
			// igly: 2 confirmed zero (1 normal->limited, 1 abnormal), 1 positive (25), 1 unconfirmed local zero
			{"id": "ig-zero-1", "cookie": "sid=ig-z1", "source_type": "igly", "status": "正常", "remaining_credits": 0},
			{"id": "ig-zero-abn", "cookie": "sid=ig-z2", "source_type": "igly", "status": "异常", "remaining_credits": 0},
			{"id": "ig-pos", "cookie": "sid=ig-p1", "source_type": "igly", "status": "正常", "remaining_credits": 25},
			{"id": "ig-unconf", "cookie": "sid=ig-u1", "source_type": "igly", "status": "正常", "quota": 0},
		}

		summary := SummarizeAccounts(rawAccounts, nil, reg, asOf)
		if summary.ZeroQuotaCount != 4 {
			t.Fatalf("summary.ZeroQuotaCount = %d, want 4 (1 chatgpt + 1 vivify + 2 igly; excluding disabled & unconfirmed)", summary.ZeroQuotaCount)
		}
		if got := summary.ByChannel["chatgpt"].ZeroQuotaCount; got != 1 {
			t.Fatalf("chatgpt.ZeroQuotaCount = %d, want 1", got)
		}
		if got := summary.ByChannel["vivify"].ZeroQuotaCount; got != 1 {
			t.Fatalf("vivify.ZeroQuotaCount = %d, want 1", got)
		}
		if got := summary.ByChannel["igly"].ZeroQuotaCount; got != 2 {
			t.Fatalf("igly.ZeroQuotaCount = %d, want 2", got)
		}

		// 验证 summary.UnknownQuotaCount 与列表逐条 ClassifyEffectiveAccount(QuotaState() == "unknown") 口径 100% 同源对账
		//（含未经远程探活确认的本地零额账号 cg-zero-unconf 与 ig-unconf）。
		listUnknownTotal := 0
		listUnknownByChannel := map[string]int{}
		for _, raw := range rawAccounts {
			cls := ClassifyEffectiveAccount(raw, nil, reg, asOf)
			if cls.EffectiveStatus == EffectiveStatusDisabled {
				continue
			}
			if cls.QuotaState() == QuotaStateUnknown {
				listUnknownTotal++
				listUnknownByChannel[cls.ChannelID]++
			}
		}
		if summary.UnknownQuotaCount != 4 || summary.UnknownQuotaCount != listUnknownTotal {
			t.Fatalf("summary.UnknownQuotaCount = %d, list unknown count = %d, want 4", summary.UnknownQuotaCount, listUnknownTotal)
		}
		for _, chID := range []string{"chatgpt", "vivify", "igly"} {
			if got, want := summary.ByChannel[chID].UnknownQuotaCount, listUnknownByChannel[chID]; got != want {
				t.Fatalf("channel %s UnknownQuotaCount = %d, list unknown count = %d", chID, got, want)
			}
		}
		if summary.ByChannel["chatgpt"].UnknownQuotaCount != 2 || summary.ByChannel["vivify"].UnknownQuotaCount != 1 || summary.ByChannel["igly"].UnknownQuotaCount != 1 {
			t.Fatalf("unexpected per-channel UnknownQuotaCount: chatgpt=%d vivify=%d igly=%d",
				summary.ByChannel["chatgpt"].UnknownQuotaCount,
				summary.ByChannel["vivify"].UnknownQuotaCount,
				summary.ByChannel["igly"].UnknownQuotaCount)
		}

		rawJSON, err := json.Marshal(summary)
		if err != nil {
			t.Fatalf("marshal summary: %v", err)
		}
		if !strings.Contains(string(rawJSON), `"zero_quota_count":4`) || !strings.Contains(string(rawJSON), `"unknown_quota_count":4`) {
			t.Fatalf("serialized summary missing expected counts: %s", rawJSON)
		}
	})
}

func TestF2Compat_StableOpaqueAccountIDZeroCredentialLeak(t *testing.T) {
	cases := []struct {
		name      string
		raw       map[string]any
		wantExact string
		forbidden []string
	}{
		{
			name:      "explicit safe id",
			raw:       map[string]any{"id": "acc-safe-1", "access_token": "secret-at-1", "source_type": "web"},
			wantExact: "acc-safe-1",
			forbidden: []string{"secret-at-1"},
		},
		{
			name:      "derived opaque id from access_token",
			raw:       map[string]any{"access_token": "secret-at-2", "source_type": "web"},
			wantExact: opaqueAccountID("secret-at-2"),
			forbidden: []string{"secret-at-2"},
		},
		{
			name:      "corrupt id equal to refresh_token must hash instead of leak",
			raw:       map[string]any{"id": "rt-secret-999", "access_token": "at-999", "refresh_token": "rt-secret-999", "source_type": "web"},
			wantExact: opaqueAccountID("at-999"),
			forbidden: []string{"rt-secret-999", "at-999"},
		},
		{
			name:      "corrupt id equal to cookie must hash instead of leak",
			raw:       map[string]any{"id": "sid=igly-secret-cookie", "cookie": "sid=igly-secret-cookie", "source_type": "igly"},
			wantExact: opaqueCookieID("sid=igly-secret-cookie"),
			forbidden: []string{"sid=igly-secret-cookie"},
		},
		{
			name:      "incomplete account without credentials keeps safe explicit id",
			raw:       map[string]any{"id": "cg-incomplete-1", "source_type": "web", "status": "incomplete"},
			wantExact: "cg-incomplete-1",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := StableOpaqueAccountID(tc.raw, nil)
			if got != tc.wantExact {
				t.Fatalf("StableOpaqueAccountID() = %q, want %q", got, tc.wantExact)
			}
			for _, bad := range tc.forbidden {
				if strings.Contains(got, bad) {
					t.Fatalf("StableOpaqueAccountID leaked credential %q in %q", bad, got)
				}
			}
		})
	}
}

func TestF2Compat_StrictIDWritePaths_JSONAndSQL(t *testing.T) {
	runSuite := func(t *testing.T, accRepo AccountRepository, grpRepo AccountGroupRepository, loadItems func() []map[string]any) {
		ctx := context.Background()
		actor := Actor{ID: "admin-f2"}

		if _, err := grpRepo.Upsert(ctx, AccountGroupUpsert{
			ID:      "team-a",
			Name:    "Team A",
			Enabled: true,
		}, WriteMeta{}, actor); err != nil {
			t.Fatalf("upsert group: %v", err)
		}

		// 创建两个账号：一个带显式 id，一个无显式 id（派生 token:<10hex>），外加一个 Vivify session 账号
		createRes, err := accRepo.Create(ctx, AccountCreateInput{
			Accounts: []map[string]any{
				{"id": "acc-explicit-1", "access_token": "tok-secret-explicit-1", "user_id": "uid-alias-1", "source_type": "web", "status": "正常", "quota": 5},
				{"access_token": "tok-secret-derived-2", "source_type": "codex", "status": "正常", "quota": 8},
				{"session_token": "viv-secret-session-3", "source_type": "vivify", "status": "正常", "remaining_credits": 30},
			},
			ReturnItems: true,
		}, WriteMeta{}, actor)
		if err != nil || createRes.Added != 3 {
			t.Fatalf("create failed: res=%+v err=%v", createRes, err)
		}
		derivedID2 := opaqueAccountID("tok-secret-derived-2")
		derivedID3 := opaqueAccountID("viv-secret-session-3")

		// 1. Update 严格模式：传真实 access_token / session_token / user_id 到 AccountID 必须 404，绝不误匹配或新增
		disabledStatus := StatusDisabled
		for _, badLookup := range []string{"tok-secret-explicit-1", "tok-secret-derived-2", "viv-secret-session-3", "uid-alias-1"} {
			_, updErr := accRepo.Update(ctx, AccountUpdateInput{
				AccountID:    badLookup,
				HasAccountID: true,
				Status:       &disabledStatus,
			}, WriteMeta{}, actor)
			var notFound *NotFoundError
			if !errors.As(updErr, &notFound) {
				t.Fatalf("Update(AccountID=%q) err=%v, want *NotFoundError", badLookup, updErr)
			}
		}
		// 空 AccountID（HasAccountID=true）即使带了合法 AccessToken 也必须返回 ValidationError 绝不回落
		_, emptyUpdErr := accRepo.Update(ctx, AccountUpdateInput{
			AccountID:    "",
			HasAccountID: true,
			AccessToken:  "tok-secret-explicit-1",
			Status:       &disabledStatus,
		}, WriteMeta{}, actor)
		var valErr *ValidationError
		if !errors.As(emptyUpdErr, &valErr) {
			t.Fatalf("Update(empty HasAccountID) err=%v, want *ValidationError", emptyUpdErr)
		}
		// 正确不透明 ID 可原地替换 access_token 且保持 ID 不变
		newTok2 := "tok-secret-derived-2-rotated"
		updRes, err := accRepo.Update(ctx, AccountUpdateInput{
			AccountID:      derivedID2,
			HasAccountID:   true,
			NewAccessToken: &newTok2,
		}, WriteMeta{}, actor)
		if err != nil || updRes.Updated != 1 || cleanAccountString(updRes.Item["id"]) != derivedID2 || cleanAccountString(updRes.Item["access_token"]) != newTok2 {
			t.Fatalf("strict Update by derivedID2 failed: res=%+v err=%v", updRes, err)
		}

		// 2. BatchUpdate 严格模式：空集/互斥报 ValidationError；传真实凭据不匹配且不回显明文
		if _, err := accRepo.BatchUpdate(ctx, AccountBatchUpdateInput{AccountIDs: []string{}, HasAccountIDs: true, Action: "disable"}, WriteMeta{}, actor); !errors.As(err, &valErr) {
			t.Fatalf("BatchUpdate empty account_ids err=%v, want *ValidationError", err)
		}
		if _, err := accRepo.BatchUpdate(ctx, AccountBatchUpdateInput{AccountIDs: []string{"acc-explicit-1"}, AccessTokens: []string{"tok-secret-explicit-1"}, Action: "disable"}, WriteMeta{}, actor); !errors.As(err, &valErr) {
			t.Fatalf("BatchUpdate mixed err=%v, want *ValidationError", err)
		}
		batchMiss, err := accRepo.BatchUpdate(ctx, AccountBatchUpdateInput{
			AccountIDs:    []string{"tok-secret-explicit-1", "viv-secret-session-3"},
			HasAccountIDs: true,
			Action:        "disable",
		}, WriteMeta{}, actor)
		if err != nil || batchMiss.Updated != 0 || len(batchMiss.Errors) != 2 {
			t.Fatalf("BatchUpdate with raw creds should miss: res=%+v err=%v", batchMiss, err)
		}
		for _, msg := range batchMiss.Errors {
			if strings.Contains(msg, "tok-secret-explicit-1") || strings.Contains(msg, "viv-secret-session-3") {
				t.Fatalf("BatchUpdate error leaked raw credential: %q", msg)
			}
		}
		batchHit, err := accRepo.BatchUpdate(ctx, AccountBatchUpdateInput{
			AccountIDs:    []string{"acc-explicit-1", derivedID3},
			HasAccountIDs: true,
			Action:        "disable",
		}, WriteMeta{}, actor)
		if err != nil || batchHit.Updated != 2 {
			t.Fatalf("BatchUpdate by opaque IDs failed: res=%+v err=%v", batchHit, err)
		}

		// 3. Bind 严格模式：空集/互斥报 ValidationError；传真实凭据不匹配且不回显明文
		if _, err := grpRepo.Bind(ctx, AccountGroupBind{AccountIDs: []string{}, HasAccountIDs: true, GroupID: "team-a"}, WriteMeta{}, actor); !errors.As(err, &valErr) {
			t.Fatalf("Bind empty account_ids err=%v, want *ValidationError", err)
		}
		if _, err := grpRepo.Bind(ctx, AccountGroupBind{AccountIDs: []string{"acc-explicit-1"}, AccessTokens: []string{"tok-secret-explicit-1"}, GroupID: "team-a"}, WriteMeta{}, actor); !errors.As(err, &valErr) {
			t.Fatalf("Bind mixed err=%v, want *ValidationError", err)
		}
		bindMiss, err := grpRepo.Bind(ctx, AccountGroupBind{
			AccountIDs:    []string{"tok-secret-explicit-1"},
			HasAccountIDs: true,
			GroupID:       "team-a",
		}, WriteMeta{}, actor)
		if err != nil || bindMiss.Updated != 0 || len(bindMiss.Errors) != 1 {
			t.Fatalf("Bind with raw cred should miss: res=%+v err=%v", bindMiss, err)
		}
		if strings.Contains(bindMiss.Errors[0], "tok-secret-explicit-1") {
			t.Fatalf("Bind error leaked raw credential: %q", bindMiss.Errors[0])
		}
		bindHit, err := grpRepo.Bind(ctx, AccountGroupBind{
			AccountIDs:    []string{"acc-explicit-1", derivedID2},
			HasAccountIDs: true,
			GroupID:       "team-a",
		}, WriteMeta{}, actor)
		if err != nil || bindHit.Updated != 2 {
			t.Fatalf("Bind by opaque IDs failed: res=%+v err=%v", bindHit, err)
		}

		// 4. Delete 严格模式：空集/互斥报 ValidationError；传真实凭据删 0 条；传不透明 ID 精准删除
		if _, err := accRepo.Delete(ctx, AccountDeleteInput{AccountIDs: []string{}, HasAccountIDs: true}, WriteMeta{}, actor); !errors.As(err, &valErr) {
			t.Fatalf("Delete empty account_ids err=%v, want *ValidationError", err)
		}
		if _, err := accRepo.Delete(ctx, AccountDeleteInput{AccountIDs: []string{"acc-explicit-1"}, Tokens: []string{"tok-secret-explicit-1"}}, WriteMeta{}, actor); !errors.As(err, &valErr) {
			t.Fatalf("Delete mixed err=%v, want *ValidationError", err)
		}
		delMiss, err := accRepo.Delete(ctx, AccountDeleteInput{
			AccountIDs:    []string{"tok-secret-explicit-1", newTok2, "viv-secret-session-3", "uid-alias-1"},
			HasAccountIDs: true,
		}, WriteMeta{}, actor)
		if err != nil || delMiss.Removed != 0 {
			t.Fatalf("Delete with raw creds must remove 0, got res=%+v err=%v", delMiss, err)
		}
		if got := len(loadItems()); got != 3 {
			t.Fatalf("remaining accounts after cred-miss delete = %d, want 3", got)
		}
		delHit, err := accRepo.Delete(ctx, AccountDeleteInput{
			AccountIDs:    []string{derivedID2, derivedID3},
			HasAccountIDs: true,
		}, WriteMeta{}, actor)
		if err != nil || delHit.Removed != 2 {
			t.Fatalf("Delete by opaque IDs failed: res=%+v err=%v", delHit, err)
		}
		remaining := loadItems()
		if len(remaining) != 1 || cleanAccountString(remaining[0]["id"]) != "acc-explicit-1" {
			t.Fatalf("expected only acc-explicit-1 remaining, got %#v", remaining)
		}
	}

	t.Run("JSON backend", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "config.json")
		if err := os.WriteFile(cfgPath, []byte(`{"auth-key":"test-auth"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		cfgStore, err := config.Load(config.LoadOptions{Path: cfgPath, Version: "0.9.1", Env: func(string) (string, bool) { return "", false }})
		if err != nil {
			t.Fatal(err)
		}
		writer := storage.NewJSONWriter(storage.JSONOptions{DataDir: dir})
		accountsPath, _, _ := writer.Paths()
		reader := storage.NewJSONReader(storage.JSONOptions{DataDir: dir})
		reg := proxy.LoadGroupRegistry(cfgStore.Raw())
		pool := NewPool(NewMemoryRepository(), PoolConfig{Concurrency: 2})
		domain := NewAccountsDomain(cfgStore, writer, accountsPath, reg, pool)
		domain.SetChannelRegistry(channels.Default())
		runSuite(t, NewAccountsRepository(domain), FromAccountDomain(domain), reader.LoadAccounts)
	})

	t.Run("SQL backend", func(t *testing.T) {
		now := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)
		_, _, domain, accRepo, grpRepo, _, _ := newTestSQLAccountsEnv(t, now)
		runSuite(t, accRepo, grpRepo, func() []map[string]any {
			items, err := domain.LoadRawAccounts(context.Background())
			if err != nil {
				t.Fatalf("LoadRawAccounts: %v", err)
			}
			return items
		})
	})
}

func TestF2Compat_UpdateExplicitZeroQuotaOverridesNegativeUnlimited(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"auth-key":"test-auth"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgStore, err := config.Load(config.LoadOptions{Path: cfgPath, Version: "0.9.1", Env: func(string) (string, bool) { return "", false }})
	if err != nil {
		t.Fatal(err)
	}
	writer := storage.NewJSONWriter(storage.JSONOptions{DataDir: dir})
	accountsPath, _, _ := writer.Paths()
	if err := writer.SaveAccounts(context.Background(), []map[string]any{
		{"id": "acc-unlim", "access_token": "tok-unlim", "source_type": "codex", "status": "正常", "quota": -1},
	}); err != nil {
		t.Fatal(err)
	}
	domain := NewAccountsDomain(cfgStore, writer, accountsPath, proxy.NewGroupRegistry(), NewPool(NewMemoryRepository(), PoolConfig{Concurrency: 2}))
	repo := NewAccountsRepository(domain)

	zero := 0
	res, err := repo.Update(context.Background(), AccountUpdateInput{
		AccountID:    "acc-unlim",
		HasAccountID: true,
		Quota:        &zero,
	}, WriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("Update quota -1 -> 0 failed: %v", err)
	}
	if res.Updated != 1 {
		t.Fatalf("expected Updated=1 when changing quota from -1 to 0, got %d", res.Updated)
	}
	gotQuota, ok := parseSignedInt(res.Item["quota"])
	if !ok || gotQuota != 0 {
		t.Fatalf("expected updated quota=0, got %#v", res.Item["quota"])
	}
}

func TestF2Compat_DirectProxyRoundTripAndEgressFailClosed_JSONAndSQL(t *testing.T) {
	ctx := context.Background()
	upstream := testkit.NewMockUpstream(t)
	upstream.Handle(http.MethodGet, "/ping", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	mockProxy := testkit.NewMockProxy(t, "puser", "ppass")
	tr := transport.NewGoTransport(transport.GoTransportOptions{DialTimeout: 2 * time.Second})
	t.Cleanup(func() { _ = tr.Close() })

	doViaProfile := func(t *testing.T, prof proxy.RuntimeProfile) error {
		t.Helper()
		proxyURL, requireProxy, err := prof.TransportProxy()
		if err != nil {
			return err
		}
		resp, err := tr.Do(ctx, transport.Request{
			Method:       http.MethodGet,
			URL:          upstream.BaseURL() + "/ping",
			Proxy:        proxyURL,
			RequireProxy: requireProxy,
			Timeout:      3 * time.Second,
		})
		if err != nil {
			return err
		}
		if resp.Status != http.StatusOK {
			t.Fatalf("unexpected upstream status %d", resp.Status)
		}
		return nil
	}

	runBackend := func(t *testing.T, accRepo AccountRepository, grpRepo AccountGroupRepository, reg *proxy.GroupRegistry, loadAccounts func() []map[string]any, loadGroups func() []map[string]any) {
		actor := Actor{ID: "admin-proxy"}

		// 1. 建两个账号组：g-direct 显式 direct，g-proxied 绑定活跃代理组 east，g-dead 绑定已禁用代理组 dead-pg
		if res, err := grpRepo.Upsert(ctx, AccountGroupUpsert{
			ID:      "g-direct",
			Name:    "Direct Group",
			Proxy:   "DIRECT",
			Enabled: true,
		}, WriteMeta{}, actor); err != nil {
			t.Fatalf("upsert g-direct: %v", err)
		} else if cleanAccountString(res.Group["proxy"]) != proxy.SourceDirect {
			t.Fatalf("g-direct stored proxy = %#v, want %q", res.Group["proxy"], proxy.SourceDirect)
		}

		if _, err := grpRepo.Upsert(ctx, AccountGroupUpsert{
			ID:      "g-proxied",
			Name:    "Proxied Group",
			Proxy:   "group:east",
			Enabled: true,
		}, WriteMeta{}, actor); err != nil {
			t.Fatalf("upsert g-proxied: %v", err)
		}

		if _, err := grpRepo.Upsert(ctx, AccountGroupUpsert{
			ID:      "g-dead",
			Name:    "Dead Proxy Group",
			Proxy:   "group:dead-pg",
			Enabled: true,
		}, WriteMeta{}, actor); err != nil {
			t.Fatalf("upsert g-dead: %v", err)
		}

		// 回读账号组验证 "direct" 绝不被静默改写为空或 global
		foundDirectGroup := false
		for _, g := range loadGroups() {
			if cleanAccountString(g["id"]) == "g-direct" {
				foundDirectGroup = true
				if cleanAccountString(g["proxy"]) != proxy.SourceDirect {
					t.Fatalf("reloaded g-direct proxy = %#v, want direct", g["proxy"])
				}
			}
		}
		if !foundDirectGroup {
			t.Fatal("g-direct missing on readback")
		}

		// 2. 创建账号：
		// - acc-direct：显式 "DIRECT"，即使挂在 g-proxied 组下也必须走直连；
		// - acc-inherit-proxied：proxy 留空，挂在 g-proxied 组下继承走 MockProxy；
		// - acc-inherit-direct-grp：proxy 留空，挂在 g-direct 组下继承走直连；
		// - acc-dead-group：proxy 留空，挂在 g-dead 组下（强制代理不可用，即使默认是 direct 也不得绕过）；
		// - acc-account-dead：账号本身绑 group:dead-pg，即使挂在 g-direct 下也不得绕过。
		if _, err := accRepo.Create(ctx, AccountCreateInput{
			Accounts: []map[string]any{
				{"id": "acc-direct", "access_token": "tok-d1", "source_type": "web", "group_id": "g-proxied", "proxy": "DIRECT"},
				{"id": "acc-inherit-proxied", "access_token": "tok-d2", "source_type": "web", "group_id": "g-proxied", "proxy": ""},
				{"id": "acc-inherit-direct-grp", "access_token": "tok-d3", "source_type": "web", "group_id": "g-direct", "proxy": ""},
				{"id": "acc-dead-group", "access_token": "tok-d4", "source_type": "web", "group_id": "g-dead", "proxy": ""},
				{"id": "acc-account-dead", "access_token": "tok-d5", "source_type": "web", "group_id": "g-direct", "proxy": "group:dead-pg"},
			},
			ReturnItems: true,
		}, WriteMeta{}, actor); err != nil {
			t.Fatalf("create direct-proxy test accounts: %v", err)
		}

		// 回读账号验证 acc-direct 持久化为规范小写 "direct"
		accByID := map[string]map[string]any{}
		for _, item := range loadAccounts() {
			accByID[cleanAccountString(item["id"])] = item
		}
		if got := cleanAccountString(accByID["acc-direct"]["proxy"]); got != proxy.SourceDirect {
			t.Fatalf("acc-direct readback proxy = %q, want %q", got, proxy.SourceDirect)
		}

		resolver := proxy.NewResolver(reg, proxy.NewSelector(nil, nil))

		// 场景 A：账号绑 direct -> 即使所属组绑 MockProxy 且默认代理也是 MockProxy，实测直连 MockUpstream（0 MockProxy 记录）
		mockProxy.SetAvailable(true)
		mockProxy.Reset()
		upstream.Reset()
		profDirect := resolver.Resolve(proxy.ResolveOptions{
			Account: proxy.AccountRef{
				Proxy:   cleanAccountString(accByID["acc-direct"]["proxy"]),
				GroupID: cleanAccountString(accByID["acc-direct"]["group_id"]),
			},
			Upstream: true,
		})
		if !profDirect.IsExplicitDirect() || profDirect.RequiresProxy() {
			t.Fatalf("acc-direct expected explicit direct profile, got %+v", profDirect)
		}
		if err := doViaProfile(t, profDirect); err != nil {
			t.Fatalf("acc-direct egress failed: %v", err)
		}
		if len(mockProxy.Records()) != 0 || len(upstream.Records()) != 1 {
			t.Fatalf("acc-direct should bypass proxy: proxyRecords=%d upstreamRecords=%d", len(mockProxy.Records()), len(upstream.Records()))
		}

		// 场景 B：账号留空继承 g-proxied -> 正常走 MockProxy，且 MockProxy 失效时失败且 0 直连泄露
		mockProxy.Reset()
		upstream.Reset()
		profProxied := resolver.Resolve(proxy.ResolveOptions{
			Account: proxy.AccountRef{
				Proxy:   cleanAccountString(accByID["acc-inherit-proxied"]["proxy"]),
				GroupID: cleanAccountString(accByID["acc-inherit-proxied"]["group_id"]),
			},
			Upstream: true,
		})
		if !profProxied.RequiresProxy() || profProxied.ProxyURL == "" {
			t.Fatalf("acc-inherit-proxied expected proxied profile, got %+v", profProxied)
		}
		if err := doViaProfile(t, profProxied); err != nil {
			t.Fatalf("acc-inherit-proxied egress via MockProxy failed: %v", err)
		}
		if len(mockProxy.Records()) != 1 || len(upstream.Records()) != 1 {
			t.Fatalf("acc-inherit-proxied must traverse MockProxy: proxyRecords=%d upstreamRecords=%d", len(mockProxy.Records()), len(upstream.Records()))
		}

		mockProxy.SetAvailable(false)
		mockProxy.Reset()
		upstream.Reset()
		if err := doViaProfile(t, profProxied); err == nil {
			t.Fatal("acc-inherit-proxied must fail when MockProxy is unavailable")
		}
		if len(upstream.Records()) != 0 {
			t.Fatalf("forced proxy failure leaked directly to upstream: records=%d", len(upstream.Records()))
		}
		mockProxy.SetAvailable(true)

		// 场景 C：账号组绑 direct 且账号留空 -> 即使全局默认代理指向 MockProxy，实测走直连
		mockProxy.Reset()
		upstream.Reset()
		profGroupDirect := resolver.Resolve(proxy.ResolveOptions{
			Account: proxy.AccountRef{
				Proxy:   cleanAccountString(accByID["acc-inherit-direct-grp"]["proxy"]),
				GroupID: cleanAccountString(accByID["acc-inherit-direct-grp"]["group_id"]),
			},
			Upstream: true,
		})
		if !profGroupDirect.IsExplicitDirect() || profGroupDirect.RequiresProxy() {
			t.Fatalf("acc-inherit-direct-grp expected account_group_direct, got %+v", profGroupDirect)
		}
		if err := doViaProfile(t, profGroupDirect); err != nil {
			t.Fatalf("acc-inherit-direct-grp direct egress failed: %v", err)
		}
		if len(mockProxy.Records()) != 0 || len(upstream.Records()) != 1 {
			t.Fatalf("acc-inherit-direct-grp should bypass default proxy: proxyRecords=%d upstreamRecords=%d", len(mockProxy.Records()), len(upstream.Records()))
		}

		// 场景 D：高层级强制不可用代理，绝不允许下层级 direct 静默绕过：
		// D1: 账号自身绑定 group:dead-pg，即使挂在 g-direct 组且传入 explicit=direct，直接终端 fail-closed
		upstream.Reset()
		profAccDead := resolver.Resolve(proxy.ResolveOptions{
			Account: proxy.AccountRef{
				Proxy:   cleanAccountString(accByID["acc-account-dead"]["proxy"]),
				GroupID: cleanAccountString(accByID["acc-account-dead"]["group_id"]),
			},
			Explicit: proxy.SourceDirect,
			Upstream: true,
		})
		if !profAccDead.RequiresProxy() || !errors.Is(profAccDead.ValidateEgress(), proxy.ErrProxyUnavailable) {
			t.Fatalf("acc-account-dead must fail closed even inside direct group, got profile=%+v err=%v", profAccDead, profAccDead.ValidateEgress())
		}
		if err := doViaProfile(t, profAccDead); !errors.Is(err, proxy.ErrProxyUnavailable) {
			t.Fatalf("acc-account-dead doViaProfile err=%v, want ErrProxyUnavailable", err)
		}
		if len(upstream.Records()) != 0 {
			t.Fatalf("acc-account-dead leaked directly to upstream")
		}

		// D2: 账号组绑定 group:dead-pg，下层级 explicit=direct 绝不能绕过（仍走有效默认代理而非直连）；
		// 当默认代理也设为 direct 时，必须穿透阻断并返回 ErrProxyUnavailable（0 直连泄露）。
		mockProxy.Reset()
		upstream.Reset()
		profDeadWithFallback := resolver.Resolve(proxy.ResolveOptions{
			Account: proxy.AccountRef{
				Proxy:   cleanAccountString(accByID["acc-dead-group"]["proxy"]),
				GroupID: cleanAccountString(accByID["acc-dead-group"]["group_id"]),
			},
			Explicit: proxy.SourceDirect,
			Upstream: true,
		})
		if profDeadWithFallback.IsExplicitDirect() || !profDeadWithFallback.RequiresProxy() {
			t.Fatalf("acc-dead-group must ignore lower explicit=direct, got %+v", profDeadWithFallback)
		}
		if err := doViaProfile(t, profDeadWithFallback); err != nil {
			t.Fatalf("acc-dead-group with valid default proxy fallback failed: %v", err)
		}
		if len(mockProxy.Records()) != 1 {
			t.Fatalf("acc-dead-group must traverse default proxy rather than explicit=direct: proxyRecords=%d", len(mockProxy.Records()))
		}

		prevDefault := reg.DefaultReference()
		reg.SetDefaultReference(proxy.SourceDirect)
		upstream.Reset()
		profDeadNoFallback := resolver.Resolve(proxy.ResolveOptions{
			Account: proxy.AccountRef{
				Proxy:   cleanAccountString(accByID["acc-dead-group"]["proxy"]),
				GroupID: cleanAccountString(accByID["acc-dead-group"]["group_id"]),
			},
			Explicit: proxy.SourceDirect,
			Upstream: true,
		})
		reg.SetDefaultReference(prevDefault)
		if !profDeadNoFallback.RequiresProxy() || !errors.Is(profDeadNoFallback.ValidateEgress(), proxy.ErrProxyUnavailable) {
			t.Fatalf("acc-dead-group with default=direct must fail closed, got profile=%+v err=%v", profDeadNoFallback, profDeadNoFallback.ValidateEgress())
		}
		if err := doViaProfile(t, profDeadNoFallback); !errors.Is(err, proxy.ErrProxyUnavailable) {
			t.Fatalf("acc-dead-group with default=direct doViaProfile err=%v, want ErrProxyUnavailable", err)
		}
		if len(upstream.Records()) != 0 {
			t.Fatalf("acc-dead-group with default=direct leaked directly to upstream")
		}

		// 场景 E：编辑账号将 proxy 从 direct 改为 ""（恢复继承），再改回 "DIRECT"
		emptyProxy := ""
		if res, err := accRepo.Update(ctx, AccountUpdateInput{
			AccountID:    "acc-direct",
			HasAccountID: true,
			Proxy:        &emptyProxy,
		}, WriteMeta{}, actor); err != nil || cleanAccountString(res.Item["proxy"]) != "" {
			t.Fatalf("update acc-direct -> inherit failed: res=%+v err=%v", res, err)
		}
		upperDirect := "DIRECT"
		if res, err := accRepo.Update(ctx, AccountUpdateInput{
			AccountID:    "acc-direct",
			HasAccountID: true,
			Proxy:        &upperDirect,
		}, WriteMeta{}, actor); err != nil || cleanAccountString(res.Item["proxy"]) != proxy.SourceDirect {
			t.Fatalf("update acc-direct -> DIRECT failed: res=%+v err=%v", res, err)
		}
	}

	rawProxyCfg := func() map[string]any {
		return map[string]any{
			"auth-key": "test-auth",
			"proxy":    mockProxy.ProxyURL(),
			"proxy_groups": []any{
				map[string]any{
					"id":       "east",
					"name":     "East",
					"enabled":  true,
					"strategy": "round_robin",
					"nodes": []any{
						map[string]any{"id": "n1", "name": "N1", "url": mockProxy.ProxyURL(), "enabled": true},
					},
				},
				map[string]any{
					"id":       "dead-pg",
					"name":     "Dead",
					"enabled":  false,
					"strategy": "round_robin",
					"nodes": []any{
						map[string]any{"id": "d1", "name": "D1", "url": mockProxy.ProxyURL(), "enabled": false},
					},
				},
			},
		}
	}

	t.Run("JSON backend", func(t *testing.T) {
		dir := t.TempDir()
		cfgBytes, _ := json.Marshal(rawProxyCfg())
		cfgPath := filepath.Join(dir, "config.json")
		if err := os.WriteFile(cfgPath, cfgBytes, 0o644); err != nil {
			t.Fatal(err)
		}
		cfgStore, err := config.Load(config.LoadOptions{Path: cfgPath, Version: "0.9.1", Env: func(string) (string, bool) { return "", false }})
		if err != nil {
			t.Fatal(err)
		}
		writer := storage.NewJSONWriter(storage.JSONOptions{DataDir: dir})
		accountsPath, _, _ := writer.Paths()
		reader := storage.NewJSONReader(storage.JSONOptions{DataDir: dir})
		reg := proxy.LoadGroupRegistry(cfgStore.Raw())
		pool := NewPool(NewMemoryRepository(), PoolConfig{Concurrency: 2})
		domain := NewAccountsDomain(cfgStore, writer, accountsPath, reg, pool)
		domain.SetChannelRegistry(channels.Default())
		runBackend(t, NewAccountsRepository(domain), FromAccountDomain(domain), reg, reader.LoadAccounts, cfgStore.AccountGroups)
	})

	t.Run("SQL backend", func(t *testing.T) {
		now := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)
		_, _, domain, accRepo, grpRepo, reg, _ := newTestSQLAccountsEnv(t, now)
		cfgStore, err := config.LoadFromMap(rawProxyCfg(), func(string) (string, bool) { return "", false })
		if err != nil {
			t.Fatal(err)
		}
		reg.ReloadFromConfig(cfgStore.Raw())
		domain.SetConfigStore(cfgStore)
		runBackend(t, accRepo, grpRepo, reg,
			func() []map[string]any {
				items, err := domain.LoadRawAccounts(ctx)
				if err != nil {
					t.Fatalf("LoadRawAccounts: %v", err)
				}
				return items
			},
			func() []map[string]any {
				groups, err := domain.LoadAccountGroups(ctx)
				if err != nil {
					t.Fatalf("LoadAccountGroups: %v", err)
				}
				return groups
			},
		)
	})
}

func intPtrForTest(v int) *int {
	return &v
}
