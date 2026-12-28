package accounts

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit"
)

func buildTestJWT(claims map[string]any) string {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	body, _ := json.Marshal(claims)
	payload := base64.RawURLEncoding.EncodeToString(body)
	return header + "." + payload + ".signature"
}

func TestJWTCodexDetectionAcrossCreateUpdateRefreshAndSnapshot(t *testing.T) {
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	codexJWT := buildTestJWT(map[string]any{
		"client_id": CodexOAuthClientID,
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_plan_type":  "team",
			"chatgpt_account_id": "ws-codex-001",
		},
	})
	webJWT := buildTestJWT(map[string]any{
		"client_id": "app_web_client_other",
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_plan_type":  "team",
			"chatgpt_account_id": "ws-web-002",
		},
	})

	// 1. SnapshotFromRaw 自动解析 JWT client_id / plan_type / team 工作区 chatgpt_account_id
	snapCodex, ok := SnapshotFromRaw(map[string]any{
		"access_token": codexJWT,
		"source_type":  "web",
	})
	if !ok || !snapCodex.IsCodex || snapCodex.PlanType != "team" ||
		asString(snapCodex.Fields["client_id"]) != CodexOAuthClientID ||
		asString(snapCodex.Fields["chatgpt_account_id"]) != "ws-codex-001" {
		t.Fatalf("SnapshotFromRaw codex JWT mismatch: %+v fields=%#v", snapCodex, snapCodex.Fields)
	}

	// 显式指定 line=="web" 时不覆写为 codex，但仍保留 client_id
	snapPinnedWeb, ok := SnapshotFromRaw(map[string]any{
		"access_token": codexJWT,
		"source_type":  "web",
		"line":         "web",
	})
	if !ok || snapPinnedWeb.IsCodex || asString(snapPinnedWeb.Fields["client_id"]) != CodexOAuthClientID {
		t.Fatalf("explicit line=web must override is_codex: %+v fields=%#v", snapPinnedWeb, snapPinnedWeb.Fields)
	}

	// 无 JWT client_id 时回退 is_codex 字段或 source_type=="codex"
	snapFallback1, ok := SnapshotFromRaw(map[string]any{
		"access_token": "plain-non-jwt-1",
		"source_type":  "codex",
	})
	if !ok || !snapFallback1.IsCodex {
		t.Fatalf("source_type=codex fallback failed: %+v", snapFallback1)
	}
	snapFallback2, ok := SnapshotFromRaw(map[string]any{
		"access_token": "plain-non-jwt-2",
		"source_type":  "web",
		"is_codex":     true,
	})
	if !ok || !snapFallback2.IsCodex {
		t.Fatalf("fields is_codex=true fallback failed: %+v", snapFallback2)
	}
	// 非 JWT 分支下识别 fields["client_id"] == CodexOAuthClientID，并尊重显式 line 覆盖 is_codex
	snapFallbackClientID, ok := SnapshotFromRaw(map[string]any{
		"access_token": "plain-non-jwt-3",
		"source_type":  "web",
		"client_id":    CodexOAuthClientID,
	})
	if !ok || !snapFallbackClientID.IsCodex {
		t.Fatalf("non-JWT client_id=CodexOAuthClientID must set IsCodex=true: %+v", snapFallbackClientID)
	}
	snapNonJWTPinnedWeb, ok := SnapshotFromRaw(map[string]any{
		"access_token": "plain-non-jwt-4",
		"source_type":  "codex",
		"client_id":    CodexOAuthClientID,
		"is_codex":     true,
		"line":         "web",
	})
	if !ok || snapNonJWTPinnedWeb.IsCodex {
		t.Fatalf("non-JWT explicit line=web must override IsCodex=false: %+v", snapNonJWTPinnedWeb)
	}
	snapNonJWTPinnedCodex, ok := SnapshotFromRaw(map[string]any{
		"access_token": "plain-non-jwt-5",
		"source_type":  "web",
		"line":         "codex",
	})
	if !ok || !snapNonJWTPinnedCodex.IsCodex {
		t.Fatalf("non-JWT explicit line=codex must override IsCodex=true: %+v", snapNonJWTPinnedCodex)
	}
	// syncChatGPTAccountMetadata 非 JWT 分支同样一致处理 client_id 与显式 line
	nonJWTItem := map[string]any{
		"access_token": "plain-sync-1",
		"source_type":  "web",
		"client_id":    CodexOAuthClientID,
	}
	syncChatGPTAccountMetadata(nonJWTItem, false, false)
	if !asBool(nonJWTItem["is_codex"]) {
		t.Fatalf("syncChatGPTAccountMetadata non-JWT client_id must set is_codex=true: %#v", nonJWTItem)
	}
	nonJWTItem["line"] = "web"
	syncChatGPTAccountMetadata(nonJWTItem, false, false)
	if asBool(nonJWTItem["is_codex"]) {
		t.Fatalf("syncChatGPTAccountMetadata non-JWT explicit line=web must set is_codex=false: %#v", nonJWTItem)
	}
	nonJWTItem2 := map[string]any{
		"access_token": "plain-sync-2",
		"source_type":  "web",
		"line":         "codex",
	}
	syncChatGPTAccountMetadata(nonJWTItem2, false, false)
	if !asBool(nonJWTItem2["is_codex"]) {
		t.Fatalf("syncChatGPTAccountMetadata non-JWT explicit line=codex must set is_codex=true: %#v", nonJWTItem2)
	}

	// 2. Create / Update / Refresh 全生命周期落盘与 AdminProjectAccounts 投影保留 is_codex
	_, _, repo, _, _, pool, dir := newSharedDomainRepo(t, `{"auth-key":"k"}`, nil, now)

	created, err := repo.Create(context.Background(), AccountCreateInput{
		Accounts: []map[string]any{
			{"access_token": codexJWT, "refresh_token": "rt-1", "source_type": "web"},
			{"access_token": webJWT, "refresh_token": "rt-2", "source_type": "web"},
		},
		ReturnItems: true,
	}, WriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	if created.Added != 2 || len(created.Items) != 2 {
		t.Fatalf("created = %+v", created)
	}
	byToken := map[string]map[string]any{}
	for _, item := range created.Items {
		byToken[asString(item["access_token"])] = item
	}
	if !asBool(byToken[codexJWT]["is_codex"]) || asString(byToken[codexJWT]["client_id"]) != CodexOAuthClientID {
		t.Fatalf("AdminProjectAccounts missing codex metadata: %#v", byToken[codexJWT])
	}
	if asBool(byToken[webJWT]["is_codex"]) || asString(byToken[webJWT]["client_id"]) != "app_web_client_other" {
		t.Fatalf("AdminProjectAccounts web JWT mismatch: %#v", byToken[webJWT])
	}

	// Update 替换 access_token：webJWT → codexJWT2 自动将 is_codex 切换为 true
	codexJWT2 := buildTestJWT(map[string]any{
		"client_id": CodexOAuthClientID,
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_plan_type":  "pro",
			"chatgpt_account_id": "ws-codex-009",
		},
	})
	webAccID := asString(byToken[webJWT]["id"])
	updated, err := repo.Update(context.Background(), AccountUpdateInput{
		ID:             webAccID,
		NewAccessToken: &codexJWT2,
	}, WriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("Update NewAccessToken failed: %v", err)
	}
	if !asBool(updated.Item["is_codex"]) || asString(updated.Item["client_id"]) != CodexOAuthClientID {
		t.Fatalf("Update did not sync is_codex/client_id: %#v", updated.Item)
	}

	// RefreshAccount 落盘：codexJWT → webJWT 刷新后自动同步 is_codex=false 与新 client_id
	codexAccID := asString(byToken[codexJWT]["id"])
	refresher := NewTokenRefresher(pool, repo, func(snap AccountSnapshot) (channels.CredentialRefresher, bool) {
		return stubCredRefresher{fn: func(ctx context.Context, account map[string]any) (channels.RefreshResult, error) {
			return channels.RefreshResult{
				AccessToken:  webJWT,
				RefreshToken: "rt-1-new",
			}, nil
		}}, true
	})
	refRes, err := refresher.RefreshAccount(context.Background(), codexAccID)
	if err != nil || refRes.Outcome != RefreshOutcomeUpdated {
		t.Fatalf("RefreshAccount failed: res=%+v err=%v", refRes, err)
	}
	refreshedSnap, ok := pool.GetAccount(codexAccID)
	if !ok || refreshedSnap.IsCodex || asString(refreshedSnap.Fields["client_id"]) != "app_web_client_other" {
		t.Fatalf("pool snapshot after refresh did not update is_codex/client_id: %+v fields=%#v", refreshedSnap, refreshedSnap.Fields)
	}
	diskBytes, err := os.ReadFile(filepath.Join(dir, "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(diskBytes), `"is_codex"`) || !strings.Contains(string(diskBytes), CodexOAuthClientID) {
		t.Fatalf("accounts.json missing persisted is_codex/client_id: %s", diskBytes)
	}
}

