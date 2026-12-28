package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/storage"
)

func setAdminAccountsTestClock(t *testing.T, fn func() time.Time) {
	t.Helper()
	prev := adminAccountsClock
	adminAccountsClock = fn
	t.Cleanup(func() {
		adminAccountsClock = prev
	})
}

func TestOpsP6_AccountsSummaryAndEffectiveListConsistency_1205(t *testing.T) {
	fixedNow := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	currentNow := fixedNow
	setAdminAccountsTestClock(t, func() time.Time { return currentNow })

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"auth-key":"test-auth"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := config.Load(config.LoadOptions{Path: cfgPath, Version: "1.0.0", Env: accountGroupsNoopEnv})
	if err != nil {
		t.Fatal(err)
	}

	// 构造 1,205 个三渠道四线路（ChatGPT Web/Codex + Vivify + igly）混合状态账号：
	// - chatgpt (web + codex): 800 个
	// - vivify:                205 个
	// - igly:                  200 个
	rawAccounts := make([]map[string]any, 0, 1205)

	// 1. ChatGPT Web (420) + Codex (380) = 800
	for i := 0; i < 420; i++ {
		id := fmt.Sprintf("cg-web-%04d", i)
		item := map[string]any{
			"id":            id,
			"access_token":  fmt.Sprintf("tok-secret-web-%04d", i),
			"refresh_token": fmt.Sprintf("rt-secret-web-%04d", i),
			"email":         fmt.Sprintf("web-%04d@secret.example.com", i),
			"proxy":         "http://proxyuser:proxypass@proxy.internal:8080",
			"source_type":   "web",
			"channel_id":    "chatgpt",
			"status":        "正常",
			"quota":         5,
		}
		switch {
		case i < 10: // disabled by status
			item["status"] = "禁用"
			item["quota"] = 500
		case i < 15: // disabled by enabled=false even when status=异常
			item["enabled"] = false
			item["status"] = "异常"
			item["quota"] = 300
		case i < 25: // abnormal invalid
			item["status"] = "异常"
			item["quota"] = 0
		case i < 30: // abnormal incomplete (missing credentials)
			delete(item, "access_token")
			delete(item, "refresh_token")
			item["status"] = "incomplete"
			item["quota"] = 0
		case i < 40: // limited explicit stored
			item["status"] = "限流"
			item["quota"] = 0
		case i < 50: // limited via runtime verification_required (stored status=正常)
			item["quota"] = 12
		case i < 60: // limited via active image cooldown (stored status=正常)
			item["quota"] = 8
		case i < 65: // limited via active upload cooldown (stored status=正常)
			item["quota"] = 7
		case i < 70: // limited via confirmed zero quota (stored status=正常)
			item["quota"] = 0
			item["last_remote_checked_at"] = "2026-12-28T09:50:00Z"
		case i < 80: // normal: expired cooldown (must classify as normal at fixedNow)
			item["quota"] = 4
		case i < 90: // normal: unknown quota (must NEVER classify as limited)
			item["quota"] = 0
			item["image_quota_unknown"] = true
		case i < 100: // normal: unconfirmed local zero (must NEVER classify as limited)
			item["quota"] = 0
		case i < 105: // normal: unlimited negative quota (must NEVER classify as limited)
			item["quota"] = -1
		}
		rawAccounts = append(rawAccounts, item)
	}

	for i := 0; i < 380; i++ {
		id := fmt.Sprintf("cg-codex-%04d", i)
		item := map[string]any{
			"id":           id,
			"access_token": fmt.Sprintf("tok-secret-codex-%04d", i),
			"source_type":  "codex",
			"channel_id":   "chatgpt",
			"is_codex":     true,
			"status":       "正常",
			"quota":        3,
		}
		switch {
		case i < 5: // disabled
			item["status"] = "禁用"
		case i < 12: // abnormal via last_error_kind
			item["last_error_kind"] = "auth_invalid"
		case i < 20: // limited via lane_backoff
			item["lane_backoff_summary"] = map[string]any{"active": true, "lanes": []any{"pro"}}
		case i < 25: // limited via last_probe_result=exhausted
			item["quota"] = 0
			item["last_probe_result"] = "exhausted"
		case i < 30: // unlimited quota
			item["quota"] = -1
		}
		rawAccounts = append(rawAccounts, item)
	}

	// 2. Vivify (205): min_cost = 5
	for i := 0; i < 205; i++ {
		id := fmt.Sprintf("viv-%04d", i)
		item := map[string]any{
			"id":                id,
			"session_token":     fmt.Sprintf("viv-sess-secret-%04d", i),
			"source_type":       "vivify",
			"channel_id":        "vivify",
			"status":            "正常",
			"remaining_credits": 20,
		}
		switch {
		case i < 4: // disabled
			item["status"] = "禁用"
			item["remaining_credits"] = 999
		case i < 10: // abnormal
			item["status"] = "异常"
			delete(item, "remaining_credits")
			item["image_quota_unknown"] = true
		case i < 22: // limited via credits_insufficient (< 5)
			item["remaining_credits"] = 4
		case i < 27: // normal at exact boundary (= 5)
			item["remaining_credits"] = 5
		case i < 32: // normal unknown credits
			delete(item, "remaining_credits")
			item["image_quota_unknown"] = true
		}
		rawAccounts = append(rawAccounts, item)
	}

	// 3. igly (200): min_cost = 10
	for i := 0; i < 200; i++ {
		id := fmt.Sprintf("igly-%04d", i)
		item := map[string]any{
			"id":                id,
			"cookie":            fmt.Sprintf("igly_cookie=secret-%04d", i),
			"source_type":       "igly",
			"channel_id":        "igly",
			"status":            "正常",
			"remaining_credits": 30,
		}
		switch {
		case i < 3: // disabled
			item["enabled"] = false
			item["remaining_credits"] = 888
		case i < 8: // abnormal
			item["status"] = "invalid"
			item["remaining_credits"] = 0
		case i < 20: // limited via credits_insufficient (< 10)
			item["remaining_credits"] = 9
		case i < 26: // normal at exact boundary (= 10)
			item["remaining_credits"] = 10
		case i < 30: // normal unconfirmed local zero (no remaining_credits, no remote check)
			delete(item, "remaining_credits")
			item["quota"] = 0
		}
		rawAccounts = append(rawAccounts, item)
	}

	if len(rawAccounts) != 1205 {
		t.Fatalf("expected 1205 raw accounts, got %d", len(rawAccounts))
	}

	// 构造号池并注入运行时冷却与账号待验证暂停（同时注入已到期冷却验证时间边界）
	poolNow := fixedNow
	pool := accounts.NewPoolFromRaw(rawAccounts, accounts.PoolConfig{
		Concurrency: 2,
		Now:         func() time.Time { return poolNow },
	})
	for i := 40; i < 50; i++ {
		pool.RecordVerificationRequired(fmt.Sprintf("cg-web-%04d", i), "cf challenge")
	}
	for i := 50; i < 60; i++ {
		pool.RecordImageCooldown(fmt.Sprintf("cg-web-%04d", i), 5*time.Minute, "429")
	}
	for i := 60; i < 65; i++ {
		pool.RecordUploadCooldown(fmt.Sprintf("cg-web-%04d", i), 2*time.Minute, "upload 429")
	}
	// i ∈ [70, 80) 写入在 fixedNow 之前已到期的冷却（-10m + 5m = -5m < fixedNow）
	poolNow = fixedNow.Add(-10 * time.Minute)
	for i := 70; i < 80; i++ {
		pool.RecordImageCooldown(fmt.Sprintf("cg-web-%04d", i), 5*time.Minute, "expired")
	}
	poolNow = fixedNow

	memStore := storage.Memory{Accounts: rawAccounts}
	handler := NewWithOptions(Options{
		Config:   store,
		Logger:   observability.NewLogger(nil),
		Calls:    observability.NewCallRecorder(),
		Storage:  memStore,
		Channels: channels.Default(),
		Accounts: pool,
	})

	// 1. 拉取 /api/accounts/summary 并检查全量统计、单位分离、零凭据与 Cache-Control
	sumRec := authUsersRequest(t, handler, http.MethodGet, "/api/accounts/summary", "test-auth", "")
	if sumRec.Code != http.StatusOK {
		t.Fatalf("GET /api/accounts/summary status=%d body=%s", sumRec.Code, sumRec.Body.String())
	}
	if gotCC := sumRec.Header().Get("Cache-Control"); gotCC != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", gotCC)
	}
	rawSummaryBody := sumRec.Body.String()
	for _, secret := range []string{
		"tok-secret-", "rt-secret-", "viv-sess-secret-", "igly_cookie=", "secret.example.com", "proxyuser:proxypass", "proxy.internal",
	} {
		if strings.Contains(rawSummaryBody, secret) {
			t.Fatalf("/api/accounts/summary leaked secret %q", secret)
		}
	}

	var summary accounts.AccountPoolSummary
	if err := json.Unmarshal(sumRec.Body.Bytes(), &summary); err != nil {
		t.Fatalf("decode summary: %v", err)
	}
	if summary.AsOf != fixedNow.Format(time.RFC3339) {
		t.Fatalf("as_of = %q, want %q", summary.AsOf, fixedNow.Format(time.RFC3339))
	}
	if summary.Total != 1205 {
		t.Fatalf("summary.Total = %d, want 1205", summary.Total)
	}
	if summary.ByStatus.Normal+summary.ByStatus.Limited+summary.ByStatus.Abnormal+summary.ByStatus.Disabled != 1205 {
		t.Fatalf("by_status sum != 1205: %+v", summary.ByStatus)
	}
	cgSum := summary.ByChannel["chatgpt"]
	vivSum := summary.ByChannel["vivify"]
	igSum := summary.ByChannel["igly"]
	if cgSum.Total != 800 || vivSum.Total != 205 || igSum.Total != 200 {
		t.Fatalf("channel totals mismatch: cg=%d viv=%d ig=%d", cgSum.Total, vivSum.Total, igSum.Total)
	}
	if cgSum.QuotaTotal == nil || summary.TotalQuota != *cgSum.QuotaTotal {
		t.Fatalf("total_quota mismatch: summary=%d cg=%v", summary.TotalQuota, cgSum.QuotaTotal)
	}
	if vivSum.CreditsTotal == nil || igSum.CreditsTotal == nil || summary.TotalCredits != *vivSum.CreditsTotal+*igSum.CreditsTotal {
		t.Fatalf("total_credits mismatch: summary=%d viv=%v ig=%v", summary.TotalCredits, vivSum.CreditsTotal, igSum.CreditsTotal)
	}
	if summary.UnlimitedQuotaCount != 10 { // 5 web + 5 codex
		t.Fatalf("unlimited_quota_count = %d, want 10", summary.UnlimitedQuotaCount)
	}

	expectedCount := func(channel, status string) int {
		counts := summary.ByStatus
		total := summary.Total
		if channel != "all" {
			ch := summary.ByChannel[channel]
			counts = ch.ByStatus
			total = ch.Total
		}
		switch status {
		case "all":
			return total
		case "normal":
			return counts.Normal
		case "limited":
			return counts.Limited
		case "abnormal":
			return counts.Abnormal
		case "disabled":
			return counts.Disabled
		default:
			return 0
		}
	}

	// 2. 验证所有 channel × status 组合下 summary / 分页 list / ids 三方 100% 数量与集合一致
	allChannels := []string{"all", "chatgpt", "vivify", "igly"}
	allStatuses := []string{"all", "normal", "limited", "abnormal", "disabled"}

	for _, ch := range allChannels {
		for _, st := range allStatuses {
			want := expectedCount(ch, st)

			// 2a. 拉取 /api/accounts?status_mode=effective 全部分页
			listKeys := map[string]struct{}{}
			listTotal := -1
			for page := 1; page <= 10; page++ {
				q := url.Values{}
				q.Set("status_mode", "effective")
				q.Set("page", fmt.Sprintf("%d", page))
				q.Set("page_size", "500")
				if ch != "all" {
					q.Set("channel", ch)
				}
				if st != "all" {
					q.Set("status", st)
				}
				rec := authUsersRequest(t, handler, http.MethodGet, "/api/accounts?"+q.Encode(), "test-auth", "")
				if rec.Code != http.StatusOK {
					t.Fatalf("list (%s,%s) page=%d status=%d body=%s", ch, st, page, rec.Code, rec.Body.String())
				}
				payload := decodeAuthResult(t, rec)
				if payload["as_of"] != fixedNow.Format(time.RFC3339) {
					t.Fatalf("list (%s,%s) as_of=%v", ch, st, payload["as_of"])
				}
				totalNum := int(payload["total"].(float64))
				if listTotal < 0 {
					listTotal = totalNum
				}
				items, _ := payload["items"].([]any)
				for _, rawItem := range items {
					m := rawItem.(map[string]any)
					eff := cleanString(m["effective_status"])
					rc := cleanString(m["reason_code"])
					if st != "all" && eff != st {
						t.Fatalf("list (%s,%s) returned effective_status=%q item=%#v", ch, st, eff, m)
					}
					if rc == "" || rc == "pending_verification" {
						t.Fatalf("invalid reason_code=%q item=%#v", rc, m)
					}
					if m["verification_required"] == true && eff == "limited" && rc != accounts.ReasonAccountVerificationRequired {
						t.Fatalf("verification account must use account_verification_required, got %q", rc)
					}
					key := cleanString(m["access_token"])
					if key == "" {
						key = cleanString(m["id"])
					}
					listKeys[key] = struct{}{}
				}
				if len(items) < 500 || len(listKeys) >= totalNum {
					break
				}
			}

			if listTotal != want || len(listKeys) != want {
				t.Fatalf("(%s,%s): list total=%d collected=%d, want summary=%d", ch, st, listTotal, len(listKeys), want)
			}

			// 2b. 拉取 /api/accounts/ids?status_mode=effective 验证 ID 集合完全相等
			q := url.Values{}
			q.Set("status_mode", "effective")
			if ch != "all" {
				q.Set("channel", ch)
			}
			if st != "all" {
				q.Set("status", st)
			}
			idsRec := authUsersRequest(t, handler, http.MethodGet, "/api/accounts/ids?"+q.Encode(), "test-auth", "")
			if idsRec.Code != http.StatusOK {
				t.Fatalf("ids (%s,%s) status=%d body=%s", ch, st, idsRec.Code, idsRec.Body.String())
			}
			idsPayload := decodeAuthResult(t, idsRec)
			idsTotal := int(idsPayload["total"].(float64))
			rawTokens, _ := idsPayload["tokens"].([]any)
			if idsTotal != want || len(rawTokens) != want {
				t.Fatalf("(%s,%s): ids total=%d len=%d, want %d", ch, st, idsTotal, len(rawTokens), want)
			}
			for _, tok := range rawTokens {
				s := cleanString(tok)
				if _, exists := listKeys[s]; !exists {
					t.Fatalf("(%s,%s): id %q present in /api/accounts/ids but absent from /api/accounts", ch, st, s)
				}
			}
		}
	}

	// 3. 验证默认/stored 模式保持旧存储状态兼容，同时仍下发 effective_status 与 reason_code
	storedRec := authUsersRequest(t, handler, http.MethodGet, "/api/accounts?status=normal&keyword=cg-web-0050", "test-auth", "")
	if storedRec.Code != http.StatusOK {
		t.Fatalf("stored list status=%d body=%s", storedRec.Code, storedRec.Body.String())
	}
	storedItems, _ := decodeAuthResult(t, storedRec)["items"].([]any)
	if len(storedItems) != 1 {
		t.Fatalf("stored mode must still find cg-web-0050 under status=normal, got %d", len(storedItems))
	}
	m50 := storedItems[0].(map[string]any)
	if m50["effective_status"] != accounts.EffectiveStatusLimited || m50["reason_code"] != accounts.ReasonImageCooldown {
		t.Fatalf("stored mode item should expose effective_status=limited/image_cooldown, got %#v", m50)
	}

	// 4. 推进时钟 10 分钟后，所有生图/上传冷却自然到期，summary 立刻反映最新运行态（15 个冷却号回流 normal）
	beforeNormal := summary.ByStatus.Normal
	beforeLimited := summary.ByStatus.Limited
	currentNow = fixedNow.Add(10 * time.Minute)

	sumAfterRec := authUsersRequest(t, handler, http.MethodGet, "/api/accounts/summary", "test-auth", "")
	if sumAfterRec.Code != http.StatusOK {
		t.Fatalf("after-expiry summary status=%d", sumAfterRec.Code)
	}
	var afterSummary accounts.AccountPoolSummary
	if err := json.Unmarshal(sumAfterRec.Body.Bytes(), &afterSummary); err != nil {
		t.Fatal(err)
	}
	if afterSummary.ByStatus.Normal != beforeNormal+15 || afterSummary.ByStatus.Limited != beforeLimited-15 {
		t.Fatalf("cooldown expiry delta mismatch: before=(%d,%d) after=(%d,%d)",
			beforeNormal, beforeLimited, afterSummary.ByStatus.Normal, afterSummary.ByStatus.Limited)
	}
}

