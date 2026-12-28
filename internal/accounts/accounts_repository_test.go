package accounts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/storage"
)

// 本文件覆盖 Phase C3c Accounts 域仓库（internal/accounts/accounts_repository.go）：
// create/import 去重与规范化、refresh deferred、Firefly cookie-only 拒绝、update patch
// 字段保留 + masked cookie/proxy round-trip、delete/batch 同步路径、共享 AccountsDomain
// 跨 C3b/C3c 的 generation/idempotency/fail-closed regression。

// newSharedDomainRepo 构造唯一 AccountsDomain 并同时装配 C3b/C3c 两个仓库，用于
// 验证共享状态（mutex / generation / idempotency / unavailable）。
func newSharedDomainRepo(t *testing.T, configBody string, accounts []map[string]any, now time.Time) (*AccountsDomain, *AccountGroupsRepository, *AccountsRepository, *config.Store, *proxy.GroupRegistry, *Pool, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(configBody), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := config.Load(config.LoadOptions{Path: filepath.Join(dir, "config.json"), Version: "test", Env: noopEnv})
	if err != nil {
		t.Fatal(err)
	}
	writer := storage.NewJSONWriter(storage.JSONOptions{DataDir: dir})
	accountsPath, _, _ := writer.Paths()
	if len(accounts) > 0 {
		if err := writer.SaveAccounts(context.Background(), accounts); err != nil {
			t.Fatal(err)
		}
	}
	registry := proxy.LoadGroupRegistry(store.Raw())
	pool := NewPool(NewMemoryRepository(), PoolConfig{Now: func() time.Time { return now }, Concurrency: 2, NewID: sequentialID()})
	domain := NewAccountsDomain(store, writer, accountsPath, registry, pool)
	domain.SetChannelRegistry(channels.Default())
	groupRepo := FromAccountDomain(domain)
	accountsRepo := NewAccountsRepository(domain)
	return domain, groupRepo, accountsRepo, store, registry, pool, dir
}