func TestProviderAndProbeViewExposeSafeMetadataAndKeepSecurityBoundary(t *testing.T) {
	t.Parallel()
	codexJWT := buildTestJWT(map[string]any{
		"client_id": CodexOAuthClientID,
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_plan_type":  "team",
			"chatgpt_account_id": "ws-jwt-123",
		},
	})
	account := AccountSnapshot{
		ID:          "acc-pv-1",
		AccessToken: codexJWT,
		SourceType:  "web",
		ChannelID:   "chatgpt",
		IsCodex:     true,
		Status:      StatusNormal,
		PlanType:    "team",
		Fields: map[string]any{
			"access_token":       codexJWT,
			"client_id":          CodexOAuthClientID,
			"is_codex":           true,
			"chatgpt_account_id": "ws-jwt-123",
			"account_id":         "acct-safe-uuid-01",
			"plan_type":          "team",
			"cookie":             "oai-did=cook-1",
			"cf_clearance":       "cf-token-xyz",
			"password":           "must-not-leak",
			"unknown_extra":      "drop-me",
		},
	}

	for name, view := range map[string]map[string]any{
		"ProviderView": account.ProviderView(),
		"ProbeView":    account.ProbeView(),
	} {
		if view["client_id"] != CodexOAuthClientID {
			t.Fatalf("%s missing client_id: %#v", name, view)
		}
		if view["is_codex"] != true {
			t.Fatalf("%s missing is_codex=true: %#v", name, view)
		}
		if view["chatgpt_account_id"] != "ws-jwt-123" {
			t.Fatalf("%s missing chatgpt_account_id: %#v", name, view)
		}
		if view["account_id"] != "acct-safe-uuid-01" {
			t.Fatalf("%s missing non-JWT account_id: %#v", name, view)
		}
		if view["plan_type"] != "team" {
			t.Fatalf("%s missing plan_type: %#v", name, view)
		}
		if view["cookie"] != "oai-did=cook-1" {
			t.Fatalf("%s missing cookie: %#v", name, view)
		}
		if view["cf_clearance"] != "cf-token-xyz" {
			t.Fatalf("%s missing cf_clearance: %#v", name, view)
		}
		if _, leaked := view["password"]; leaked {
			t.Fatalf("%s leaked password: %#v", name, view)
		}
		if _, leaked := view["unknown_extra"]; leaked {
			t.Fatalf("%s leaked unknown_extra: %#v", name, view)
		}
	}

	// MeterView / QuotaView 仍严格隔离所有敏感凭据
	meter := account.MeterView()
	for _, secretKey := range []string{"cookie", "cf_clearance", "access_token", "password"} {
		if _, leaked := meter[secretKey]; leaked {
			t.Fatalf("MeterView leaked %s: %#v", secretKey, meter)
		}
	}
}