type failingAccountsRepo struct {
	accounts.AccountRepository
	loadErr error
}

func (f failingAccountsRepo) LoadRawAccounts(_ context.Context) ([]map[string]any, error) {
	return nil, f.loadErr
}

type blockingAccountsRepo struct {
	accounts.AccountRepository
	started chan struct{}
	release chan struct{}
	calls   atomic.Int32
	items   []map[string]any
}

func (b *blockingAccountsRepo) LoadRawAccounts(ctx context.Context) ([]map[string]any, error) {
	if b.calls.Add(1) == 1 && b.started != nil {
		close(b.started)
	}
	if b.release != nil {
		select {
		case <-b.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return b.items, nil
}

type notReadyAccountsStorage struct {
	storage.Memory
}

func (notReadyAccountsStorage) BusinessStorageReady() bool {
	return false
}

func (notReadyAccountsStorage) UnreadyDomains() []string {
	return []string{storage.DomainAccounts}
}

func (notReadyAccountsStorage) IsDomainReady(domain string) bool {
	return domain != storage.DomainAccounts
}

func (notReadyAccountsStorage) IsMaintenance() bool {
	return false
}

func (notReadyAccountsStorage) MaintenanceReason() string {
	return ""
}

var _ storage.DomainReadiness = notReadyAccountsStorage{}

func TestOpsP6_AccountsSummaryAuthHEADValidationAndErrors(t *testing.T) {
	handler, _, _ := accountsWriteServer(t, `{"auth-key":"test-auth"}`, []map[string]any{
		{"id": "acc-1", "access_token": "tok-1", "source_type": "web", "status": "正常", "quota": 10},
	})

	// 1. 匿名访问 401
	anonReq := httptest.NewRequest(http.MethodGet, "/api/accounts/summary", nil)
	anonRec := httptest.NewRecorder()
	handler.ServeHTTP(anonRec, anonReq)
	if anonRec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous GET /api/accounts/summary status=%d, want 401", anonRec.Code)
	}

	// 2. 应用 API Key 访问管理端 401
	keyReq := httptest.NewRequest(http.MethodGet, "/api/accounts/summary", nil)
	keyReq.Header.Set("Authorization", "Bearer sk-app-key-not-admin")
	keyRec := httptest.NewRecorder()
	handler.ServeHTTP(keyRec, keyReq)
	if keyRec.Code != http.StatusUnauthorized {
		t.Fatalf("API key GET /api/accounts/summary status=%d, want 401", keyRec.Code)
	}

	// 3. 管理员 HEAD /api/accounts/summary 返回 200、no-store、空正文
	headRec := authUsersRequest(t, handler, http.MethodHead, "/api/accounts/summary", "test-auth", "")
	if headRec.Code != http.StatusOK {
		t.Fatalf("HEAD /api/accounts/summary status=%d", headRec.Code)
	}
	if headRec.Body.Len() != 0 {
		t.Fatalf("HEAD /api/accounts/summary must have empty body, got %q", headRec.Body.String())
	}
	if headRec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("HEAD Cache-Control = %q", headRec.Header().Get("Cache-Control"))
	}

	// 4. 尾斜杠别名 /api/accounts/summary/ 返回 200
	slashRec := authUsersRequest(t, handler, http.MethodGet, "/api/accounts/summary/", "test-auth", "")
	if slashRec.Code != http.StatusOK {
		t.Fatalf("GET /api/accounts/summary/ status=%d", slashRec.Code)
	}

	// 5. 非法与重复 status_mode 返回 400
	for _, target := range []string{
		"/api/accounts?status_mode=bogus",
		"/api/accounts?status_mode=stored&status_mode=effective",
		"/api/accounts/ids?status_mode=bogus",
	} {
		rec := authUsersRequest(t, handler, http.MethodGet, target, "test-auth", "")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("GET %s status=%d body=%s, want 400", target, rec.Code, rec.Body.String())
		}
	}

	// 6. 业务域未就绪返 503 business_storage_not_ready
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"auth-key":"test-auth"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := config.Load(config.LoadOptions{Path: cfgPath, Version: "1.0.0", Env: accountGroupsNoopEnv})
	if err != nil {
		t.Fatal(err)
	}
	notReadyHandler := NewWithOptions(Options{
		Config:   store,
		Logger:   observability.NewLogger(nil),
		Calls:    observability.NewCallRecorder(),
		Storage:  notReadyAccountsStorage{},
		Channels: channels.Default(),
	})
	nrRec := authUsersRequest(t, notReadyHandler, http.MethodGet, "/api/accounts/summary", "test-auth", "")
	if nrRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("domain not ready status=%d body=%s, want 503", nrRec.Code, nrRec.Body.String())
	}
	if !strings.Contains(nrRec.Body.String(), "business_storage_not_ready") {
		t.Fatalf("expected business_storage_not_ready, got %s", nrRec.Body.String())
	}

	// 7. DB 读取失败返回脱敏 503 accounts_read_failed（严禁返回 200 假零值或泄露 DSN）
	failHandler := NewWithOptions(Options{
		Config:       store,
		Logger:       observability.NewLogger(nil),
		Calls:        observability.NewCallRecorder(),
		Storage:      storage.Memory{},
		Channels:     channels.Default(),
		AccountsRepo: failingAccountsRepo{loadErr: errors.New("dial postgres://admin:supersecret@db.local:5432/jm refused")},
	})
	failRec := authUsersRequest(t, failHandler, http.MethodGet, "/api/accounts/summary", "test-auth", "")
	if failRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("DB failure status=%d body=%s, want 503", failRec.Code, failRec.Body.String())
	}
	failBody := failRec.Body.String()
	if !strings.Contains(failBody, "accounts_read_failed") {
		t.Fatalf("expected accounts_read_failed, got %s", failBody)
	}
	if strings.Contains(failBody, "supersecret") || strings.Contains(failBody, "db.local") {
		t.Fatalf("DB failure response leaked raw error/DSN: %s", failBody)
	}
}