func TestAccountsCreateDedupesAndNormalizes(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	_, _, repo, _, _, _, dir := newSharedDomainRepo(t, `{"auth-key":"k"}`, []map[string]any{
		{"access_token": "tok-existing", "source_type": "web"},
	}, now)

	result, err := repo.Create(context.Background(), AccountCreateInput{
		Tokens:      []string{"tok-existing", "tok-new", "tok-new"},
		Accounts:    []map[string]any{{"access_token": "tok-new", "source_type": "web", "refresh_token": "rt-secret"}},
		Refresh:     true,
		ReturnItems: true,
	}, WriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Added != 1 || result.Skipped != 1 {
		t.Fatalf("added/skipped = %d/%d", result.Added, result.Skipped)
	}
	if result.Refreshed != 0 || !result.RefreshDeferred {
		t.Fatalf("refreshed/deferred = %d/%v", result.Refreshed, result.RefreshDeferred)
	}
	if result.Generation != 1 || result.CurrentGeneration != 1 || result.PreviousGeneration != 0 {
		t.Fatalf("generation = %d/%d/%d", result.Generation, result.CurrentGeneration, result.PreviousGeneration)
	}
	// items：已登录管理员投影保留顶层四类凭据原文（含 access_token / refresh_token），通用投影仍严格脱敏。
	if len(result.Items) != 2 {
		t.Fatalf("items len = %d", len(result.Items))
	}
	for _, item := range result.Items {
		if asString(item["access_token"]) == "tok-new" {
			if asString(item["refresh_token"]) != "rt-secret" {
				t.Fatalf("admin projection must expose refresh_token: %#v", item)
			}
			if asString(item["status"]) != "正常" || asString(item["type"]) != "free" {
				t.Fatalf("normalization failed: %#v", item)
			}
		}
	}
	// 落盘：refresh_token 仍为 raw（存储不脱敏），created_at 已填充。
	raw, _ := os.ReadFile(filepath.Join(dir, "accounts.json"))
	if !strings.Contains(string(raw), "rt-secret") {
		t.Fatalf("raw refresh_token must persist on disk: %s", raw)
	}
	if !strings.Contains(string(raw), `"created_at"`) {
		t.Fatalf("created_at missing on disk: %s", raw)
	}
}

func TestAccountsRejectsDeletedAndUnknownChannelsOnCreateAndUpdate(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	_, _, repo, _, _, _, dir := newSharedDomainRepo(t, `{"auth-key":"k"}`, []map[string]any{{
		"access_token": "tok-web", "source_type": "web", "status": "正常",
	}}, now)

	for _, deleted := range []string{"firefly", "gptimage2", "elss", "tokshub", "unknown_channel"} {
		_, err := repo.Create(context.Background(), AccountCreateInput{
			Accounts: []map[string]any{{
				"access_token": "tok-" + deleted,
				"source_type":  deleted,
				"cookie":       "sid=secret",
			}},
		}, WriteMeta{}, Actor{ID: "admin"})
		var validation *ValidationError
		if !errors.As(err, &validation) {
			t.Fatalf("create source_type=%q must return ValidationError, got %v", deleted, err)
		}

		_, err = repo.Create(context.Background(), AccountCreateInput{
			Accounts: []map[string]any{{
				"access_token": "tok-ch-" + deleted,
				"channel_id":   deleted,
			}},
		}, WriteMeta{}, Actor{ID: "admin"})
		if !errors.As(err, &validation) {
			t.Fatalf("create channel_id=%q must return ValidationError, got %v", deleted, err)
		}

		badSource := deleted
		_, err = repo.Update(context.Background(), AccountUpdateInput{
			AccessToken: "tok-web",
			SourceType:  &badSource,
		}, WriteMeta{}, Actor{ID: "admin"})
		if !errors.As(err, &validation) {
			t.Fatalf("update source_type=%q must return ValidationError, got %v", deleted, err)
		}
	}

	if repo.Generation() != 0 {
		t.Fatalf("rejected writes must not advance generation: %d", repo.Generation())
	}
	raw, err := os.ReadFile(filepath.Join(dir, "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, deleted := range []string{"firefly", "gptimage2", "elss", "tokshub", "unknown_channel"} {
		if strings.Contains(string(raw), deleted) {
			t.Fatalf("rejected channel %q leaked to disk: %s", deleted, raw)
		}
	}
}

func TestAccountsVivifyAndIglySessionAndCookieLifecycle(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	_, _, repo, _, _, pool, dir := newSharedDomainRepo(t, `{"auth-key":"k"}`, nil, now)

	vivifySess := "vivify-session-secret-token-001"
	iglyCookie := "igly_sid=igly-cookie-secret-val-002"

	created, err := repo.Create(context.Background(), AccountCreateInput{
		Accounts: []map[string]any{
			{"source_type": "vivify", "session_token": vivifySess},
			{"source_type": "igly", "cookie": iglyCookie},
		},
		Refresh:     true,
		ReturnItems: true,
	}, WriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("create vivify/igly accounts: %v", err)
	}
	if created.Added != 2 || created.RefreshDeferred {
		t.Fatalf("added=%d deferred=%v", created.Added, created.RefreshDeferred)
	}
	if len(created.Items) != 2 {
		t.Fatalf("items len = %d", len(created.Items))
	}

	// 已登录管理员投影返回稳定 token:<10hex> id 与四类凭据原文，且绝不改写成 firefly；
	// 通用投影 storage.ProjectRecords 仍严格屏蔽 session_token 与 cookie 明文。
	projectedJSON, _ := json.Marshal(created.Items)
	if strings.Contains(string(projectedJSON), "firefly") {
		t.Fatalf("admin projected items must never rewrite channel to firefly: %s", projectedJSON)
	}
	if !strings.Contains(string(projectedJSON), vivifySess) || !strings.Contains(string(projectedJSON), iglyCookie) {
		t.Fatalf("admin projected items must expose session_token/cookie to logged-in admin: %s", projectedJSON)
	}
	genericJSON, _ := json.Marshal(storage.ProjectRecords(created.Items))
	for _, secret := range []string{vivifySess, iglyCookie, "igly-cookie-secret-val-002"} {
		if strings.Contains(string(genericJSON), secret) {
			t.Fatalf("generic ProjectRecords leaked %q: %s", secret, genericJSON)
		}
	}

	var vivifyID, iglyID string
	for _, item := range created.Items {
		id := asString(item["id"])
		if !strings.HasPrefix(id, "token:") || len(id) != len("token:")+10 {
			t.Fatalf("expected opaque token:<10hex> id, got %q in %#v", id, item)
		}
		switch asString(item["source_type"]) {
		case "vivify":
			vivifyID = id
		case "igly":
			iglyID = id
		default:
			t.Fatalf("unexpected source_type in %#v", item)
		}
	}

	// 使用不透明 token:<10hex> ID 更新、批量改状态与删除均正常工作，且 masked round-trip 保留磁盘原始凭据
	masked := "[REDACTED]"
	newQuota := 12
	updated, err := repo.Update(context.Background(), AccountUpdateInput{
		AccessToken:  vivifyID,
		Quota:        &newQuota,
		SessionToken: &masked,
	}, WriteMeta{}, Actor{ID: "admin"})
	if err != nil || updated.Updated != 1 {
		t.Fatalf("update vivify by opaque id: %v res=%#v", err, updated)
	}

	diskRaw, _ := os.ReadFile(filepath.Join(dir, "accounts.json"))
	if !strings.Contains(string(diskRaw), vivifySess) || !strings.Contains(string(diskRaw), iglyCookie) {
		t.Fatalf("raw credentials must stay intact on disk: %s", diskRaw)
	}
	if strings.Contains(string(diskRaw), "firefly") {
		t.Fatalf("must never rewrite vivify/igly as firefly: %s", diskRaw)
	}

	// 号池已同步并可按渠道选出
	vivRes, err := pool.Select(context.Background(), SelectOptions{Filter: Filter{ChannelID: "vivify"}})
	if err != nil || vivRes.AccountID != vivifyID {
		t.Fatalf("select vivify = %+v err=%v", vivRes, err)
	}
	pool.Release(vivRes)

	delRes, err := repo.Delete(context.Background(), AccountDeleteInput{Tokens: []string{iglyID}}, WriteMeta{}, Actor{ID: "admin"})
	if err != nil || delRes.Removed != 1 {
		t.Fatalf("delete igly by opaque id: %v res=%#v", err, delRes)
	}
}

func TestAccountsCreateIdemRecordCredentialScanAndReplay(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	_, _, repo, _, _, _, _ := newSharedDomainRepo(t, `{"auth-key":"k"}`, nil, now)

	meta := WriteMeta{IdempotencyKey: "create-secure"}
	input := AccountCreateInput{
		Tokens:      []string{"tok-secret-a"},
		Accounts:    []map[string]any{{"access_token": "tok-secret-b", "source_type": "web", "refresh_token": "rt-secret", "cookie": "session=abc"}},
		Refresh:     true,
		ReturnItems: true,
	}
	first, err := repo.Create(context.Background(), input, meta, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	rec, ok := repo.idem["create-secure"]
	if !ok {
		t.Fatal("idempotency record missing")
	}
	encoded, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"tok-secret-a", "tok-secret-b", "rt-secret", "session=abc", "refresh_token", "cookie"} {
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("idempotency record leaked %q: %s", secret, encoded)
		}
	}
	// 幂等重放：不重复写、保留原 generation、返回 current generation。
	second, err := repo.Create(context.Background(), input, meta, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if !second.Idempotent || second.Generation != first.Generation || second.CurrentGeneration != repo.Generation() {
		t.Fatalf("replay = %#v", second)
	}
	if len(second.Items) != len(first.Items) {
		t.Fatalf("return_items replay shape changed: first=%d second=%d", len(first.Items), len(second.Items))
	}
	// 同 key 不同 fingerprint → 409。
	_, err = repo.Create(context.Background(), AccountCreateInput{Tokens: []string{"tok-different"}}, meta, Actor{ID: "admin"})
	var idem *IdempotencyConflictError
	if !errors.As(err, &idem) {
		t.Fatalf("expected IdempotencyConflictError, got %v", err)
	}
}

func TestAccountsUpdatePatchPreservesUntouchedFields(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	_, _, repo, _, _, _, dir := newSharedDomainRepo(t, `{"auth-key":"k"}`, []map[string]any{
		{"access_token": "tok-a", "source_type": "web", "type": "free", "status": "正常", "quota": 10,
			"proxy": "http://alice:secret@host:8080", "cookie": "session=abc123", "refresh_token": "rt-secret",
			"unknown_field": "keep-me", "last_remote_check_result": "ok"},
	}, now)

	status := "禁用"
	quota := 25
	result, err := repo.Update(context.Background(), AccountUpdateInput{
		AccessToken: "tok-a",
		Status:      &status,
		Quota:       &quota,
	}, WriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Updated != 1 || result.Generation != 1 {
		t.Fatalf("result = %#v", result)
	}
	// 落盘：只有显式字段改变，其余 credential/unknown/运行统计保留。
	raw, _ := os.ReadFile(filepath.Join(dir, "accounts.json"))
	for _, want := range []string{`"status": "禁用"`, `"quota": 25`, `"unknown_field": "keep-me"`, "rt-secret", "session=abc123", `"last_remote_check_result": "ok"`, `"proxy": "http://alice:secret@host:8080"`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("accounts.json missing %q: %s", want, raw)
		}
	}
	if result.Item == nil {
		t.Fatal("update must return item")
	}
	if asString(result.Item["access_token"]) != "tok-a" {
		t.Fatalf("item must expose access_token: %#v", result.Item)
	}
	if asString(result.Item["refresh_token"]) != "rt-secret" || asString(result.Item["cookie"]) != "session=abc123" {
		t.Fatalf("admin item must expose refresh_token and cookie: %#v", result.Item)
	}
	if strings.Contains(asString(result.Item["proxy"]), "alice:secret") {
		t.Fatalf("item must still redact proxy credentials: %#v", result.Item)
	}
}

func TestAccountsUpdateMaskedRoundTripPreservesRaw(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	_, _, repo, _, _, _, dir := newSharedDomainRepo(t, `{"auth-key":"k"}`, []map[string]any{
		{"access_token": "tok-a", "source_type": "web", "status": "正常",
			"proxy": "http://alice:secret@host:8080", "cookie": "session=abc123"},
	}, now)

	status := "禁用"
	proxyMasked := "http://[REDACTED]@host:8080"
	cookieMasked := "[REDACTED]"
	_, err := repo.Update(context.Background(), AccountUpdateInput{
		AccessToken: "tok-a",
		Status:      &status,
		Proxy:       &proxyMasked,
		Cookie:      &cookieMasked,
	}, WriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	// masked round-trip：保留 raw proxy/cookie，不写入 [REDACTED]。
	raw, _ := os.ReadFile(filepath.Join(dir, "accounts.json"))
	if strings.Contains(string(raw), "[REDACTED]") {
		t.Fatalf("must not persist masked values: %s", raw)
	}
	if !strings.Contains(string(raw), "http://alice:secret@host:8080") || !strings.Contains(string(raw), "session=abc123") {
		t.Fatalf("raw proxy/cookie must be preserved: %s", raw)
	}
	if !strings.Contains(string(raw), `"status": "禁用"`) {
		t.Fatalf("status must be applied: %s", raw)
	}
}

func TestAccountsUpdateMaskedProxyPartialEditRejected(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	_, _, repo, _, _, _, _ := newSharedDomainRepo(t, `{"auth-key":"k"}`, []map[string]any{
		{"access_token": "tok-a", "source_type": "web", "status": "正常", "proxy": "http://alice:secret@host:8080"},
	}, now)

	proxyChanged := "http://[REDACTED]@otherhost:9090"
	_, err := repo.Update(context.Background(), AccountUpdateInput{
		AccessToken: "tok-a",
		Proxy:       &proxyChanged,
	}, WriteMeta{}, Actor{ID: "admin"})
	var validation *ValidationError
	if !errors.As(err, &validation) {
		t.Fatalf("masked proxy partial edit must 400, got %v", err)
	}
	if validation.Message != "masked_value_requires_full_replacement" {
		t.Fatalf("message = %q", validation.Message)
	}
	if repo.Generation() != 0 {
		t.Fatalf("generation must not advance: %d", repo.Generation())
	}
}

func TestAccountsUpdateFullReplacement(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	_, _, repo, _, _, _, dir := newSharedDomainRepo(t, `{"auth-key":"k"}`, []map[string]any{
		{"access_token": "tok-a", "source_type": "web", "status": "正常", "proxy": "http://alice:secret@host:8080", "cookie": "session=old"},
	}, now)

	newProxy := "http://bob:newpass@newhost:3128"
	newCookie := "session=new-secret"
	_, err := repo.Update(context.Background(), AccountUpdateInput{
		AccessToken: "tok-a",
		Proxy:       &newProxy,
		Cookie:      &newCookie,
	}, WriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "accounts.json"))
	if !strings.Contains(string(raw), "http://bob:newpass@newhost:3128") || !strings.Contains(string(raw), "session=new-secret") {
		t.Fatalf("full replacement must persist: %s", raw)
	}
	if strings.Contains(string(raw), "alice:secret") || strings.Contains(string(raw), "session=old") {
		t.Fatalf("old proxy/cookie must be replaced: %s", raw)
	}
}

func TestAccountsUpdateNotFoundAndNoChanges(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	_, _, repo, _, _, _, _ := newSharedDomainRepo(t, `{"auth-key":"k"}`, []map[string]any{
		{"access_token": "tok-a", "source_type": "web", "status": "正常"},
	}, now)

	// 404。
	status := "禁用"
	_, err := repo.Update(context.Background(), AccountUpdateInput{AccessToken: "tok-missing", Status: &status}, WriteMeta{}, Actor{ID: "admin"})
	var notFound *NotFoundError
	if !errors.As(err, &notFound) {
		t.Fatalf("missing account must 404, got %v", err)
	}
	// 空 mutation → 400（Python「还没有检测到改动」）。
	_, err = repo.Update(context.Background(), AccountUpdateInput{AccessToken: "tok-a"}, WriteMeta{}, Actor{ID: "admin"})
	var validation *ValidationError
	if !errors.As(err, &validation) {
		t.Fatalf("empty mutation must 400, got %v", err)
	}
	// 值未变化的显式字段 → 成功 no-op；返回当前投影，不写盘、不推进 generation。
	sameStatus := "正常"
	result, err := repo.Update(context.Background(), AccountUpdateInput{AccessToken: "tok-a", Status: &sameStatus}, WriteMeta{IdempotencyKey: "noop-update"}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("unchanged field must succeed: %v", err)
	}
	if result.Updated != 0 || result.Item == nil || asString(result.Item["status"]) != StatusNormal {
		t.Fatalf("no-op result = %#v", result)
	}
	if result.Generation != 0 || result.CurrentGeneration != 0 || result.PreviousGeneration != 0 || repo.Generation() != 0 {
		t.Fatalf("generation must not advance: %#v", result.CommitMeta)
	}
	if _, ok := repo.idem["noop-update"]; ok {
		t.Fatal("no-op must not consume idempotency key")
	}
}

func TestAccountsNoGenerationSidecarAndOfflineEditDoesNotLockAfterRestart(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	domain, _, repo, _, _, _, _ := newSharedDomainRepo(t, `{"auth-key":"k"}`, nil, now)

	result, err := repo.Create(context.Background(), AccountCreateInput{Tokens: []string{"tok-a"}}, WriteMeta{}, Actor{ID: "admin"})
	if err != nil || result.Generation != 1 {
		t.Fatalf("create = %#v, err=%v", result, err)
	}
	accountsPath := domain.accountsPath
	sidecarPath := accountsPath + ".generation.json"
	if _, statErr := os.Stat(sidecarPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("pure Go accounts domain must not create .generation.json sidecar: %v", statErr)
	}

	// 即使目录中遗留了旧版/损坏的 .generation.json，且运维离线手动编辑了合法 accounts.json，
	// 重启后也不得因外部 sidecar checksum 不匹配进入 503 永久锁死状态。
	if err := os.WriteFile(sidecarPath, []byte(`{"schema_version":1,"generation":9,"checksum":"stale"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(accountsPath, []byte(`[{"access_token":"tok-offline-edited","source_type":"web","status":"正常"}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	restarted := NewAccountsDomain(domain.configStore, domain.writer, accountsPath, nil, nil)
	if restarted.unavailableErr != nil {
		t.Fatalf("offline manual edit of valid accounts.json must not lock domain on restart: %v", restarted.unavailableErr)
	}
	restartedRepo := NewAccountsRepository(restarted)
	afterRestart, err := restartedRepo.Create(context.Background(), AccountCreateInput{
		Tokens:      []string{"tok-b"},
		ReturnItems: true,
	}, WriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("Create after offline edit + restart failed: %v", err)
	}
	if afterRestart.Generation != 1 || len(afterRestart.Items) != 2 {
		t.Fatalf("after restart create = %#v", afterRestart)
	}
}

func TestAccountsDeleteSyncReturnsEmptyItems(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	_, _, repo, _, _, pool, dir := newSharedDomainRepo(t, `{"auth-key":"k"}`, []map[string]any{
		{"access_token": "tok-a", "source_type": "web"},
		{"access_token": "tok-b", "source_type": "web"},
	}, now)

	result, err := repo.Delete(context.Background(), AccountDeleteInput{Tokens: []string{"tok-a", "tok-missing", "tok-a"}}, WriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Removed != 1 || result.Generation != 1 {
		t.Fatalf("result = %#v", result)
	}
	if len(result.Items) != 0 {
		t.Fatalf("delete items must be empty (Python return_items=False): %#v", result.Items)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "accounts.json"))
	if strings.Contains(string(raw), "tok-a") {
		t.Fatalf("tok-a must be removed: %s", raw)
	}
	if pool.AppliedGeneration() != 1 {
		t.Fatalf("pool applied generation = %d", pool.AppliedGeneration())
	}
}

func TestAccountsDeleteNoMatchNoWrite(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	_, _, repo, _, _, _, dir := newSharedDomainRepo(t, `{"auth-key":"k"}`, []map[string]any{
		{"access_token": "tok-a", "source_type": "web"},
	}, now)

	result, err := repo.Delete(context.Background(), AccountDeleteInput{Tokens: []string{"tok-missing"}}, WriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Removed != 0 || result.Generation != 0 {
		t.Fatalf("result = %#v", result)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "accounts.json"))
	if !strings.Contains(string(raw), "tok-a") {
		t.Fatalf("accounts.json must be unchanged: %s", raw)
	}
}

func TestAccountsBatchUpdateActionAndErrors(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	_, _, repo, _, _, _, dir := newSharedDomainRepo(t, `{"auth-key":"k"}`, []map[string]any{
		{"access_token": "tok-a", "source_type": "web", "status": "正常"},
		{"access_token": "tok-b", "source_type": "web", "status": "正常"},
	}, now)

	// action=disable 优先于 status。
	result, err := repo.BatchUpdate(context.Background(), AccountBatchUpdateInput{
		AccessTokens: []string{"tok-a", "tok-missing"},
		Status:       "正常",
		Action:       "disable",
	}, WriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Updated != 1 {
		t.Fatalf("updated = %d", result.Updated)
	}
	if len(result.Errors) != 1 || result.Errors[0] != opaqueAccountID("tok-missing")+" not found" {
		t.Fatalf("errors = %#v", result.Errors)
	}
	if len(result.Items) != 2 {
		t.Fatalf("batch items len = %d", len(result.Items))
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "accounts.json"))
	if !strings.Contains(string(raw), `"status": "禁用"`) {
		t.Fatalf("disable must apply: %s", raw)
	}

	// 无 action、status=正常 → enable。
	_, err = repo.BatchUpdate(context.Background(), AccountBatchUpdateInput{
		AccessTokens: []string{"tok-a"},
		Status:       "正常",
	}, WriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ = os.ReadFile(filepath.Join(dir, "accounts.json"))
	if !strings.Contains(string(raw), `"status": "正常"`) {
		t.Fatalf("enable must apply: %s", raw)
	}

	// action/status 都空 → 400。
	_, err = repo.BatchUpdate(context.Background(), AccountBatchUpdateInput{AccessTokens: []string{"tok-a"}}, WriteMeta{}, Actor{ID: "admin"})
	var validation *ValidationError
	if !errors.As(err, &validation) {
		t.Fatalf("empty action/status must 400, got %v", err)
	}
}

func TestAccountsBatchUpdateNoMatchNoWrite(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	_, _, repo, _, _, _, dir := newSharedDomainRepo(t, `{"auth-key":"k"}`, []map[string]any{
		{"access_token": "tok-a", "source_type": "web", "status": "正常"},
	}, now)

	result, err := repo.BatchUpdate(context.Background(), AccountBatchUpdateInput{
		AccessTokens: []string{"tok-missing"},
		Status:       "禁用",
	}, WriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Updated != 0 || result.Generation != 0 {
		t.Fatalf("result = %#v", result)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "accounts.json"))
	if !strings.Contains(string(raw), `"status": "正常"`) {
		t.Fatalf("accounts.json must be unchanged: %s", raw)
	}
}

// TestSharedDomainRegression 覆盖协调者要求的四条明确 regression：
//  1. C3b op gen1 → C3c op gen2（共享 generation 连续推进）
//  2. 跨 repo 同 idempotency key 不同 op → 409
//  3. C3b fail-close 后 C3c 拒写
//  4. constructor/shared pointers（同一 domain 实例注入两个 repo）
func TestSharedDomainRegression(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	domain, groupRepo, accountsRepo, _, _, _, _ := newSharedDomainRepo(t, `{"auth-key":"k","account_groups":[{"id":"sales","name":"Sales","proxy":"","enabled":true,"notes":""}]}`, []map[string]any{
		{"access_token": "tok-a", "source_type": "web"},
	}, now)

	// 4. shared pointers。
	if groupRepo.AccountsDomain != domain || accountsRepo.AccountsDomain != domain {
		t.Fatal("C3b/C3c must share the exact same AccountsDomain instance")
	}
	if groupRepo.AccountsDomain != accountsRepo.AccountsDomain {
		t.Fatal("C3b and C3c must embed the same domain pointer")
	}

	// 1. C3b op → gen1，C3c op → gen2。
	groupResult, err := groupRepo.Bind(context.Background(), AccountGroupBind{AccessTokens: []string{"tok-a"}, GroupID: "sales"}, WriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if groupResult.Generation != 1 {
		t.Fatalf("C3b generation = %d", groupResult.Generation)
	}
	accountResult, err := accountsRepo.Create(context.Background(), AccountCreateInput{Tokens: []string{"tok-b"}}, WriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if accountResult.Generation != 2 || accountsRepo.Generation() != 2 || domain.Generation() != 2 {
		t.Fatalf("shared generation = %d (C3b=%d C3c=%d domain=%d)", 2, groupResult.Generation, accountResult.Generation, domain.Generation())
	}

	// 2. 跨 repo 同 key 不同 op → 409。
	meta := WriteMeta{IdempotencyKey: "shared-key"}
	if _, err := groupRepo.Bind(context.Background(), AccountGroupBind{AccessTokens: []string{"tok-b"}, GroupID: "sales"}, meta, Actor{ID: "admin"}); err != nil {
		t.Fatal(err)
	}
	_, err = accountsRepo.Create(context.Background(), AccountCreateInput{Tokens: []string{"tok-c"}}, meta, Actor{ID: "admin"})
	var idem *IdempotencyConflictError
	if !errors.As(err, &idem) {
		t.Fatalf("cross-repo same key must 409, got %v", err)
	}

	// 3. C3b fail-close 后 C3c 拒写。
	domain.failClosedLocked(errors.New("simulated restore failure"))
	var unavailable *UnavailableError
	_, err = groupRepo.Bind(context.Background(), AccountGroupBind{AccessTokens: []string{"tok-a"}, GroupID: ""}, WriteMeta{}, Actor{ID: "admin"})
	if !errors.As(err, &unavailable) {
		t.Fatalf("C3b must fail-closed, got %v", err)
	}
	_, err = accountsRepo.Create(context.Background(), AccountCreateInput{Tokens: []string{"tok-d"}}, WriteMeta{}, Actor{ID: "admin"})
	if !errors.As(err, &unavailable) {
		t.Fatalf("C3c must fail-closed after C3b fail-close, got %v", err)
	}
}

// TestAccountsMaskedValuesNeverPersist：create 无当前 raw 可比较，masked cookie/proxy
// 必须整体拒绝；update 对空 raw 的 masked cookie 同样拒绝，且均不得落盘。
func TestAccountsMaskedValuesNeverPersist(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	_, _, repo, _, _, _, dir := newSharedDomainRepo(t, `{"auth-key":"k"}`, nil, now)

	_, err := repo.Create(context.Background(), AccountCreateInput{
		Accounts: []map[string]any{{
			"access_token": "tok-a", "source_type": "web",
			"cookie": "[REDACTED]", "proxy": "http://user:***@host:8080",
		}},
	}, WriteMeta{}, Actor{ID: "admin"})
	var validation *ValidationError
	if !errors.As(err, &validation) || validation.Message != "masked_value_requires_full_replacement" {
		t.Fatalf("create masked credential must be rejected, got %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "accounts.json")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("rejected create must not write accounts.json: %v", statErr)
	}

	// 先用完整值创建，再清除 cookie，使 update 存在可定位账号但没有 raw cookie。
	if _, err := repo.Create(context.Background(), AccountCreateInput{Tokens: []string{"tok-a"}}, WriteMeta{}, Actor{ID: "admin"}); err != nil {
		t.Fatal(err)
	}
	proxyMasked := "http://user:***@host:8080"
	_, err = repo.Update(context.Background(), AccountUpdateInput{AccessToken: "tok-a", Proxy: &proxyMasked}, WriteMeta{}, Actor{ID: "admin"})
	if !errors.As(err, &validation) || validation.Message != "masked_value_requires_full_replacement" {
		t.Fatalf("masked proxy using Vue asterisks must be rejected, got %v", err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "accounts.json"))
	if strings.Contains(string(raw), "***") {
		t.Fatalf("update must not persist Vue masked proxy: %s", raw)
	}

	cookie := "[REDACTED]"
	_, err = repo.Update(context.Background(), AccountUpdateInput{AccessToken: "tok-a", Cookie: &cookie}, WriteMeta{}, Actor{ID: "admin"})
	if !errors.As(err, &validation) || validation.Message != "masked_value_requires_full_replacement" {
		t.Fatalf("masked cookie on empty raw must be rejected, got %v", err)
	}
	raw, _ = os.ReadFile(filepath.Join(dir, "accounts.json"))
	if strings.Contains(string(raw), "[REDACTED]") {
		t.Fatalf("update must not persist masked cookie: %s", raw)
	}
}

func TestAccountsCreateReturnItemsFalseReplayAndDuplicateNoop(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	_, _, repo, _, _, _, dir := newSharedDomainRepo(t, `{"auth-key":"k"}`, nil, now)
	input := AccountCreateInput{Tokens: []string{"tok-a"}, ReturnItems: false}
	meta := WriteMeta{IdempotencyKey: "create-no-items"}
	first, err := repo.Create(context.Background(), input, meta, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := repo.Create(context.Background(), input, meta, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Items) != 0 || len(second.Items) != 0 || !second.Idempotent || second.Generation != 1 {
		t.Fatalf("return_items=false replay = first:%#v second:%#v", first, second)
	}
	before, err := os.ReadFile(filepath.Join(dir, "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	noop, err := repo.Create(context.Background(), AccountCreateInput{Tokens: []string{"tok-a"}, Refresh: true, ReturnItems: true}, WriteMeta{IdempotencyKey: "duplicate-noop"}, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(filepath.Join(dir, "accounts.json"))
	if noop.Added != 0 || noop.Skipped != 1 || noop.RefreshDeferred || noop.Generation != 1 || string(before) != string(after) {
		t.Fatalf("duplicate no-op = %#v", noop)
	}
	if _, ok := repo.idem["duplicate-noop"]; ok {
		t.Fatal("duplicate-only no-op must not consume idempotency key")
	}
}

func TestAccountsUpdateCommittedReplayReturnsItem(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	_, _, repo, _, _, _, _ := newSharedDomainRepo(t, `{"auth-key":"k"}`, []map[string]any{{"access_token": "tok-a", "source_type": "web", "status": "正常"}}, now)
	status := "禁用"
	input := AccountUpdateInput{AccessToken: "tok-a", Status: &status}
	meta := WriteMeta{IdempotencyKey: "update-replay"}
	first, err := repo.Update(context.Background(), input, meta, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := repo.Update(context.Background(), input, meta, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if first.Item == nil || second.Item == nil || !second.Idempotent || asString(second.Item["status"]) != StatusDisabled || second.Generation != 1 {
		t.Fatalf("update replay = first:%#v second:%#v", first, second)
	}

	// 原提交的账号随后被删除时，同 key 重放仍必须命中提交记录；响应只从当前
	// 严格 read-back 重建，因此 item=nil、items 为空且不会泄漏历史 credential。
	deleted, err := repo.Delete(context.Background(), AccountDeleteInput{Tokens: []string{"tok-a"}}, WriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	third, err := repo.Update(context.Background(), input, meta, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("replay after delete must not degrade to 404: %v", err)
	}
	if !third.Idempotent || third.Generation != 1 || third.PreviousGeneration != 0 || third.CurrentGeneration != deleted.Generation {
		t.Fatalf("replay generations after delete = %#v (delete=%#v)", third.CommitMeta, deleted.CommitMeta)
	}
	if third.Item != nil || len(third.Items) != 0 || third.Updated != 1 {
		t.Fatalf("replay after delete must use current projection: %#v", third)
	}
}

func TestAccountsBatchNoopErrorCapAndStatusValidation(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	_, _, repo, _, _, _, dir := newSharedDomainRepo(t, `{"auth-key":"k"}`, []map[string]any{{"access_token": "tok-a", "source_type": "web", "status": "正常"}}, now)
	before, _ := os.ReadFile(filepath.Join(dir, "accounts.json"))
	tokens := []string{"tok-a"}
	for i := 0; i < 60; i++ {
		tokens = append(tokens, fmt.Sprintf("missing-%d-secret", i))
	}
	result, err := repo.BatchUpdate(context.Background(), AccountBatchUpdateInput{AccessTokens: tokens, Status: StatusNormal}, WriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(filepath.Join(dir, "accounts.json"))
	if result.Updated != 0 || result.Generation != 0 || len(result.Errors) != 50 || string(before) != string(after) {
		t.Fatalf("batch no-op/cap = %#v", result)
	}
	for _, message := range result.Errors {
		if !strings.HasPrefix(message, "token:") || strings.Contains(message, "missing-") {
			t.Fatalf("batch error leaked credential: %q", message)
		}
	}
	_, err = repo.BatchUpdate(context.Background(), AccountBatchUpdateInput{AccessTokens: []string{"tok-a"}, Status: "bogus"}, WriteMeta{}, Actor{ID: "admin"})
	var validation *ValidationError
	if !errors.As(err, &validation) {
		t.Fatalf("unknown status must be rejected: %v", err)
	}
}

func TestAccountsRepositoryRejectsInvalidDomainValues(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	_, _, repo, _, _, _, _ := newSharedDomainRepo(t, `{"auth-key":"k"}`, []map[string]any{{
		"access_token": "tok-a", "source_type": "web", "status": "正常",
	}}, now)
	actor := Actor{ID: "admin"}
	var validation *ValidationError

	status := "bogus"
	if _, err := repo.Update(context.Background(), AccountUpdateInput{AccessToken: "tok-a", Status: &status}, WriteMeta{}, actor); !errors.As(err, &validation) {
		t.Fatalf("repository must reject unknown status: %v", err)
	}
	source := "bogus"
	if _, err := repo.Update(context.Background(), AccountUpdateInput{AccessToken: "tok-a", SourceType: &source}, WriteMeta{}, actor); !errors.As(err, &validation) {
		t.Fatalf("repository must reject unknown source_type: %v", err)
	}
	groupID := "missing"
	if _, err := repo.Update(context.Background(), AccountUpdateInput{AccessToken: "tok-a", GroupID: &groupID}, WriteMeta{}, actor); !errors.As(err, &validation) {
		t.Fatalf("repository must reject unknown group: %v", err)
	}
	proxyRef := "profile:missing"
	if _, err := repo.Update(context.Background(), AccountUpdateInput{AccessToken: "tok-a", Proxy: &proxyRef}, WriteMeta{}, actor); !errors.As(err, &validation) {
		t.Fatalf("repository must reject unknown proxy profile: %v", err)
	}
	if _, err := repo.Create(context.Background(), AccountCreateInput{Accounts: []map[string]any{{
		"access_token": "tok-b", "source_type": "bogus",
	}}}, WriteMeta{}, actor); !errors.As(err, &validation) {
		t.Fatalf("repository create must reject unknown source_type: %v", err)
	}
	if repo.Generation() != 0 {
		t.Fatalf("invalid inputs must not advance generation: %d", repo.Generation())
	}
}

func TestAccountsQuotaAndPartialMaskedCredentialRejected(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	_, _, repo, _, _, _, _ := newSharedDomainRepo(t, `{"auth-key":"k"}`, []map[string]any{{"access_token": "tok-a", "source_type": "web", "status": "正常"}}, now)
	negative := -1
	_, err := repo.Update(context.Background(), AccountUpdateInput{AccessToken: "tok-a", Quota: &negative}, WriteMeta{}, Actor{ID: "admin"})
	var validation *ValidationError
	if !errors.As(err, &validation) {
		t.Fatalf("negative quota must be rejected: %v", err)
	}
	_, err = repo.Create(context.Background(), AccountCreateInput{Accounts: []map[string]any{{"access_token": "tok-b", "source_type": "web", "quota": json.Number("1.5")}}}, WriteMeta{}, Actor{ID: "admin"})
	if !errors.As(err, &validation) {
		t.Fatalf("fractional quota must be rejected: %v", err)
	}
	partial := "session=ab..."
	_, err = repo.Update(context.Background(), AccountUpdateInput{AccessToken: "tok-a", Cookie: &partial}, WriteMeta{}, Actor{ID: "admin"})
	if !errors.As(err, &validation) || validation.Message != "masked_value_requires_full_replacement" {
		t.Fatalf("partial masked cookie must be rejected: %v", err)
	}
}

// TestAccountConstructorsShareNothingButDomain：NewAccountGroupRepository（旧 5 参数）
// 内部创建独立 domain；与显式 NewAccountsDomain 装配的实例互不影响（构造函数回归）。
func TestAccountConstructorsShareNothingButDomain(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	_, _, _, _, _, _, _ = newSharedDomainRepo(t, `{"auth-key":"k"}`, nil, now)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"auth-key":"k"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := config.Load(config.LoadOptions{Path: filepath.Join(dir, "config.json"), Version: "test", Env: noopEnv})
	if err != nil {
		t.Fatal(err)
	}
	writer := storage.NewJSONWriter(storage.JSONOptions{DataDir: dir})
	accountsPath, _, _ := writer.Paths()
	pool := NewPool(NewMemoryRepository(), PoolConfig{Now: func() time.Time { return now }})
	groupRepo := NewAccountGroupRepository(store, writer, accountsPath, proxy.NewGroupRegistry(), pool)

	domain := NewAccountsDomain(store, writer, accountsPath, proxy.NewGroupRegistry(), pool)
	accountsRepo := NewAccountsRepository(domain)
	if groupRepo.AccountsDomain == accountsRepo.AccountsDomain {
		t.Fatal("legacy constructor must create its own independent domain")
	}
}