func TestResolveEffectiveLineAndPoolRouteFiltering(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)

	webAcc := AccountSnapshot{ID: "web-1", AccessToken: "t-web", SourceType: "web", ChannelID: "chatgpt", Status: StatusNormal, Quota: 5, LastRemoteChecked: now}
	codexAcc := AccountSnapshot{ID: "codex-1", AccessToken: "t-codex", SourceType: "web", ChannelID: "chatgpt", IsCodex: true, Status: StatusNormal, Quota: 5, LastRemoteChecked: now}
	pinnedWebAcc := AccountSnapshot{ID: "pinned-web", AccessToken: "t-pw", SourceType: "web", ChannelID: "chatgpt", IsCodex: true, Status: StatusNormal, Quota: 5, LastRemoteChecked: now, Fields: map[string]any{"line": "web"}}
	pinnedCodexAcc := AccountSnapshot{ID: "pinned-codex", AccessToken: "t-pc", SourceType: "web", ChannelID: "chatgpt", Status: StatusNormal, Quota: 5, LastRemoteChecked: now, Fields: map[string]any{"line": "codex"}}
	vivifyAcc := AccountSnapshot{ID: "viv-1", AccessToken: "t-viv", SourceType: "vivify", ChannelID: "vivify", Status: StatusNormal, Quota: 5, LastRemoteChecked: now}

	// ResolveEffectiveLine 契约矩阵
	if got := ResolveEffectiveLine(vivifyAcc, nil); got != "vivify" {
		t.Fatalf("vivify effective line = %q", got)
	}
	if got := ResolveEffectiveLine(webAcc, nil); got != "web" {
		t.Fatalf("webAcc effective line = %q", got)
	}
	if got := ResolveEffectiveLine(codexAcc, nil); got != "codex" {
		t.Fatalf("codexAcc auto effective line = %q", got)
	}
	if got := ResolveEffectiveLine(codexAcc, []string{"web"}); got != "web" {
		t.Fatalf("codexAcc restricted to web = %q", got)
	}
	if got := ResolveEffectiveLine(pinnedWebAcc, nil); got != "web" {
		t.Fatalf("pinnedWebAcc effective line = %q", got)
	}
	if got := ResolveEffectiveLine(pinnedCodexAcc, []string{"web"}); got != "codex" {
		t.Fatalf("pinnedCodexAcc explicit line must be respected: %q", got)
	}
	// Blocker 2 回归：显式 line="both"/"all"/"auto" 的非 Codex 账号在 allowed_routes=["codex"] 下必须返回 "codex" 而非落入 "web"
	for _, dualLine := range []string{"both", "all", "auto"} {
		dualAcc := AccountSnapshot{
			ID: "dual-" + dualLine, AccessToken: "t-dual-" + dualLine, SourceType: "web", ChannelID: "chatgpt",
			IsCodex: false, Status: StatusNormal, Quota: 5, LastRemoteChecked: now,
			Fields: map[string]any{"line": dualLine},
		}
		if got := ResolveEffectiveLine(dualAcc, []string{"codex"}); got != "codex" {
			t.Fatalf("ResolveEffectiveLine(line=%q, codex-only) = %q, want codex", dualLine, got)
		}
		if !MatchesLine(dualAcc, "chatgpt", "codex") || !MatchesLine(dualAcc, "chatgpt", "web") {
			t.Fatalf("MatchesLine(line=%q) must allow both web and codex", dualLine)
		}
		if !matchesAllowedRoutes(dualAcc, "chatgpt", "auto", []string{"codex"}) || !matchesAllowedRoutes(dualAcc, "chatgpt", "auto", []string{"web"}) {
			t.Fatalf("matchesAllowedRoutes(line=%q) must allow both web and codex", dualLine)
		}
	}
	// Blocker 1 回归：source_type="codex"（无显式 line）兼容 MatchesLine("chatgpt", "web")；显式 line="codex" 拒绝
	codexSrcAcc := AccountSnapshot{ID: "codex-src", AccessToken: "t-cs", SourceType: "codex", ChannelID: "chatgpt", IsCodex: true, Status: StatusNormal}
	if !MatchesLine(codexSrcAcc, "chatgpt", "web") {
		t.Fatal("MatchesLine must allow source_type=codex without explicit line on web line")
	}
	if MatchesLine(pinnedCodexAcc, "chatgpt", "web") {
		t.Fatal("MatchesLine must reject explicit line=codex on web line")
	}

	// Pool 选号过滤：auto 自动分流、仅 codex、仅 web
	pool := NewPool(NewMemoryRepository(webAcc, codexAcc, pinnedWebAcc, pinnedCodexAcc), PoolConfig{
		Now:         func() time.Time { return now },
		Concurrency: 2,
	})

	// 仅 codex：只允许 codexAcc 与 pinnedCodexAcc（排除 webAcc 与显式 line=web 的 pinnedWebAcc）
	codexSnaps := pool.Snapshot(Filter{ChannelID: "chatgpt", LineID: "auto", AllowedRoutes: []string{"codex"}})
	codexIDs := map[string]bool{}
	for _, s := range codexSnaps {
		codexIDs[s.Identity()] = true
	}
	if len(codexIDs) != 2 || !codexIDs["codex-1"] || !codexIDs["pinned-codex"] {
		t.Fatalf("codex-only filter matched %#v, want {codex-1, pinned-codex}", codexIDs)
	}

	// 仅 web：排除显式 line=codex 的 pinnedCodexAcc，其余三个均可选
	webSnaps := pool.Snapshot(Filter{ChannelID: "chatgpt", LineID: "auto", AllowedRoutes: []string{"web"}})
	webIDs := map[string]bool{}
	for _, s := range webSnaps {
		webIDs[s.Identity()] = true
	}
	if len(webIDs) != 3 || !webIDs["web-1"] || !webIDs["codex-1"] || !webIDs["pinned-web"] || webIDs["pinned-codex"] {
		t.Fatalf("web-only filter matched %#v, want {web-1, codex-1, pinned-web}", webIDs)
	}

	// 自动分流（AllowedRoutes=nil）：全部 4 个 ChatGPT 账号均可选
	autoSnaps := pool.Snapshot(Filter{ChannelID: "chatgpt", LineID: "auto"})
	if len(autoSnaps) != 4 {
		t.Fatalf("auto filter matched %d accounts, want 4", len(autoSnaps))
	}
}