func TestOpsP6_AccountsSummaryCoalescing(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"auth-key":"test-auth"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := config.Load(config.LoadOptions{Path: cfgPath, Version: "1.0.0", Env: accountGroupsNoopEnv})
	if err != nil {
		t.Fatal(err)
	}

	repo := &blockingAccountsRepo{
		started: make(chan struct{}),
		release: make(chan struct{}),
		items: []map[string]any{
			{"id": "a1", "access_token": "tok-a1", "source_type": "web", "status": "正常", "quota": 15},
			{"id": "a2", "session_token": "sess-a2", "source_type": "vivify", "status": "正常", "remaining_credits": 25},
		},
	}
	handler := NewWithOptions(Options{
		Config:       store,
		Logger:       observability.NewLogger(nil),
		Calls:        observability.NewCallRecorder(),
		Storage:      storage.Memory{},
		Channels:     channels.Default(),
		AccountsRepo: repo,
	})

	// 先登录一次获取共用管理员 Cookie，再并发发起 8 次 summary 请求
	loginBody := `{"password":"test-auth"}`
	loginReq := httptest.NewRequest(http.MethodPost, "/auth/login", strings.NewReader(loginBody))
	loginReq.Header.Set("Content-Type", "application/json")
	loginReq.Header.Set("Origin", "http://example.com")
	loginRec := httptest.NewRecorder()
	handler.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login status=%d body=%s", loginRec.Code, loginRec.Body.String())
	}
	cookies := loginRec.Result().Cookies()

	const workers = 8
	var wg sync.WaitGroup
	codes := make([]int, workers)
	totals := make([]int, workers)

	// 先启动第 1 个请求进入 LoadRawAccounts，确保后续 7 个并发命中同一在途 flight
	wg.Add(1)
	go func() {
		defer wg.Done()
		req := httptest.NewRequest(http.MethodGet, "/api/accounts/summary", nil)
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		codes[0] = rec.Code
		var s accounts.AccountPoolSummary
		if json.Unmarshal(rec.Body.Bytes(), &s) == nil {
			totals[0] = s.Total
		}
	}()
	<-repo.started

	for i := 1; i < workers; i++ {
		idx := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/api/accounts/summary", nil)
			for _, c := range cookies {
				req.AddCookie(c)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			codes[idx] = rec.Code
			var s accounts.AccountPoolSummary
			if json.Unmarshal(rec.Body.Bytes(), &s) == nil {
				totals[idx] = s.Total
			}
		}()
	}

	// 短暂等待并发协程排队到 flight.done，再放行
	time.Sleep(40 * time.Millisecond)
	close(repo.release)
	wg.Wait()

	for i := 0; i < workers; i++ {
		if codes[i] != http.StatusOK || totals[i] != 2 {
			t.Fatalf("worker %d: code=%d total=%d, want (200, 2)", i, codes[i], totals[i])
		}
	}
	if gotCalls := repo.calls.Load(); gotCalls != 1 {
		t.Fatalf("concurrent summary requests should coalesce to 1 DB load, got %d", gotCalls)
	}

	// 完成后再次请求必须触发新一次读取（绝不缓存陈旧历史）
	repo.release = nil
	nextReq := httptest.NewRequest(http.MethodGet, "/api/accounts/summary", nil)
	for _, c := range cookies {
		nextReq.AddCookie(c)
	}
	nextRec := httptest.NewRecorder()
	handler.ServeHTTP(nextRec, nextReq)
	if nextRec.Code != http.StatusOK {
		t.Fatalf("second summary status=%d", nextRec.Code)
	}
	if gotCalls := repo.calls.Load(); gotCalls != 2 {
		t.Fatalf("post-flight summary request must fetch fresh state (no stale cache), got calls=%d", gotCalls)
	}
}