func TestCodexEditExemptFromUploadCooldownWhileWebHonorsIt(t *testing.T) {
	t.Parallel()
	clock := testkit.NewManualClock(time.Date(2026, 12, 24, 11, 0, 0, 0, time.UTC))

	pool := NewPool(NewMemoryRepository(
		AccountSnapshot{ID: "web-1", AccessToken: "tok-web", SourceType: "web", ChannelID: "chatgpt", Status: StatusNormal, Quota: 5, LastRemoteChecked: clock.Now()},
		AccountSnapshot{ID: "codex-1", AccessToken: "tok-codex", SourceType: "web", ChannelID: "chatgpt", IsCodex: true, Status: StatusNormal, Quota: 5, LastRemoteChecked: clock.Now()},
	), PoolConfig{Now: clock.Now, Concurrency: 2})

	// 两个账号同时进入上传冷却
	pool.RecordUploadCooldown("web-1", 10*time.Minute, "upload limit")
	pool.RecordUploadCooldown("codex-1", 10*time.Minute, "upload limit")

	// 1. 编图（OperationEdit，自动分流）：web-1 因上传冷却被跳过，codex-1 走 Codex 线路豁免上传冷却，直接被选中！
	resEdit, err := pool.Select(context.Background(), SelectOptions{
		Filter: Filter{ChannelID: "chatgpt", LineID: "auto", Operation: OperationEdit},
	})
	if err != nil || resEdit.AccountID != "codex-1" {
		t.Fatalf("expected codex-1 exempt from upload cooldown on edit, got res=%+v err=%v", resEdit, err)
	}
	pool.Release(resEdit)

	// 2. RequireUpload=true 同样对 codex-1 豁免
	resReqUpload, err := pool.Select(context.Background(), SelectOptions{
		Filter: Filter{ChannelID: "chatgpt", LineID: "auto", RequireUpload: true},
	})
	if err != nil || resReqUpload.AccountID != "codex-1" {
		t.Fatalf("expected codex-1 exempt on RequireUpload, got res=%+v err=%v", resReqUpload, err)
	}
	pool.Release(resReqUpload)

	// 3. 当 AllowedRoutes 仅限 "web" 时，codex-1 实际走 web 线路，也必须检查上传冷却 → 编图不可选！
	if _, err := pool.Select(context.Background(), SelectOptions{
		Filter: Filter{ChannelID: "chatgpt", LineID: "auto", AllowedRoutes: []string{"web"}, Operation: OperationEdit},
	}); !errors.Is(err, ErrNoSelectableAccount) {
		t.Fatalf("edit forced onto web route must honor UploadCooldown, got %v", err)
	}

	// 4. 纯文生图仍不受上传冷却影响：web-1 与 codex-1 均可选
	resImg, err := pool.Select(context.Background(), SelectOptions{
		Filter: Filter{ChannelID: "chatgpt", LineID: "auto", AllowedRoutes: []string{"web"}, Operation: OperationImage},
	})
	if err != nil {
		t.Fatalf("text-to-image must not be blocked by upload cooldown: %v", err)
	}
	pool.Release(resImg)

	// 5. 生图冷却（ImageCooldown）对 Codex 编图依然严格生效
	pool.RecordImageCooldown("codex-1", 5*time.Minute, "image limit")
	if _, err := pool.Select(context.Background(), SelectOptions{
		Filter: Filter{ChannelID: "chatgpt", LineID: "auto", Operation: OperationEdit},
	}); !errors.Is(err, ErrNoSelectableAccount) {
		t.Fatalf("ImageCooldown must still block codex edit, got %v", err)
	}
}

func TestDailyImageSoftLimitAndShanghaiMidnightReset(t *testing.T) {
	t.Parallel()
	// 2026-12-24 15:59:00 UTC == 2026-12-24 23:59:00 Asia/Shanghai
	clock := testkit.NewManualClock(time.Date(2026, 12, 24, 15, 59, 0, 0, time.UTC))

	pool := NewPool(NewMemoryRepository(
		AccountSnapshot{ID: "acc-1", AccessToken: "tok-1", SourceType: "web", ChannelID: "chatgpt", Status: StatusNormal, Quota: 10, LastRemoteChecked: clock.Now()},
		AccountSnapshot{ID: "acc-2", AccessToken: "tok-2", SourceType: "web", ChannelID: "chatgpt", Status: StatusNormal, Quota: 10, LastRemoteChecked: clock.Now()},
	), PoolConfig{Now: clock.Now, Concurrency: 2})

	// 记录 acc-1 当日生图 2 张，达到软上限 2
	pool.RecordDailyImageUsage("acc-1", 1, clock.Now())
	pool.RecordDailyImageUsage("acc-1", 1, clock.Now())
	snap1, _ := pool.GetAccount("acc-1")
	if snap1.DailyImageDate != "2026-12-24" || snap1.DailyImageCount != 2 {
		t.Fatalf("daily usage = date:%q count:%d", snap1.DailyImageDate, snap1.DailyImageCount)
	}

	// DailyLimit=2 时跳过 acc-1，选中 acc-2
	for i := 0; i < 3; i++ {
		res, err := pool.Select(context.Background(), SelectOptions{
			Filter: Filter{ChannelID: "chatgpt", DailyLimit: 2},
		})
		if err != nil || res.AccountID != "acc-2" {
			t.Fatalf("expected acc-2 when acc-1 reached daily limit, got res=%+v err=%v", res, err)
		}
		pool.Release(res)
	}

	// acc-2 也达到上限后，全部候选达日上限 → 返回 ErrDailyLimitReached（且兼容 ErrNoSelectableAccount）
	pool.RecordDailyImageUsage("acc-2", 2, clock.Now())
	_, err := pool.Select(context.Background(), SelectOptions{
		Filter: Filter{ChannelID: "chatgpt", DailyLimit: 2},
	})
	if !errors.Is(err, ErrDailyLimitReached) || !errors.Is(err, ErrNoSelectableAccount) {
		t.Fatalf("expected ErrDailyLimitReached (wrapping ErrNoSelectableAccount), got %v", err)
	}

	// DailyLimit=0（不限制）时仍可选
	resUnlim, err := pool.Select(context.Background(), SelectOptions{
		Filter: Filter{ChannelID: "chatgpt", DailyLimit: 0},
	})
	if err != nil {
		t.Fatalf("DailyLimit=0 must not limit selection: %v", err)
	}
	pool.Release(resUnlim)

	// 推进 2 分钟至 2026-12-24 16:01:00 UTC == 2026-12-25 00:01:00 Asia/Shanghai（东八区跨日！）
	clock.Advance(2 * time.Minute)
	resNextDay, err := pool.Select(context.Background(), SelectOptions{
		Filter: Filter{ChannelID: "chatgpt", DailyLimit: 2},
	})
	if err != nil {
		t.Fatalf("accounts must recover after Asia/Shanghai midnight reset: %v", err)
	}
	pool.Release(resNextDay)

	// 新自然日再次记账应重置计数为新值 1
	pool.RecordDailyImageUsage("acc-1", 1, clock.Now())
	snap1Next, _ := pool.GetAccount("acc-1")
	if snap1Next.DailyImageDate != "2026-12-25" || snap1Next.DailyImageCount != 1 {
		t.Fatalf("cross-day reset failed: date=%q count=%d", snap1Next.DailyImageDate, snap1Next.DailyImageCount)
	}
}

func TestClearAccountCooldownClearsAllRuntimeBlocksAndPersistsVerificationOutsideLock(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"auth-key":"k"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := config.Load(config.LoadOptions{Path: cfgPath, Version: "test", Env: noopEnv})
	if err != nil {
		t.Fatal(err)
	}
	writer := storage.NewJSONWriter(storage.JSONOptions{DataDir: dir})
	accountsPath, _, _ := writer.Paths()
	if err := writer.SaveAccounts(context.Background(), []map[string]any{
		{
			"id":                     "token:clear01",
			"access_token":           "tok-clear-secret",
			"source_type":            "web",
			"status":                 StatusNormal,
			"quota":                  8,
			"last_remote_checked_at": now.Format(time.RFC3339Nano),
		},
	}); err != nil {
		t.Fatal(err)
	}

	reader := storage.NewJSONReader(storage.JSONOptions{DataDir: dir})
	pool := NewPoolFromRaw(reader.LoadAccounts(), PoolConfig{Now: func() time.Time { return now }, Concurrency: 2})
	domain := NewAccountsDomain(store, writer, accountsPath, proxy.LoadGroupRegistry(store.Raw()), pool)

	// 包装 persister 以证明它在 pool.mu 锁外被调用（在回调内调用 pool.GetAccount 不会死锁）
	var persistedCalls atomic.Int32
	pool.SetVerificationPersister(func(identity string) {
		persistedCalls.Add(1)
		// 若 ClearAccountCooldown 未释放 pool.mu，这里会立即死锁！
		if _, ok := pool.GetAccount(identity); !ok {
			t.Errorf("pool.GetAccount inside persister failed for %s", identity)
		}
		domain.persistVerificationState(identity)
	})

	pool.RecordImageCooldown("token:clear01", 30*time.Minute, "image limit")
	pool.RecordUploadCooldown("token:clear01", 30*time.Minute, "upload limit")
	pool.RecordVerificationRequired("token:clear01", "challenge pause")

	if _, err := pool.Select(context.Background(), SelectOptions{
		Filter: Filter{ChannelID: "chatgpt", Operation: OperationEdit},
	}); !errors.Is(err, ErrNoSelectableAccount) {
		t.Fatalf("expected account blocked before ClearAccountCooldown, got %v", err)
	}

	// 不存在的账号返回 false
	if pool.ClearAccountCooldown("token:doesnotexist") {
		t.Fatal("ClearAccountCooldown on missing account must return false")
	}

	beforeCalls := persistedCalls.Load()
	if !pool.ClearAccountCooldown("token:clear01") {
		t.Fatal("ClearAccountCooldown returned false for existing account")
	}
	if persistedCalls.Load() <= beforeCalls {
		t.Fatal("ClearAccountCooldown must invoke verificationPersister outside lock")
	}

	snap, ok := pool.GetAccount("token:clear01")
	if !ok || snap.InImageCooldown(now) || snap.InUploadCooldown(now) || snap.VerificationRequired {
		t.Fatalf("account runtime blocks not fully cleared: %+v", snap)
	}

	// 磁盘 accounts.json 中 verification_required 已持久化清除
	diskRaw, err := os.ReadFile(accountsPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(diskRaw), `"verification_required"`) {
		t.Fatalf("verification_required was not cleared on disk: %s", diskRaw)
	}

	// 解除后立即可用于编辑操作
	res, err := pool.Select(context.Background(), SelectOptions{
		Filter: Filter{ChannelID: "chatgpt", Operation: OperationEdit},
	})
	if err != nil || res.AccountID != "token:clear01" {
		t.Fatalf("expected account selectable after ClearAccountCooldown, got res=%+v err=%v", res, err)
	}
	pool.Release(res)

	// 历史 StatusLimited 账号经 ClearAccountCooldown 后内存状态同步复位为 StatusNormal
	zero := 0
	pool.RecordQuotaObservation("token:clear01", &zero, false)
	limitedSnap, _ := pool.GetAccount("token:clear01")
	if !IsLimitedStatus(limitedSnap.Status) {
		t.Fatalf("expected StatusLimited before ClearAccountCooldown, got %q", limitedSnap.Status)
	}
	if !pool.ClearAccountCooldown("token:clear01") {
		t.Fatal("ClearAccountCooldown failed for limited account")
	}
	resetSnap, _ := pool.GetAccount("token:clear01")
	if resetSnap.Status != StatusNormal || asString(resetSnap.Fields["status"]) != StatusNormal {
		t.Fatalf("ClearAccountCooldown must reset StatusLimited to StatusNormal in memory and Fields, got status=%q fields=%#v", resetSnap.Status, resetSnap.Fields)
	}
}

func TestSelectionErrorLockedMixedPoolDisabledFreshZeroAndDailyLimit(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	today := DailyImageDateInShanghai(now)
	pool := NewPool(NewMemoryRepository(
		AccountSnapshot{ID: "acc-disabled", AccessToken: "t-dis", SourceType: "web", ChannelID: "chatgpt", Status: StatusDisabled, Quota: 10, LastRemoteChecked: now},
		AccountSnapshot{ID: "acc-zero", AccessToken: "t-zero", SourceType: "web", ChannelID: "chatgpt", Status: StatusNormal, Quota: 0, ImageQuotaUnknown: false, LastRemoteChecked: now},
		AccountSnapshot{ID: "acc-capped", AccessToken: "t-cap", SourceType: "web", ChannelID: "chatgpt", Status: StatusNormal, Quota: 10, LastRemoteChecked: now, DailyImageDate: today, DailyImageCount: 3},
	), PoolConfig{Now: func() time.Time { return now }, Freshness: 5 * time.Minute, Concurrency: 1})

	_, err := pool.Select(context.Background(), SelectOptions{
		Filter:          Filter{ChannelID: "chatgpt", DailyLimit: 3},
		RejectKnownZero: true,
	})
	if !errors.Is(err, ErrDailyLimitReached) {
		t.Fatalf("mixed pool (disabled + freshKnownZero + dailyLimit) expected ErrDailyLimitReached, got %v", err)
	}
}