type panickingAccountsRepo struct {
	accounts.AccountRepository
	started   chan struct{}
	release   chan struct{}
	calls     atomic.Int32
	shouldDie atomic.Bool
	items     []map[string]any
}

func (p *panickingAccountsRepo) LoadRawAccounts(ctx context.Context) ([]map[string]any, error) {
	if p.calls.Add(1) == 1 {
		if p.started != nil {
			close(p.started)
		}
		if p.release != nil {
			select {
			case <-p.release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
	if p.shouldDie.Load() {
		panic("simulated accounts summary loader panic")
	}
	return p.items, nil
}

func TestOpsP6_AccountsSummaryCoalescingLeaderPanicReturnsError(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"auth-key":"test-auth"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := config.Load(config.LoadOptions{Path: cfgPath, Version: "1.0.0", Env: accountGroupsNoopEnv})
	if err != nil {
		t.Fatal(err)
	}

	repo := &panickingAccountsRepo{
		started: make(chan struct{}),
		release: make(chan struct{}),
		items: []map[string]any{
			{"id": "a1", "access_token": "tok-a1", "source_type": "web", "status": "正常", "quota": 15},
		},
	}
	repo.shouldDie.Store(true)

	handler := NewWithOptions(Options{
		Config:       store,
		Logger:       observability.NewLogger(nil),
		Calls:        observability.NewCallRecorder(),
		Storage:      storage.Memory{},
		Channels:     channels.Default(),
		AccountsRepo: repo,
	})

	loginReq := httptest.NewRequest(http.MethodPost, "/auth/login", strings.NewReader(`{"password":"test-auth"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginReq.Header.Set("Origin", "http://example.com")
	loginRec := httptest.NewRecorder()
	handler.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login status=%d body=%s", loginRec.Code, loginRec.Body.String())
	}
	cookies := loginRec.Result().Cookies()

	const waiters = 4
	var wg sync.WaitGroup
	leaderCode := 0
	waiterCodes := make([]int, waiters)
	waiterBodies := make([]string, waiters)

	wg.Add(1)
	go func() {
		defer wg.Done()
		req := httptest.NewRequest(http.MethodGet, "/api/accounts/summary", nil)
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		leaderCode = rec.Code
	}()
	<-repo.started

	for i := 0; i < waiters; i++ {
		idx := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/api/accounts/summary", nil)
			for _, c := range cookies {
				req.AddCookie(c)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			waiterCodes[idx] = rec.Code
			waiterBodies[idx] = rec.Body.String()
		}()
	}

	time.Sleep(40 * time.Millisecond)
	close(repo.release)
	wg.Wait()

	if leaderCode == http.StatusOK {
		t.Fatalf("panicking leader must not return 200 OK")
	}
	for i := 0; i < waiters; i++ {
		if waiterCodes[i] != http.StatusServiceUnavailable {
			t.Fatalf("coalesced waiter %d got status=%d body=%s, want 503 (never 200 all-zero summary)", i, waiterCodes[i], waiterBodies[i])
		}
		if !strings.Contains(waiterBodies[i], "accounts_read_failed") {
			t.Fatalf("coalesced waiter %d expected accounts_read_failed, got %s", i, waiterBodies[i])
		}
	}

	// leader 异常退出后 flight 必须已清理，后续请求恢复正常 200。
	repo.shouldDie.Store(false)
	nextReq := httptest.NewRequest(http.MethodGet, "/api/accounts/summary", nil)
	for _, c := range cookies {
		nextReq.AddCookie(c)
	}
	nextRec := httptest.NewRecorder()
	handler.ServeHTTP(nextRec, nextReq)
	if nextRec.Code != http.StatusOK {
		t.Fatalf("post-panic summary status=%d body=%s, want 200", nextRec.Code, nextRec.Body.String())
	}
	var sum accounts.AccountPoolSummary
	if err := json.Unmarshal(nextRec.Body.Bytes(), &sum); err != nil {
		t.Fatalf("decode post-panic summary: %v", err)
	}
	if sum.Total != 1 {
		t.Fatalf("post-panic summary total=%d, want 1", sum.Total)
	}
}