// TestMemoryRepositoryLookupFallbackByOpaqueTokenHash 验证 Blocker B1：
// MemoryRepository.Get / Apply / Remove 对带显式 id/account_id 的账号精确 ID 优先，
// 同时兼容按 opaqueAccountID(AccessToken) / opaqueAccountID(session_token) / opaqueCookieID(cookie) 兜底命中。
func TestMemoryRepositoryLookupFallbackByOpaqueTokenHash(t *testing.T) {
	t.Parallel()
	repo := NewMemoryRepository(
		AccountSnapshot{
			ID:          "acct-cpa-explicit-1",
			AccessToken: "tok-cpa-secret-1",
			SourceType:  "web",
			ChannelID:   "chatgpt",
			Status:      StatusNormal,
		},
		AccountSnapshot{
			ID:         "viv-explicit-2",
			SourceType: "vivify",
			ChannelID:  "vivify",
			Status:     StatusNormal,
			Fields:     map[string]any{"session_token": "viv-sess-secret-2"},
		},
		AccountSnapshot{
			ID:         "igly-explicit-3",
			SourceType: "igly",
			ChannelID:  "igly",
			Status:     StatusNormal,
			Fields:     map[string]any{"cookie": "sid=igly-cookie-secret-3"},
		},
	)

	if got, ok := repo.Get(opaqueAccountID("tok-cpa-secret-1")); !ok || got.Identity() != "acct-cpa-explicit-1" {
		t.Fatalf("access_token opaque hash fallback failed: ok=%v got=%+v", ok, got)
	}
	if got, ok := repo.Get(opaqueAccountID("viv-sess-secret-2")); !ok || got.Identity() != "viv-explicit-2" {
		t.Fatalf("session_token opaque hash fallback failed: ok=%v got=%+v", ok, got)
	}
	if got, ok := repo.Get(opaqueCookieID("sid=igly-cookie-secret-3")); !ok || got.Identity() != "igly-explicit-3" {
		t.Fatalf("cookie opaque hash fallback failed: ok=%v got=%+v", ok, got)
	}
	// 精确 ID 优先，即使存在带同哈希串前缀的显式 ID 也不误命中其他账号
	exactKey := opaqueAccountID("tok-cpa-secret-1")
	repo.Put(AccountSnapshot{
		ID:          exactKey,
		AccessToken: "tok-exact-key-owner",
		SourceType:  "web",
		ChannelID:   "chatgpt",
		Status:      StatusNormal,
	})
	if got, ok := repo.Get(exactKey); !ok || got.AccessToken != "tok-exact-key-owner" {
		t.Fatalf("exact key lookup must take priority over hash fallback: ok=%v got=%+v", ok, got)
	}
}

// TestPersonalPlanJWTNeverLeaksWorkspaceAccountIDAndRebindClearsStaleWorkspace 验证 Major #1：
//  1. 个人 free/plus/pro JWT 即使携带 auth.chatgpt_account_id，也绝不会写入 chatgpt_account_id 或 ProviderView；
//  2. 工作区 team/enterprise/edu/business/workspace 或 is_workspace=true（且 != user_id）正常提取；
//  3. Team 号换绑个人号或非 JWT 后，磁盘与号池彻底删除旧 chatgpt_account_id，reconcile 不复活。
func TestPersonalPlanJWTNeverLeaksWorkspaceAccountIDAndRebindClearsStaleWorkspace(t *testing.T) {
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)

	for _, plan := range []string{"free", "plus", "pro"} {
		personalJWT := buildTestJWT(map[string]any{
			"client_id": CodexOAuthClientID,
			"https://api.openai.com/auth": map[string]any{
				"user_id":            "user-personal-001",
				"chatgpt_plan_type":  plan,
				"chatgpt_account_id": "acct-personal-leak-999",
			},
		})
		claims, ok := ParseAccessTokenClaims(personalJWT)
		if !ok || claims.ChatGPTAccountID != "" {
			t.Fatalf("plan=%q personal JWT must leave ChatGPTAccountID empty, got %+v", plan, claims)
		}
		snap, ok := SnapshotFromRaw(map[string]any{
			"access_token": personalJWT,
			"source_type":  "web",
		})
		if !ok {
			t.Fatalf("SnapshotFromRaw(%s) failed", plan)
		}
		if ws := asString(snap.Fields["chatgpt_account_id"]); ws != "" {
			t.Fatalf("plan=%q SnapshotFromRaw leaked chatgpt_account_id=%q", plan, ws)
		}
		if ws := asString(snap.ProviderView()["chatgpt_account_id"]); ws != "" {
			t.Fatalf("plan=%q ProviderView leaked chatgpt_account_id=%q", plan, ws)
		}
		norm := normalizeAccount(AccountSnapshot{
			AccessToken: personalJWT,
			SourceType:  "web",
			ChannelID:   "chatgpt",
		})
		if ws := asString(norm.Fields["chatgpt_account_id"]); ws != "" {
			t.Fatalf("plan=%q normalizeAccount leaked chatgpt_account_id=%q", plan, ws)
		}
	}

	// 工作区 JWT（team / is_workspace=true）正常提取，但等于 user_id 或邮箱/user- 前缀时过滤
	teamJWT := buildTestJWT(map[string]any{
		"client_id": CodexOAuthClientID,
		"https://api.openai.com/auth": map[string]any{
			"user_id":            "user-team-001",
			"chatgpt_plan_type":  "team",
			"chatgpt_account_id": "ws-team-real-001",
		},
	})
	if claims, ok := ParseAccessTokenClaims(teamJWT); !ok || claims.ChatGPTAccountID != "ws-team-real-001" {
		t.Fatalf("team JWT must extract ChatGPTAccountID, got %+v", claims)
	}
	sameAsUserJWT := buildTestJWT(map[string]any{
		"https://api.openai.com/auth": map[string]any{
			"user_id":            "acct-same-id",
			"chatgpt_plan_type":  "team",
			"chatgpt_account_id": "acct-same-id",
		},
	})
	if claims, ok := ParseAccessTokenClaims(sameAsUserJWT); !ok || claims.ChatGPTAccountID != "" {
		t.Fatalf("chatgpt_account_id equal to user_id must be rejected, got %+v", claims)
	}

	// Team 号通过 Update 换绑为个人 plus JWT 后，彻底删除旧 chatgpt_account_id（磁盘与号池均无残留）
	_, _, repo, _, _, pool, dir := newSharedDomainRepo(t, `{"auth-key":"k"}`, nil, now)
	created, err := repo.Create(context.Background(), AccountCreateInput{
		Accounts:    []map[string]any{{"access_token": teamJWT, "source_type": "web"}},
		ReturnItems: true,
	}, WriteMeta{}, Actor{ID: "admin"})
	if err != nil || len(created.Items) != 1 {
		t.Fatalf("Create team account failed: %v %+v", err, created)
	}
	accID := asString(created.Items[0]["id"])
	if asString(created.Items[0]["chatgpt_account_id"]) != "ws-team-real-001" {
		t.Fatalf("team account missing workspace id: %#v", created.Items[0])
	}

	plusJWT := buildTestJWT(map[string]any{
		"client_id": "app_web_client_other",
		"https://api.openai.com/auth": map[string]any{
			"user_id":            "user-plus-002",
			"chatgpt_plan_type":  "plus",
			"chatgpt_account_id": "acct-plus-personal-002",
		},
	})
	updated, err := repo.Update(context.Background(), AccountUpdateInput{
		ID:             accID,
		NewAccessToken: &plusJWT,
	}, WriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("rebind to personal plus JWT failed: %v", err)
	}
	if ws := asString(updated.Item["chatgpt_account_id"]); ws != "" {
		t.Fatalf("rebound personal account retained stale chatgpt_account_id=%q: %#v", ws, updated.Item)
	}
	poolSnap, ok := pool.GetAccount(accID)
	if !ok {
		t.Fatalf("rebound account missing in pool")
	}
	if ws := asString(poolSnap.ProviderView()["chatgpt_account_id"]); ws != "" {
		t.Fatalf("pool ProviderView retained stale chatgpt_account_id=%q after rebind", ws)
	}
	diskRaw, err := os.ReadFile(filepath.Join(dir, "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(diskRaw), "ws-team-real-001") || strings.Contains(string(diskRaw), "acct-plus-personal-002") {
		t.Fatalf("accounts.json must not retain stale or personal chatgpt_account_id: %s", diskRaw)
	}
}

// TestIsCodexResetsOnNonJWTRebindSourceChangeAndExplicitWebLine 验证 Major #3：
//  1. Codex 号换绑非 JWT Web token 后 is_codex 恢复 false；
//  2. 非 JWT source_type="codex" 号改 source_type="web" 后 is_codex 恢复 false；
//  3. 显式 line="web" 的非 JWT 账号在 normalizeAccount 与 ProviderView/ProbeView 中 IsCodex 均为 false。
func TestIsCodexResetsOnNonJWTRebindSourceChangeAndExplicitWebLine(t *testing.T) {
	now := time.Date(2026, 12, 25, 11, 0, 0, 0, time.UTC)
	codexJWT := buildTestJWT(map[string]any{
		"client_id": CodexOAuthClientID,
	})
	_, _, repo, _, _, pool, _ := newSharedDomainRepo(t, `{"auth-key":"k"}`, nil, now)

	created, err := repo.Create(context.Background(), AccountCreateInput{
		Accounts: []map[string]any{
			{"id": "acc-rebind-1", "access_token": codexJWT, "source_type": "web"},
			{"id": "acc-source-2", "access_token": "plain-codex-token-2", "source_type": "codex"},
		},
		ReturnItems: true,
	}, WriteMeta{}, Actor{ID: "admin"})
	if err != nil || created.Added != 2 {
		t.Fatalf("Create failed: %v %+v", err, created)
	}

	// 1. Codex JWT 号换绑非 JWT Web token -> is_codex 必须恢复 false
	nonJWT := "plain-web-token-after-rebind"
	upd1, err := repo.Update(context.Background(), AccountUpdateInput{
		ID:             "acc-rebind-1",
		NewAccessToken: &nonJWT,
	}, WriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("Update NewAccessToken failed: %v", err)
	}
	if asBool(upd1.Item["is_codex"]) {
		t.Fatalf("rebound non-JWT account must reset is_codex=false: %#v", upd1.Item)
	}
	if snap1, ok := pool.GetAccount("acc-rebind-1"); !ok || snap1.IsCodex {
		t.Fatalf("pool snap1 must reset IsCodex=false: %+v", snap1)
	}

	// 2. 非 JWT source_type="codex" 号改为 source_type="web" -> is_codex 必须恢复 false
	webSrc := "web"
	upd2, err := repo.Update(context.Background(), AccountUpdateInput{
		ID:         "acc-source-2",
		SourceType: &webSrc,
	}, WriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("Update SourceType=web failed: %v", err)
	}
	if asBool(upd2.Item["is_codex"]) {
		t.Fatalf("source_type changed to web must reset is_codex=false: %#v", upd2.Item)
	}
	if snap2, ok := pool.GetAccount("acc-source-2"); !ok || snap2.IsCodex {
		t.Fatalf("pool snap2 must reset IsCodex=false: %+v", snap2)
	}

	// 3. 显式 line="web" 的非 JWT 账号（即使结构体初值 IsCodex=true）在 normalizeAccount / ProviderView / ProbeView 中必须为 false
	pinnedWeb := AccountSnapshot{
		ID:          "acc-pinned-web-nonjwt",
		AccessToken: "plain-non-jwt-pinned",
		SourceType:  "codex",
		ChannelID:   "chatgpt",
		IsCodex:     true,
		Fields:      map[string]any{"line": "web", "is_codex": true},
	}
	norm := normalizeAccount(pinnedWeb)
	if norm.IsCodex || asBool(norm.Fields["is_codex"]) {
		t.Fatalf("normalizeAccount must honor explicit line=web: %+v fields=%#v", norm, norm.Fields)
	}
	if asBool(pinnedWeb.ProviderView()["is_codex"]) || asBool(pinnedWeb.ProbeView()["is_codex"]) {
		t.Fatalf("ProviderView/ProbeView must honor explicit line=web without sticky true: pv=%#v probe=%#v",
			pinnedWeb.ProviderView(), pinnedWeb.ProbeView())
	}
}

// TestAtomicClearCooldownConcurrencyFailClosedHealthyNoopAndFreshZero 验证 Major #2、Major #4 与 Minor #3：
//  1. 并发写另一账号 B 时对验证暂停账号 A 执行 ClearCooldown 不发生 Lost Update；
//  2. AccountsDomain fail-closed 后 ClearCooldown 返回 UnavailableError 且不破坏内存态；
//  3. 完全健康的无冷却账号返回 ClearedDisk=false, ClearedPool=false；
//  4. 已知零余额账号经 ClearCooldown 后清除 LastRemoteChecked，RejectKnownZero 选号立即恢复可选。
func TestAtomicClearCooldownConcurrencyFailClosedHealthyNoopAndFreshZero(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	domain, _, repo, _, _, pool, _ := newSharedDomainRepo(t, `{"auth-key":"k"}`, []map[string]any{
		{
			"id":                     "acc-a",
			"access_token":           "tok-a",
			"source_type":            "web",
			"status":                 StatusNormal,
			"quota":                  10,
			"verification_required":  true,
			"verification_reason":    "challenge-a",
			"last_remote_checked_at": now.Format(time.RFC3339Nano),
		},
		{
			"id":                     "acc-b",
			"access_token":           "tok-b",
			"source_type":            "web",
			"status":                 StatusNormal,
			"quota":                  10,
			"last_remote_checked_at": now.Format(time.RFC3339Nano),
		},
		{
			"id":                     "acc-zero",
			"access_token":           "tok-zero",
			"source_type":            "web",
			"status":                 StatusNormal,
			"quota":                  0,
			"image_quota_unknown":    false,
			"last_remote_checked_at": now.Format(time.RFC3339Nano),
		},
	}, now)
	if err := pool.Reconcile(context.Background(), storage.NewJSONReader(storage.JSONOptions{DataDir: filepath.Dir(domain.accountsPath)}).LoadAccounts(), 0); err != nil {
		t.Fatal(err)
	}

	// 1. 并发对 B 执行多次 Update，同时对 A 执行 ClearCooldown：不发生 Lost Update，不死锁
	done := make(chan error, 1)
	go func() {
		for i := 0; i < 8; i++ {
			q := 20 + i
			if _, err := repo.Update(context.Background(), AccountUpdateInput{
				ID:    "acc-b",
				Quota: &q,
			}, WriteMeta{}, Actor{ID: "admin"}); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	clearRes, err := repo.ClearCooldown(context.Background(), "acc-a", Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("ClearCooldown(acc-a) failed: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("concurrent Update(acc-b) failed: %v", err)
	}
	if !clearRes.ClearedDisk || !clearRes.ClearedPool {
		t.Fatalf("expected ClearedDisk && ClearedPool for paused acc-a, got %+v", clearRes)
	}
	snapA, ok := pool.GetAccount("acc-a")
	if !ok || snapA.VerificationRequired {
		t.Fatalf("acc-a verification_required must remain cleared after concurrent writes: %+v", snapA)
	}
	snapB, ok := pool.GetAccount("acc-b")
	if !ok || snapB.Quota != 27 {
		t.Fatalf("acc-b concurrent updates lost: %+v", snapB)
	}

	// 2. 健康无冷却账号（acc-b）返回 ClearedDisk=false, ClearedPool=false
	healthyRes, err := repo.ClearCooldown(context.Background(), "acc-b", Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("ClearCooldown(healthy acc-b) failed: %v", err)
	}
	if healthyRes.ClearedDisk || healthyRes.ClearedPool {
		t.Fatalf("healthy account must return ClearedDisk=false ClearedPool=false, got %+v", healthyRes)
	}

	// 3. 新鲜已知零余额账号（acc-zero）：清除前 RejectKnownZero 拦截返回 ErrQuotaExhausted，清除后立即恢复可选
	if _, err := pool.Select(context.Background(), SelectOptions{
		Filter:          Filter{ChannelID: "chatgpt", ExcludeIDs: []string{"acc-a", "acc-b"}},
		RejectKnownZero: true,
	}); !errors.Is(err, ErrQuotaExhausted) {
		t.Fatalf("fresh known-zero account must be rejected before ClearCooldown, got %v", err)
	}
	zeroRes, err := repo.ClearCooldown(context.Background(), "acc-zero", Actor{ID: "admin"})
	if err != nil || (!zeroRes.ClearedDisk && !zeroRes.ClearedPool) {
		t.Fatalf("ClearCooldown(acc-zero) failed: res=%+v err=%v", zeroRes, err)
	}
	zeroSnap, _ := pool.GetAccount("acc-zero")
	if !zeroSnap.LastRemoteChecked.IsZero() {
		t.Fatalf("ClearCooldown must clear LastRemoteChecked for known-zero account: %+v", zeroSnap)
	}
	sel, err := pool.Select(context.Background(), SelectOptions{
		Filter:          Filter{ChannelID: "chatgpt", ExcludeIDs: []string{"acc-a", "acc-b"}},
		RejectKnownZero: true,
	})
	if err != nil || sel.AccountID != "acc-zero" {
		t.Fatalf("acc-zero must be selectable immediately after ClearCooldown, got res=%+v err=%v", sel, err)
	}
	pool.Release(sel)

	// 4. 不存在的账号返回 ErrAccountNotFound（且兼容 *NotFoundError）
	_, err = repo.ClearCooldown(context.Background(), "missing-acc", Actor{ID: "admin"})
	var nf *NotFoundError
	if !errors.Is(err, ErrAccountNotFound) || !errors.As(err, &nf) {
		t.Fatalf("expected ErrAccountNotFound (*NotFoundError), got %v", err)
	}

	// 5. AccountsDomain fail-closed 后绝不静默返回成功
	pool.RecordVerificationRequired("acc-a", "challenge-before-failclosed")
	domain.mu.Lock()
	domain.failClosedLocked(errors.New("simulated domain unavailable"))
	domain.mu.Unlock()
	_, err = repo.ClearCooldown(context.Background(), "acc-a", Actor{ID: "admin"})
	var unavail *UnavailableError
	if !errors.As(err, &unavail) {
		t.Fatalf("fail-closed ClearCooldown must return UnavailableError, got %v", err)
	}
	snapAAfterFail, _ := pool.GetAccount("acc-a")
	if !snapAAfterFail.VerificationRequired {
		t.Fatalf("fail-closed ClearCooldown must not mutate pool verification state: %+v", snapAAfterFail)
	}
}
