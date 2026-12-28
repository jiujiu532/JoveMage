package accounts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/storage"
)

func openTestAccountsSQLStore(t *testing.T, dbPath string, mode storage.OpenMode) *storage.SQLStore {
	t.Helper()
	store, err := storage.OpenSQL(context.Background(), storage.SQLOpenOptions{
		Backend:    storage.BackendSQLite,
		SQLitePath: dbPath,
		Mode:       mode,
		InstanceID: "jm_accounts_sql_test",
		AppVersion: "0.9.1",
	})
	if err != nil {
		t.Fatalf("OpenSQL(%v) failed: %v", mode, err)
	}
	return store
}

func newTestSQLAccountsEnv(t *testing.T, now time.Time) (string, *storage.SQLStore, *SQLAccountsDomain, *SQLAccountsRepository, *SQLAccountGroupsRepository, *proxy.GroupRegistry, *Pool) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), storage.DefaultSQLiteFileName)
	store := openTestAccountsSQLStore(t, dbPath, storage.OpenModeInitializeFresh)
	t.Cleanup(func() { _ = store.Close() })

	reg := proxy.NewGroupRegistry()
	pool := NewPool(NewMemoryRepository(), PoolConfig{
		Now:         func() time.Time { return now },
		Concurrency: 2,
		NewID:       sequentialID(),
	})
	domain := NewSQLAccountsDomain(store, reg, pool)
	domain.SetChannelRegistry(channels.Default())
	accRepo := NewSQLAccountsRepository(domain)
	grpRepo := NewSQLAccountGroupsRepository(domain)
	return dbPath, store, domain, accRepo, grpRepo, reg, pool
}

func TestSQLAccountsCRUDGenerationCASIdempotencyAndProjectionBoundary(t *testing.T) {
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	ctx := context.Background()
	_, store, domain, accRepo, _, _, pool := newTestSQLAccountsEnv(t, now)
	actor := Actor{ID: "admin-1"}

	// 1. Create 多渠道账号（ChatGPT / Vivify / igly）+ 去重 + 凭据投影边界验证。
	rawProxy := "http://alice:s3cret@10.0.0.8:8080"
	vivifySess := "vivify-session-secret-001"
	iglyCookie := "igly_sid=igly-cookie-secret-002"
	createInput := AccountCreateInput{
		Tokens: []string{"tok-chatgpt-1", "tok-chatgpt-1"},
		Accounts: []map[string]any{
			{
				"access_token":  "tok-chatgpt-1",
				"source_type":   "web",
				"refresh_token": "rt-chatgpt-secret",
				"proxy":         rawProxy,
				"unknown_meta":  "preserve-me",
			},
			{
				"source_type":       "vivify",
				"session_token":     vivifySess,
				"remaining_credits": 42.5,
			},
			{
				"source_type": "igly",
				"cookie":      iglyCookie,
			},
		},
		Refresh:     true,
		ReturnItems: true,
	}

	idemMeta := WriteMeta{IdempotencyKey: "sql-create-1"}
	created, err := accRepo.Create(ctx, createInput, idemMeta, actor)
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	if created.Added != 3 || created.Skipped != 0 || !created.RefreshDeferred {
		t.Fatalf("unexpected create summary: added=%d skipped=%d deferred=%v", created.Added, created.Skipped, created.RefreshDeferred)
	}
	if created.Generation != 1 || created.CurrentGeneration != 1 || created.PreviousGeneration != 0 || domain.Generation() != 1 {
		t.Fatalf("unexpected generation: %+v domain=%d", created.CommitMeta, domain.Generation())
	}
	if len(created.Items) != 3 {
		t.Fatalf("expected 3 admin items, got %d", len(created.Items))
	}

	// 验证管理员投影（AdminProjectAccounts）vs 通用投影（storage.ProjectRecord）凭据边界。
	var chatgptID, vivifyID, iglyID string
	for _, item := range created.Items {
		id := asString(item["id"])
		if !strings.HasPrefix(id, "token:") {
			t.Fatalf("expected opaque token:<10hex> id, got %q", id)
		}
		switch asString(item["source_type"]) {
		case "web":
			chatgptID = id
			if asString(item["access_token"]) != "tok-chatgpt-1" || asString(item["refresh_token"]) != "rt-chatgpt-secret" {
				t.Fatalf("admin projection must expose top-level credentials: %#v", item)
			}
			if asString(item["proxy"]) != "http://[REDACTED]@10.0.0.8:8080" {
				t.Fatalf("admin projection must still redact proxy password: %#v", item["proxy"])
			}
			generic := storage.ProjectRecord(item)
			if asString(generic["access_token"]) != "[REDACTED]" || asString(generic["refresh_token"]) != "[REDACTED]" {
				t.Fatalf("ProjectRecord must redact all credentials: %#v", generic)
			}
		case "vivify":
			vivifyID = id
			if asString(item["session_token"]) != vivifySess {
				t.Fatalf("admin projection must expose vivify session_token: %#v", item)
			}
			generic := storage.ProjectRecord(item)
			if asString(generic["session_token"]) != "[REDACTED]" {
				t.Fatalf("ProjectRecord must redact session_token: %#v", generic)
			}
		case "igly":
			iglyID = id
			if asString(item["cookie"]) != iglyCookie {
				t.Fatalf("admin projection must expose igly cookie: %#v", item)
			}
			generic := storage.ProjectRecord(item)
			if asString(generic["cookie"]) != "[REDACTED]" {
				t.Fatalf("ProjectRecord must redact cookie: %#v", generic)
			}
		default:
			t.Fatalf("unexpected source_type in %#v", item)
		}
	}

	// 验证幂等记录绝不包含任何明文凭据。
	recBytes, err := json.Marshal(domain.idem["sql-create-1"])
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"tok-chatgpt-1", "rt-chatgpt-secret", "s3cret", vivifySess, iglyCookie} {
		if strings.Contains(string(recBytes), secret) {
			t.Fatalf("idempotency record leaked secret %q: %s", secret, recBytes)
		}
	}

	// 验证幂等重放与同 key 冲突。
	replayed, err := accRepo.Create(ctx, createInput, idemMeta, actor)
	if err != nil {
		t.Fatalf("idempotent replay failed: %v", err)
	}
	if !replayed.Idempotent || replayed.Generation != 1 || replayed.CurrentGeneration != 1 || len(replayed.Items) != 3 {
		t.Fatalf("unexpected replay result: %+v", replayed)
	}
	if _, err := accRepo.Create(ctx, AccountCreateInput{Tokens: []string{"tok-other"}}, idemMeta, actor); err == nil {
		t.Fatal("expected IdempotencyConflictError on different payload")
	} else {
		var idemErr *IdempotencyConflictError
		if !errors.As(err, &idemErr) {
			t.Fatalf("expected *IdempotencyConflictError, got %T: %v", err, err)
		}
	}

	// 验证拒绝已删除旧渠道。
	for _, deleted := range []string{"firefly", "gptimage2", "elss", "tokshub"} {
		_, err := accRepo.Create(ctx, AccountCreateInput{
			Accounts: []map[string]any{{"access_token": "tok-" + deleted, "source_type": deleted}},
		}, WriteMeta{}, actor)
		var valErr *ValidationError
		if !errors.As(err, &valErr) {
			t.Fatalf("expected ValidationError for deleted channel %q, got %v", deleted, err)
		}
	}

	// 验证 expected_generation CAS 冲突。
	staleGen := uint64(99)
	if _, err := accRepo.Create(ctx, AccountCreateInput{Tokens: []string{"tok-cas"}}, WriteMeta{ExpectedGeneration: &staleGen}, actor); err == nil {
		t.Fatal("expected GenerationConflictError")
	} else {
		var genErr *GenerationConflictError
		if !errors.As(err, &genErr) || genErr.Expected != 99 || genErr.Current != 1 {
			t.Fatalf("unexpected GenerationConflictError: %v", err)
		}
	}

	// 2. Update：masked proxy/refresh_token round-trip 保留原值 + 篡改掩码代理返回 ValidationError。
	maskedProxy := "http://[REDACTED]@10.0.0.8:8080"
	maskedRefresh := "[REDACTED]"
	newQuota := 25
	expectedGen1 := uint64(1)
	updated, err := accRepo.Update(ctx, AccountUpdateInput{
		ID:           chatgptID,
		Quota:        &newQuota,
		Proxy:        &maskedProxy,
		RefreshToken: &maskedRefresh,
	}, WriteMeta{ExpectedGeneration: &expectedGen1, IdempotencyKey: "sql-update-1"}, actor)
	if err != nil {
		t.Fatalf("Update with masked round-trip failed: %v", err)
	}
	if updated.Updated != 1 || updated.Generation != 2 || updated.PreviousGeneration != 1 {
		t.Fatalf("unexpected update result: %+v", updated.CommitMeta)
	}
	// 确认数据库中原始代理与未知字段完好保留，未被 [REDACTED] 覆盖。
	rawAccounts, err := domain.LoadRawAccounts(ctx)
	if err != nil {
		t.Fatalf("LoadRawAccounts failed: %v", err)
	}
	if asString(rawAccounts[0]["proxy"]) != rawProxy || asString(rawAccounts[0]["refresh_token"]) != "rt-chatgpt-secret" || asString(rawAccounts[0]["unknown_meta"]) != "preserve-me" {
		t.Fatalf("raw fields corrupted after masked round-trip: %#v", rawAccounts[0])
	}

	// 篡改后的掩码代理必须被拒绝。
	for _, badProxy := range []string{"http://[REDACTED]@other-host:9090", "http://alice:***@10.0.0.8:8080", "[REDACTED]"} {
		p := badProxy
		_, err := accRepo.Update(ctx, AccountUpdateInput{ID: chatgptID, Proxy: &p}, WriteMeta{}, actor)
		var valErr *ValidationError
		if !errors.As(err, &valErr) || valErr.Message != "masked_value_requires_full_replacement" {
			t.Fatalf("expected masked_value_requires_full_replacement for %q, got %v", badProxy, err)
		}
	}

	// 原地替换 access_token：AccountID 保持原稳定不透明 ID，token_hash 同步更新。
	newTok := "tok-chatgpt-1-rotated"
	rotated, err := accRepo.Update(ctx, AccountUpdateInput{
		ID:             chatgptID,
		NewAccessToken: &newTok,
	}, WriteMeta{}, actor)
	if err != nil || rotated.Updated != 1 || rotated.Generation != 3 {
		t.Fatalf("rotate access_token failed: res=%+v err=%v", rotated, err)
	}
	if asString(rotated.Item["id"]) != chatgptID || asString(rotated.Item["access_token"]) != newTok {
		t.Fatalf("rotated item id/token mismatch: %#v", rotated.Item)
	}
	var dbRow storage.AccountRow
	if err := store.DB().Where("account_id_hash = ?", storage.HashKeySHA256(chatgptID)).First(&dbRow).Error; err != nil {
		t.Fatalf("rotated account row lookup by original AccountID failed: %v", err)
	}
	if dbRow.TokenHash != storage.HashKeySHA256(newTok) || dbRow.Version != 3 {
		t.Fatalf("expected updated token_hash and version=3, got hash=%s version=%d", dbRow.TokenHash, dbRow.Version)
	}

	// 3. BatchUpdate（禁用 + 缺失 token 脱敏错误）与 Delete。
	batchRes, err := accRepo.BatchUpdate(ctx, AccountBatchUpdateInput{
		AccessTokens: []string{vivifyID, "secret-missing-token-xyz"},
		Action:       "disable",
	}, WriteMeta{}, actor)
	if err != nil {
		t.Fatalf("BatchUpdate failed: %v", err)
	}
	if batchRes.Updated != 1 || batchRes.Generation != 4 || len(batchRes.Errors) != 1 {
		t.Fatalf("unexpected BatchUpdate result: %+v", batchRes)
	}
	if strings.Contains(batchRes.Errors[0], "secret-missing-token-xyz") || !strings.HasPrefix(batchRes.Errors[0], "token:") {
		t.Fatalf("BatchUpdate error leaked raw token: %q", batchRes.Errors[0])
	}

	// Delete igly 账号，随后验证先前 Update 的幂等重放仍可工作（重建当前视图，不降级 404）。
	delRes, err := accRepo.Delete(ctx, AccountDeleteInput{Tokens: []string{iglyID, chatgptID}}, WriteMeta{}, actor)
	if err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	if delRes.Removed != 2 || len(delRes.Items) != 0 || delRes.Generation != 5 {
		t.Fatalf("unexpected Delete result: %+v", delRes)
	}
	if pool.AppliedGeneration() != 5 {
		t.Fatalf("pool applied generation = %d, want 5", pool.AppliedGeneration())
	}
	// 删除 chatgptID 后重放 sql-update-1：保留原 generation=2、当前 current_generation=5、Item=nil。
	replayedAfterDelete, err := accRepo.Update(ctx, AccountUpdateInput{
		ID:           chatgptID,
		Quota:        &newQuota,
		Proxy:        &maskedProxy,
		RefreshToken: &maskedRefresh,
	}, WriteMeta{ExpectedGeneration: &expectedGen1, IdempotencyKey: "sql-update-1"}, actor)
	if err != nil {
		t.Fatalf("update replay after delete failed: %v", err)
	}
	if !replayedAfterDelete.Idempotent || replayedAfterDelete.Generation != 2 || replayedAfterDelete.CurrentGeneration != 5 || replayedAfterDelete.Item != nil {
		t.Fatalf("unexpected replay after delete: %+v", replayedAfterDelete)
	}
}

func TestSQLAccountsClearCooldownClearsDBAndPool(t *testing.T) {
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	ctx := context.Background()
	_, store, domain, accRepo, _, _, pool := newTestSQLAccountsEnv(t, now)
	actor := Actor{ID: "admin-1"}

	created, err := accRepo.Create(ctx, AccountCreateInput{
		Accounts: []map[string]any{{
			"access_token":               "tok-cool-1",
			"source_type":                "web",
			"status":                     StatusLimited,
			"quota":                      0,
			"image_quota_unknown":        false,
			"last_remote_checked_at":     now.Format(time.RFC3339Nano),
			"cooldown_until":             now.Add(15 * time.Minute).Format(time.RFC3339Nano),
			"upload_cooldown_until":      now.Add(20 * time.Minute).Format(time.RFC3339Nano),
			"rate_limited_until":         now.Add(15 * time.Minute).Format(time.RFC3339Nano),
			"restore_at":                 now.Add(30 * time.Minute).Format(time.RFC3339Nano),
			"verification_required":      true,
			"verification_reason":        "turnstile challenge",
			"verification_set_at":        now.Format(time.RFC3339Nano),
			"last_image_cooldown_reason": "429",
		}},
		ReturnItems: true,
	}, WriteMeta{}, actor)
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	accID := asString(created.Items[0]["id"])

	// 叠加号池内存级生图冷却与上传冷却。
	pool.RecordImageCooldown(accID, 10*time.Minute, "429 image")
	pool.RecordUploadCooldown(accID, 10*time.Minute, "429 upload")

	// 清除前号池不可选。
	if _, err := pool.Select(ctx, SelectOptions{Filter: Filter{ChannelID: "chatgpt", Operation: OperationEdit}}); err == nil {
		t.Fatal("expected account to be blocked before ClearCooldown")
	}

	res, err := accRepo.ClearCooldown(ctx, accID, actor)
	if err != nil {
		t.Fatalf("ClearCooldown failed: %v", err)
	}
	if !res.ClearedDisk || !res.ClearedPool || res.AccountID != accID || res.ChannelID != "chatgpt" {
		t.Fatalf("unexpected ClearCooldown result: %+v", res)
	}
	if asString(res.Item["status"]) != StatusNormal {
		t.Fatalf("expected status=正常 after ClearCooldown, got %#v", res.Item["status"])
	}

	// 核查数据库列与 payload_json 均已清零。
	var row storage.AccountRow
	if err := store.DB().Where("account_id_hash = ?", storage.HashKeySHA256(accID)).First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.Status != StatusNormal || row.CooldownUntilMs != 0 || row.UploadCooldownUntil != 0 || row.LastRemoteCheckedMs != 0 {
		t.Fatalf("DB cooldown/status columns not cleared: %+v", row)
	}
	raws, err := domain.LoadRawAccounts(ctx)
	if err != nil || len(raws) != 1 {
		t.Fatalf("LoadRawAccounts = %d err=%v", len(raws), err)
	}
	for _, field := range []string{"cooldown_until", "upload_cooldown_until", "rate_limited_until", "restore_at", "verification_required", "last_remote_checked_at"} {
		if _, exists := raws[0][field]; exists {
			t.Fatalf("expected field %q cleared from payload_json, still present: %#v", field, raws[0])
		}
	}

	// 清除后文生图与参考图编辑均立即可选。
	sel, err := pool.Select(ctx, SelectOptions{Filter: Filter{ChannelID: "chatgpt", Operation: OperationEdit}})
	if err != nil || sel.AccountID != accID {
		t.Fatalf("expected account selectable after ClearCooldown, got sel=%+v err=%v", sel, err)
	}
	pool.Release(sel)

	// 不存在的账号返回 ErrAccountNotFound。
	if _, err := accRepo.ClearCooldown(ctx, "token:nonexistent", actor); !errors.Is(err, ErrAccountNotFound) {
		t.Fatalf("expected ErrAccountNotFound, got %v", err)
	}
}

func TestSQLAccountGroupsUpsertBindDeleteAtomicAndSharedDomain(t *testing.T) {
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	ctx := context.Background()
	_, store, domain, accRepo, grpRepo, reg, pool := newTestSQLAccountsEnv(t, now)
	actor := Actor{ID: "admin-1"}

	// 预先在 proxy.GroupRegistry 中放入命名 profile / proxy group / defaultRef，验证同步账号组时绝不丢弃它们。
	if _, err := reg.UpsertNamedProfile(proxy.NamedProfile{ID: "office", Name: "Office", Proxy: "http://127.0.0.1:8080", Enabled: proxy.BoolPtr(true)}); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.UpsertGroup(proxy.Group{ID: "east", Name: "East", Enabled: proxy.BoolPtr(true)}); err != nil {
		t.Fatal(err)
	}
	reg.SetDefaultReference("profile:office")

	// 1. Upsert + create_only + proxy 引用校验 + masked round-trip。
	rawGroupProxy := "http://bob:p4ss@10.0.0.9:8080"
	up1, err := grpRepo.Upsert(ctx, AccountGroupUpsert{
		ID:         "sales",
		Name:       "Sales Team",
		Proxy:      rawGroupProxy,
		Enabled:    true,
		Notes:      "primary group",
		CreateOnly: true,
	}, WriteMeta{}, actor)
	if err != nil {
		t.Fatalf("Upsert sales failed: %v", err)
	}
	if up1.Generation != 1 || domain.Generation() != 1 || accRepo.Generation() != 1 || grpRepo.Generation() != 1 {
		t.Fatalf("shared generation mismatch after Upsert: %+v", up1.CommitMeta)
	}
	grpGen, err := domain.GroupGeneration(ctx)
	if err != nil || grpGen != 1 {
		t.Fatalf("GroupGeneration = %d err=%v, want 1", grpGen, err)
	}
	if ag, ok := reg.AccountGroup("sales"); !ok || ag.Proxy != rawGroupProxy {
		t.Fatalf("registry missing synced account group: ok=%v ag=%+v", ok, ag)
	}

	// create_only 重复创建返回 ValidationError。
	if _, err := grpRepo.Upsert(ctx, AccountGroupUpsert{ID: "sales", CreateOnly: true}, WriteMeta{}, actor); err == nil {
		t.Fatal("expected ValidationError on create_only duplicate")
	} else {
		var valErr *ValidationError
		if !errors.As(err, &valErr) {
			t.Fatalf("expected *ValidationError, got %v", err)
		}
	}

	// masked round-trip 保留原代理，篡改掩码代理拒绝。
	upMasked, err := grpRepo.Upsert(ctx, AccountGroupUpsert{
		ID:      "sales",
		Name:    "Sales Renamed",
		Proxy:   proxy.MaskProxyCredentials(rawGroupProxy),
		Enabled: true,
	}, WriteMeta{}, actor)
	if err != nil {
		t.Fatalf("Upsert masked round-trip failed: %v", err)
	}
	if asString(upMasked.Group["proxy"]) != rawGroupProxy || upMasked.Generation != 2 {
		t.Fatalf("masked round-trip failed: %#v", upMasked.Group)
	}
	if _, err := grpRepo.Upsert(ctx, AccountGroupUpsert{
		ID:      "sales",
		Proxy:   "http://[REDACTED]@10.0.0.99:8080",
		Enabled: true,
	}, WriteMeta{}, actor); err == nil {
		t.Fatal("expected ValidationError for modified masked group proxy")
	}

	// 引用校验：合法 group:east 通过，缺失 profile:missing 拒绝。
	if _, err := grpRepo.Upsert(ctx, AccountGroupUpsert{Name: "Ops", ProxyGroupID: "east", Enabled: true}, WriteMeta{}, actor); err != nil {
		t.Fatalf("Upsert with ProxyGroupID=east failed: %v", err)
	}
	if _, err := grpRepo.Upsert(ctx, AccountGroupUpsert{ID: "bad", Proxy: "profile:missing", Enabled: true}, WriteMeta{}, actor); err == nil {
		t.Fatal("expected ValidationError for missing proxy profile")
	}

	// 2. 创建账号并 Bind 到 sales 分组（共享 generation 连续推进 + 跨仓储共享幂等命名空间）。
	createRes, err := accRepo.Create(ctx, AccountCreateInput{
		Tokens:      []string{"tok-g1", "tok-g2"},
		ReturnItems: true,
	}, WriteMeta{}, actor)
	if err != nil || createRes.Generation != 4 {
		t.Fatalf("Create after 3 group upserts: res=%+v err=%v", createRes.CommitMeta, err)
	}

	bindRes, err := grpRepo.Bind(ctx, AccountGroupBind{
		AccessTokens: []string{"tok-g1", "tok-missing-raw"},
		GroupID:      "sales",
	}, WriteMeta{IdempotencyKey: "shared-idem-key"}, actor)
	if err != nil {
		t.Fatalf("Bind failed: %v", err)
	}
	if bindRes.Updated != 1 || bindRes.Generation != 5 || len(bindRes.Errors) != 1 || strings.Contains(bindRes.Errors[0], "tok-missing-raw") {
		t.Fatalf("unexpected Bind result: %+v", bindRes)
	}
	// 跨仓储复用同幂等键不同操作 -> IdempotencyConflictError。
	if _, err := accRepo.Create(ctx, AccountCreateInput{Tokens: []string{"tok-g3"}}, WriteMeta{IdempotencyKey: "shared-idem-key"}, actor); err == nil {
		t.Fatal("expected cross-repo IdempotencyConflictError")
	} else {
		var idemErr *IdempotencyConflictError
		if !errors.As(err, &idemErr) {
			t.Fatalf("expected *IdempotencyConflictError, got %v", err)
		}
	}

	// 验证 DB 与号池已绑定 group_id=sales。
	snap1, ok := pool.GetAccount("tok-g1")
	if !ok || asString(snap1.Fields["group_id"]) != "sales" {
		t.Fatalf("pool not synced with group_id=sales: ok=%v fields=%#v", ok, snap1.Fields)
	}

	// 3. Delete sales 分组：同一短事务内解绑账号 + 删除分组 + 同步 Registry 与 Pool。
	delRes, err := grpRepo.Delete(ctx, "sales", WriteMeta{}, actor)
	if err != nil {
		t.Fatalf("Delete group failed: %v", err)
	}
	if delRes.Deleted != "sales" || delRes.Generation != 6 || len(delRes.Groups) != 1 {
		t.Fatalf("unexpected Delete group result: %+v", delRes)
	}

	// 验证 DB 中账号已解绑（列与 payload_json 均为空）。
	var boundCount int64
	if err := store.DB().Model(&storage.AccountRow{}).Where("group_id = ?", "sales").Count(&boundCount).Error; err != nil {
		t.Fatal(err)
	}
	if boundCount != 0 {
		t.Fatalf("expected 0 accounts still bound to sales in DB, got %d", boundCount)
	}
	raws, err := domain.LoadRawAccounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range raws {
		if asString(item["group_id"]) != "" {
			t.Fatalf("account payload_json still bound after group delete: %#v", item)
		}
	}

	// 验证 Registry 移除 sales，同时完整保留 office / east / defaultRef！
	if _, exists := reg.AccountGroup("sales"); exists {
		t.Fatal("deleted account group still present in proxy.GroupRegistry")
	}
	if _, ok := reg.AccountGroup("ops"); !ok {
		t.Fatal("unrelated account group ops was lost in proxy.GroupRegistry")
	}
	if _, ok := reg.NamedProfile("office"); !ok {
		t.Fatal("proxy profile office was lost during account group registry sync")
	}
	if _, ok := reg.Group("east"); !ok {
		t.Fatal("proxy group east was lost during account group registry sync")
	}
	if reg.DefaultReference() != "profile:office" {
		t.Fatalf("default proxy ref lost: %q", reg.DefaultReference())
	}

	// 验证 Pool 中账号已解绑。
	snapAfter, ok := pool.GetAccount("tok-g1")
	if !ok || asString(snapAfter.Fields["group_id"]) != "" {
		t.Fatalf("pool still has bound group_id after delete: ok=%v fields=%#v", ok, snapAfter.Fields)
	}

	// 删除不存在分组返回 NotFoundError。
	if _, err := grpRepo.Delete(ctx, "sales", WriteMeta{}, actor); err == nil {
		t.Fatal("expected NotFoundError deleting missing group")
	} else {
		var nf *NotFoundError
		if !errors.As(err, &nf) {
			t.Fatalf("expected *NotFoundError, got %v", err)
		}
	}
}

func TestSQLAccountsApplyRefreshResultCAS(t *testing.T) {
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	ctx := context.Background()
	_, _, domain, accRepo, _, _, pool := newTestSQLAccountsEnv(t, now)
	actor := Actor{ID: "admin-1"}

	created, err := accRepo.Create(ctx, AccountCreateInput{
		Accounts: []map[string]any{{
			"access_token":  "tok-ref-v1",
			"refresh_token": "rt-ref-v1",
			"source_type":   "web",
			"status":        StatusAbnormal,
		}},
		ReturnItems: true,
	}, WriteMeta{}, actor)
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	accID := asString(created.Items[0]["id"])
	snapBefore, ok := pool.GetAccount(accID)
	if !ok {
		t.Fatal("account missing in pool")
	}
	startDigest := AccountCredentialDigest(snapBefore)

	// 1. 匹配凭据指纹的续期成功落库并恢复状态 + 同步号池。
	q := 18
	unk := false
	res, err := accRepo.ApplyRefreshResult(ctx, RefreshApply{
		Identity:             accID,
		ExpectedCredDigest:   startDigest,
		Kind:                 RefreshOutcomeUpdated,
		NewAccessToken:       "tok-ref-v2",
		NewRefreshToken:      "rt-ref-v2",
		NewQuota:             &q,
		NewImageQuotaUnknown: &unk,
	}, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("ApplyRefreshResult failed: %v", err)
	}
	if !res.Updated || res.Conflict || res.Generation != 2 {
		t.Fatalf("unexpected refresh commit result: %+v", res)
	}
	snapAfter, ok := pool.GetAccount(accID)
	if !ok || snapAfter.AccessToken != "tok-ref-v2" || snapAfter.Quota != 18 || snapAfter.Status != StatusNormal {
		t.Fatalf("pool snapshot after refresh mismatch: %+v", snapAfter)
	}

	// 2. 使用陈旧凭据指纹（startDigest）的迟到续期必须返回 Conflict 且绝不覆盖新凭据！
	staleRes, err := accRepo.ApplyRefreshResult(ctx, RefreshApply{
		Identity:           accID,
		ExpectedCredDigest: startDigest,
		Kind:               RefreshOutcomeUpdated,
		NewAccessToken:     "tok-stale-overwrite",
		NewRefreshToken:    "rt-stale-overwrite",
	}, now.Add(2*time.Minute))
	if err != nil {
		t.Fatalf("stale ApplyRefreshResult returned unexpected error: %v", err)
	}
	if !staleRes.Conflict || staleRes.Updated || staleRes.Generation != 2 {
		t.Fatalf("expected conflict without advancing generation: %+v", staleRes)
	}
	raws, err := domain.LoadRawAccounts(ctx)
	if err != nil || len(raws) != 1 || asString(raws[0]["access_token"]) != "tok-ref-v2" {
		t.Fatalf("stale refresh overwrote DB credentials: %#v err=%v", raws, err)
	}

	// 3. 临时错误不伤害健康账号；永久吊销标为 StatusAbnormal 但不删号。
	curDigest := AccountCredentialDigest(snapAfter)
	tmpRes, err := accRepo.ApplyRefreshResult(ctx, RefreshApply{
		Identity:           accID,
		ExpectedCredDigest: curDigest,
		Kind:               RefreshOutcomeTemporaryError,
		DiagnosticError:    "upstream 503 timeout",
	}, now.Add(3*time.Minute))
	if err != nil || tmpRes.Updated || tmpRes.Conflict || tmpRes.Generation != 2 {
		t.Fatalf("temporary refresh error should be no-op: %+v err=%v", tmpRes, err)
	}
	invRes, err := accRepo.ApplyRefreshResult(ctx, RefreshApply{
		Identity:           accID,
		ExpectedCredDigest: curDigest,
		Kind:               RefreshOutcomeInvalidated,
		DiagnosticError:    "invalid_grant token=tok-ref-v2",
	}, now.Add(4*time.Minute))
	if err != nil || !invRes.Updated || invRes.Generation != 3 {
		t.Fatalf("invalidated refresh commit failed: %+v err=%v", invRes, err)
	}
	raws, _ = domain.LoadRawAccounts(ctx)
	if asString(raws[0]["status"]) != StatusAbnormal {
		t.Fatalf("expected StatusAbnormal after invalidated refresh, got %#v", raws[0]["status"])
	}
}

func TestSQLAccountsApplyProbeResultsRestartSyncAndConcurrentSelect(t *testing.T) {
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	ctx := context.Background()
	dbPath, store, domain, accRepo, grpRepo, _, pool := newTestSQLAccountsEnv(t, now)
	actor := Actor{ID: "admin-1"}

	// 创建分组与 3 个账号：healthy ChatGPT、exhausted ChatGPT、healthy Vivify（带 remaining_credits）。
	if _, err := grpRepo.Upsert(ctx, AccountGroupUpsert{ID: "prod", Name: "Prod", Proxy: "http://10.0.0.1:8080", Enabled: true}, WriteMeta{}, actor); err != nil {
		t.Fatal(err)
	}
	created, err := accRepo.Create(ctx, AccountCreateInput{
		Accounts: []map[string]any{
			{"access_token": "tok-live-1", "source_type": "web", "group_id": "prod"},
			{"access_token": "tok-live-2", "source_type": "web", "group_id": "prod"},
			{"access_token": "tok-paused-3", "source_type": "web", "group_id": "prod"},
			{"source_type": "vivify", "session_token": "vivify-sess-live", "remaining_credits": 100},
		},
		ReturnItems: true,
	}, WriteMeta{}, actor)
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	id1 := asString(created.Items[0]["id"])
	id2 := asString(created.Items[1]["id"])
	id3 := asString(created.Items[2]["id"])
	idViv := asString(created.Items[3]["id"])

	snap1, _ := pool.GetAccount(id1)
	snap2, _ := pool.GetAccount(id2)
	snapViv, _ := pool.GetAccount(idViv)

	q1, qZero, qViv := 35, 0, 64
	unkFalse := false
	clearErr := ""
	probeTime := now.Add(2 * time.Minute)
	probeRes, err := accRepo.ApplyProbeResults(ctx, []ProbeApply{
		{
			Identity:           id1,
			ExpectedCredDigest: AccountProbeCredentialFingerprint(snap1),
			Transition: Transition{
				Status:            StatusNormal,
				Quota:             &q1,
				ImageQuotaUnknown: &unkFalse,
				MarkChecked:       true,
				MarkAttempted:     true,
				LastEvent:         "probe",
				LastResult:        "ok",
				LastError:         &clearErr,
			},
		},
		{
			Identity:           id2,
			ExpectedCredDigest: AccountProbeCredentialFingerprint(snap2),
			Transition: Transition{
				Status:            StatusLimited,
				Quota:             &qZero,
				ImageQuotaUnknown: &unkFalse,
				MarkChecked:       true,
				MarkAttempted:     true,
				LastEvent:         "probe",
				LastResult:        "exhausted",
			},
			RestoreAt: probeTime.Add(2 * time.Hour).Format(time.RFC3339Nano),
		},
		{
			Identity:           idViv,
			ExpectedCredDigest: AccountProbeCredentialFingerprint(snapViv),
			Transition: Transition{
				Status:            StatusNormal,
				Quota:             &qViv,
				ImageQuotaUnknown: &unkFalse,
				MarkChecked:       true,
				MarkAttempted:     true,
				LastEvent:         "probe",
				LastResult:        "ok",
			},
		},
		{
			Identity:           id3,
			ExpectedCredDigest: "stale-fingerprint-mismatch",
			Transition: Transition{
				Status: StatusAbnormal,
			},
		},
	}, WriteMeta{}, actor, probeTime)
	if err != nil {
		t.Fatalf("ApplyProbeResults failed: %v", err)
	}
	if probeRes.Updated != 3 || len(probeRes.AppliedIdentities) != 3 || len(probeRes.SkippedStale) != 1 || probeRes.SkippedStale[0] != id3 {
		t.Fatalf("unexpected probe commit result: %+v", probeRes)
	}

	// 验证池内人工验证暂停通过绑定的 VerificationPersister 持久化写入 SQL。
	if _, ok := pool.RecordVerificationRequired(id3, "captcha challenge"); !ok {
		t.Fatal("RecordVerificationRequired failed")
	}

	// 核查 jm_accounts 列：remaining_credits、quota、status、last_remote_checked_ms 已持久化。
	var vivRow storage.AccountRow
	if err := store.DB().Where("account_id_hash = ?", storage.HashKeySHA256(idViv)).First(&vivRow).Error; err != nil {
		t.Fatal(err)
	}
	if vivRow.Quota != 64 || vivRow.RemainingCredits == nil || *vivRow.RemainingCredits != 64 || vivRow.LastRemoteCheckedMs != probeTime.UnixMilli() {
		t.Fatalf("vivify probe columns not persisted: %+v", vivRow)
	}

	genBeforeRestart := domain.Generation()
	if err := store.Close(); err != nil {
		t.Fatalf("close store failed: %v", err)
	}

	// 模拟进程重启：重新打开 SQLite -> 构建全新 Registry / Pool / SQLAccountsDomain -> SyncPoolFromDB。
	reopened := openTestAccountsSQLStore(t, dbPath, storage.OpenModeOpenExisting)
	defer func() { _ = reopened.Close() }()

	freshReg := proxy.NewGroupRegistry()
	freshPool := NewPool(NewMemoryRepository(), PoolConfig{
		Now:         func() time.Time { return probeTime.Add(time.Minute) },
		Concurrency: 4,
		NewID:       sequentialID(),
	})
	freshDomain := NewSQLAccountsDomain(reopened, freshReg, freshPool)
	if freshDomain.Generation() != genBeforeRestart {
		t.Fatalf("generation after reopen = %d, want %d", freshDomain.Generation(), genBeforeRestart)
	}
	if err := freshDomain.SyncPoolFromDB(ctx); err != nil {
		t.Fatalf("SyncPoolFromDB failed: %v", err)
	}
	if freshPool.AppliedGeneration() != genBeforeRestart {
		t.Fatalf("freshPool appliedGeneration = %d, want %d", freshPool.AppliedGeneration(), genBeforeRestart)
	}
	if ag, ok := freshReg.AccountGroup("prod"); !ok || ag.Proxy != "http://10.0.0.1:8080" {
		t.Fatalf("account group not restored into fresh registry: ok=%v ag=%+v", ok, ag)
	}

	// 验证重启后探活额度、限流态、暂停验证态全部保留。
	s1, ok := freshPool.GetAccount(id1)
	if !ok || s1.Quota != 35 || s1.Status != StatusNormal || asString(s1.Fields["group_id"]) != "prod" {
		t.Fatalf("restarted snap1 mismatch: ok=%v snap=%+v", ok, s1)
	}
	s2, ok := freshPool.GetAccount(id2)
	if !ok || s2.Status != StatusLimited || s2.Quota != 0 {
		t.Fatalf("restarted snap2 mismatch: ok=%v snap=%+v", ok, s2)
	}
	s3, ok := freshPool.GetAccount(id3)
	if !ok || !s3.VerificationRequired {
		t.Fatalf("restarted snap3 lost verification_required pause: ok=%v snap=%+v", ok, s3)
	}
	sViv, ok := freshPool.GetAccount(idViv)
	if !ok || sViv.Quota != 64 || sViv.ChannelID != "vivify" {
		t.Fatalf("restarted vivify snap mismatch: ok=%v snap=%+v", ok, sViv)
	}

	// 并发 Pool.Select 验证：应仅选中健康账号 id1（跳过限流的 id2 与验证暂停的 id3）。
	var wg sync.WaitGroup
	errCh := make(chan error, 16)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := freshPool.Select(ctx, SelectOptions{
				Filter: Filter{ChannelID: "chatgpt"},
				Wait:   true,
			})
			if err != nil {
				errCh <- err
				return
			}
			defer freshPool.Release(res)
			if res.AccountID != id1 {
				errCh <- fmt.Errorf("expected only healthy account %s, got %s", id1, res.AccountID)
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for selErr := range errCh {
		t.Fatal(selErr)
	}

	// 模拟覆盖恢复导致 DB generation 回退（例如从 genBeforeRestart 回退到 1）：SyncPoolFromDB 仍成功重建。
	if err := reopened.DB().Model(&storage.DomainMetaRow{}).
		Where("domain = ?", storage.DomainAccounts).
		Update("generation", uint64(1)).Error; err != nil {
		t.Fatal(err)
	}
	if err := freshDomain.SyncPoolFromDB(ctx); err != nil {
		t.Fatalf("SyncPoolFromDB after generation rollback failed: %v", err)
	}
	if freshDomain.Generation() != 1 || freshPool.AppliedGeneration() != 1 {
		t.Fatalf("expected generation=1 after rollback sync, got domain=%d pool=%d", freshDomain.Generation(), freshPool.AppliedGeneration())
	}
}

func TestSQLAccountsReadErrorsNeverHiddenMaintenanceAndOptimisticVersion(t *testing.T) {
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	ctx := context.Background()
	_, store, domain, accRepo, grpRepo, _, _ := newTestSQLAccountsEnv(t, now)
	actor := Actor{ID: "admin-1"}

	if _, err := accRepo.Create(ctx, AccountCreateInput{Tokens: []string{"tok-err-1"}}, WriteMeta{}, actor); err != nil {
		t.Fatal(err)
	}

	// 1. 维护模式：阻断业务/管理写入，但允许恢复核验读取与 SyncPoolFromDB。
	store.SetMaintenance(true, "restore_in_progress")
	var unavail *UnavailableError
	if _, err := accRepo.Create(ctx, AccountCreateInput{Tokens: []string{"tok-err-2"}}, WriteMeta{}, actor); !errors.As(err, &unavail) {
		t.Fatalf("expected UnavailableError during maintenance on account Create, got %v", err)
	}
	if _, err := grpRepo.Upsert(ctx, AccountGroupUpsert{ID: "maint"}, WriteMeta{}, actor); !errors.As(err, &unavail) {
		t.Fatalf("expected UnavailableError during maintenance on group Upsert, got %v", err)
	}
	if items, err := domain.LoadRawAccounts(ctx); err != nil || len(items) != 1 {
		t.Fatalf("LoadRawAccounts should remain readable during maintenance: len=%d err=%v", len(items), err)
	}
	if err := domain.SyncPoolFromDB(ctx); err != nil {
		t.Fatalf("SyncPoolFromDB should succeed during maintenance: %v", err)
	}
	store.SetMaintenance(false, "")

	// 2. 行级乐观并发版本冲突验证（updateAccountRowOptimisticTx）。
	var row storage.AccountRow
	if err := store.DB().First(&row).Error; err != nil {
		t.Fatal(err)
	}
	staleRow := row
	staleRow.Version = row.Version + 99
	raw, err := accountRowToRaw(row)
	if err != nil {
		t.Fatal(err)
	}
	err = store.WithTx(ctx, func(tx *gorm.DB) error {
		_, err := updateAccountRowOptimisticTx(tx, staleRow, raw, now.UnixMilli())
		return err
	})
	if !errors.As(err, &unavail) {
		t.Fatalf("expected optimistic concurrency UnavailableError, got %v", err)
	}

	// 3. 关闭数据库后，只读方法必须返回真实数据库错误，绝不返回空切片 + nil！
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := domain.LoadRawAccounts(ctx); !errors.Is(err, storage.ErrDatabaseUnavailable) {
		t.Fatalf("LoadRawAccounts on closed DB must return ErrDatabaseUnavailable, got %v", err)
	}
	if _, err := domain.LoadAccountGroups(ctx); !errors.Is(err, storage.ErrDatabaseUnavailable) {
		t.Fatalf("LoadAccountGroups on closed DB must return ErrDatabaseUnavailable, got %v", err)
	}
	if err := domain.SyncPoolFromDB(ctx); !errors.Is(err, storage.ErrDatabaseUnavailable) {
		t.Fatalf("SyncPoolFromDB on closed DB must return ErrDatabaseUnavailable, got %v", err)
	}
}

type fakeSQLCredentialRefresher struct {
	fn func(ctx context.Context, account map[string]any) (channels.RefreshResult, error)
}

func (f fakeSQLCredentialRefresher) Normalize(any) (channels.Credential, error) {
	return channels.Credential{}, nil
}

func (f fakeSQLCredentialRefresher) Refresh(ctx context.Context, account map[string]any) (channels.RefreshResult, error) {
	return f.fn(ctx, account)
}

type fakeSQLQuotaProbe struct {
	fn func(ctx context.Context, account map[string]any) (channels.QuotaProbeResult, error)
}

func (f fakeSQLQuotaProbe) Probe(ctx context.Context, account map[string]any) (channels.QuotaProbeResult, error) {
	return f.fn(ctx, account)
}

func TestSQLAccountsTokenRefresherAndProbeRefresherEndToEnd(t *testing.T) {
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	ctx := context.Background()
	_, _, domain, accRepo, _, _, pool := newTestSQLAccountsEnv(t, now)
	actor := Actor{ID: "admin-1"}

	created, err := accRepo.Create(ctx, AccountCreateInput{
		Accounts: []map[string]any{{
			"access_token":  "tok-orch-v1",
			"refresh_token": "rt-orch-v1",
			"source_type":   "web",
		}},
		ReturnItems: true,
	}, WriteMeta{}, actor)
	if err != nil {
		t.Fatal(err)
	}
	accID := asString(created.Items[0]["id"])

	// 1. TokenRefresher 端到端测试：单飞合并并发续期并持久化至 SQL。
	var refreshCalls int
	var mu sync.Mutex
	refresher := NewTokenRefresher(pool, accRepo, func(AccountSnapshot) (channels.CredentialRefresher, bool) {
		return fakeSQLCredentialRefresher{
			fn: func(ctx context.Context, account map[string]any) (channels.RefreshResult, error) {
				mu.Lock()
				refreshCalls++
				mu.Unlock()
				time.Sleep(15 * time.Millisecond)
				q := 20
				return channels.RefreshResult{
					AccessToken:  "tok-orch-v2",
					RefreshToken: "rt-orch-v2",
					Quota:        &q,
				}, nil
			},
		}, true
	})
	refresher.Now = func() time.Time { return now.Add(time.Minute) }

	var wg sync.WaitGroup
	results := make([]SingleRefreshResult, 4)
	errs := make([]error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx], errs[idx] = refresher.RefreshAccount(ctx, accID)
		}(i)
	}
	wg.Wait()
	for i := 0; i < 4; i++ {
		if errs[i] != nil || results[i].Outcome != RefreshOutcomeUpdated {
			t.Fatalf("refresh[%d] = %+v err=%v", i, results[i], errs[i])
		}
	}
	if refreshCalls != 1 {
		t.Fatalf("expected singleflight 1 upstream refresh call, got %d", refreshCalls)
	}
	raws, err := domain.LoadRawAccounts(ctx)
	if err != nil || len(raws) != 1 || asString(raws[0]["access_token"]) != "tok-orch-v2" {
		t.Fatalf("refreshed token not persisted: %#v err=%v", raws, err)
	}

	// 2. ProbeRefresher 端到端测试：锁外探活 + SQLAccountsRepository.ApplyProbeResults 落库。
	probeAt := now.Add(15 * time.Minute)
	probeRefresher := &ProbeRefresher{
		Pool:    pool,
		Durable: accRepo,
		Now:     func() time.Time { return probeAt },
		ProbeFor: func(AccountSnapshot) (channels.QuotaProbe, bool) {
			return fakeSQLQuotaProbe{
				fn: func(ctx context.Context, account map[string]any) (channels.QuotaProbeResult, error) {
					q := 11
					unk := false
					return channels.QuotaProbeResult{
						Outcome:           channels.ProbeOK,
						Quota:             &q,
						ImageQuotaUnknown: &unk,
					}, nil
				},
			}, true
		},
	}
	probeRes, err := probeRefresher.Refresh(ctx, ProbeOptions{})
	if err != nil {
		t.Fatalf("ProbeRefresher.Refresh failed: %v", err)
	}
	if probeRes.Probed.OK != 1 || probeRes.Refreshed != 1 || probeRes.CurrentQuota != 11 {
		t.Fatalf("unexpected ProbeRefresher result: %+v", probeRes)
	}
	raws, err = domain.LoadRawAccounts(ctx)
	if err != nil || asInt(raws[0]["quota"]) != 11 {
		t.Fatalf("probed quota not persisted in DB: %#v err=%v", raws, err)
	}
}

// TestSQLAccountsAndGroupsPersistExplicitFalseFlags 回归验证 C1：
// 1. SQLAccountGroupsRepository.Upsert 显式 Enabled=false 持久化为 false 且跨重启保留；
// 2. SQLAccountsRepository.Create 显式已知配额（image_quota_unknown=false）持久化为 false。
func TestSQLAccountsAndGroupsPersistExplicitFalseFlags(t *testing.T) {
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	ctx := context.Background()
	dbPath, store, domain, accRepo, grpRepo, _, _ := newTestSQLAccountsEnv(t, now)
	actor := Actor{ID: "admin-c1"}

	// 1. 创建停用状态的账号组（Enabled: false）。
	grpRes, err := grpRepo.Upsert(ctx, AccountGroupUpsert{
		ID:         "grp-disabled-c1",
		Name:       "Disabled Group C1",
		Enabled:    false,
		Notes:      "must remain false",
		CreateOnly: true,
	}, WriteMeta{}, actor)
	if err != nil {
		t.Fatalf("Upsert disabled group failed: %v", err)
	}
	if enabled, ok := grpRes.Group["enabled"].(bool); !ok || enabled {
		t.Fatalf("Upsert returned group enabled=%#v, want false", grpRes.Group["enabled"])
	}
	var dbGrp storage.AccountGroupRow
	if err := store.DB().Where("group_id_hash = ?", storage.HashKeySHA256("grp-disabled-c1")).First(&dbGrp).Error; err != nil {
		t.Fatalf("query jm_account_groups: %v", err)
	}
	if dbGrp.Enabled {
		t.Fatal("jm_account_groups.enabled persisted as true, want false")
	}

	// 2. 创建已知配额账号（image_quota_unknown=false）与未知配额账号（image_quota_unknown=true）。
	accRes, err := accRepo.Create(ctx, AccountCreateInput{
		Accounts: []map[string]any{
			{
				"access_token":        "tok-known-quota-c1",
				"source_type":         "web",
				"quota":               15,
				"image_quota_unknown": false,
			},
			{
				"access_token":        "tok-unknown-quota-c1",
				"source_type":         "web",
				"quota":               0,
				"image_quota_unknown": true,
			},
		},
		ReturnItems: true,
	}, WriteMeta{}, actor)
	if err != nil {
		t.Fatalf("Create accounts failed: %v", err)
	}
	if accRes.Added != 2 {
		t.Fatalf("Added = %d, want 2", accRes.Added)
	}
	knownID := asString(accRes.Items[0]["id"])
	unknownID := asString(accRes.Items[1]["id"])

	var knownRow, unknownRow storage.AccountRow
	if err := store.DB().Where("account_id_hash = ?", storage.HashKeySHA256(knownID)).First(&knownRow).Error; err != nil {
		t.Fatalf("query known account row: %v", err)
	}
	if knownRow.ImageQuotaUnknown {
		t.Fatal("known-quota AccountRow.ImageQuotaUnknown persisted as true, want false")
	}
	if err := store.DB().Where("account_id_hash = ?", storage.HashKeySHA256(unknownID)).First(&unknownRow).Error; err != nil {
		t.Fatalf("query unknown account row: %v", err)
	}
	if !unknownRow.ImageQuotaUnknown {
		t.Fatal("unknown-quota AccountRow.ImageQuotaUnknown persisted as false, want true")
	}

	// 3. 验证重启加载后两者状态均准确保留。
	groups, err := domain.LoadAccountGroups(ctx)
	if err != nil || len(groups) != 1 || groups[0]["enabled"] != false {
		t.Fatalf("LoadAccountGroups = %#v err=%v", groups, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store2 := openTestAccountsSQLStore(t, dbPath, storage.OpenModeOpenExisting)
	defer func() { _ = store2.Close() }()
	dom2 := NewSQLAccountsDomain(store2, proxy.NewGroupRegistry(), nil)
	groups2, err := dom2.LoadAccountGroups(ctx)
	if err != nil || len(groups2) != 1 || groups2[0]["enabled"] != false {
		t.Fatalf("restarted LoadAccountGroups = %#v err=%v", groups2, err)
	}
	var knownRow2 storage.AccountRow
	if err := store2.DB().Where("account_id_hash = ?", storage.HashKeySHA256(knownID)).First(&knownRow2).Error; err != nil {
		t.Fatal(err)
	}
	if knownRow2.ImageQuotaUnknown {
		t.Fatal("restarted AccountRow.ImageQuotaUnknown = true, want false")
	}
}

// TestSQLAccountsSyncPoolFromDBUnconditionallyClearsIdemCache 回归验证 W4：
// SyncPoolFromDB 在数据库 generation 与内存相同（跨实例同代恢复）或更大时也必须无条件清空
// 进程内幂等缓存，避免恢复前旧幂等键阻断或误重放新时间线请求。
func TestSQLAccountsSyncPoolFromDBUnconditionallyClearsIdemCache(t *testing.T) {
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	ctx := context.Background()
	_, store, domain, accRepo, _, _, _ := newTestSQLAccountsEnv(t, now)
	actor := Actor{ID: "admin-w4"}

	// 1. 写入账号并占用幂等键（dbGen = d.gen = 1）。
	if _, err := accRepo.Create(ctx, AccountCreateInput{
		Tokens: []string{"tok-w4-before"},
	}, WriteMeta{IdempotencyKey: "w4-same-gen-key"}, actor); err != nil {
		t.Fatalf("Create before restore: %v", err)
	}
	if domain.Generation() != 1 || len(domain.idem) != 1 {
		t.Fatalf("precondition failed: gen=%d idemLen=%d", domain.Generation(), len(domain.idem))
	}

	// 2. 模拟跨实例同代覆盖恢复（dbGen 仍为 1，等于 d.gen）：SyncPoolFromDB 必须无条件清空 d.idem。
	if err := domain.SyncPoolFromDB(ctx); err != nil {
		t.Fatalf("SyncPoolFromDB(same gen) failed: %v", err)
	}
	if len(domain.idem) != 0 || len(domain.idemOrder) != 0 {
		t.Fatalf("SyncPoolFromDB(same gen) did not clear idem cache: len=%d order=%d", len(domain.idem), len(domain.idemOrder))
	}
	// 复用旧幂等键提交不同负载应成功而非返回 IdempotencyConflictError。
	resAfterSameGen, err := accRepo.Create(ctx, AccountCreateInput{
		Tokens: []string{"tok-w4-after-same-gen"},
	}, WriteMeta{IdempotencyKey: "w4-same-gen-key"}, actor)
	if err != nil {
		t.Fatalf("Create reusing key after same-gen SyncPoolFromDB failed: %v", err)
	}
	if resAfterSameGen.Idempotent || resAfterSameGen.Added != 1 || resAfterSameGen.Generation != 2 {
		t.Fatalf("unexpected create result after same-gen sync: %+v", resAfterSameGen)
	}

	// 3. 模拟跨实例更高代恢复（dbGen = 50 > d.gen = 2）：SyncPoolFromDB 同样无条件清空 d.idem。
	if err := store.DB().Model(&storage.DomainMetaRow{}).
		Where("domain = ?", storage.DomainAccounts).
		Update("generation", 50).Error; err != nil {
		t.Fatal(err)
	}
	if err := domain.SyncPoolFromDB(ctx); err != nil {
		t.Fatalf("SyncPoolFromDB(higher gen) failed: %v", err)
	}
	if domain.Generation() != 50 || len(domain.idem) != 0 || len(domain.idemOrder) != 0 {
		t.Fatalf("SyncPoolFromDB(higher gen) state wrong: gen=%d idem=%d order=%d", domain.Generation(), len(domain.idem), len(domain.idemOrder))
	}
	resAfterHigherGen, err := accRepo.Create(ctx, AccountCreateInput{
		Tokens: []string{"tok-w4-after-higher-gen"},
	}, WriteMeta{IdempotencyKey: "w4-same-gen-key"}, actor)
	if err != nil {
		t.Fatalf("Create reusing key after higher-gen SyncPoolFromDB failed: %v", err)
	}
	if resAfterHigherGen.Idempotent || resAfterHigherGen.Added != 1 || resAfterHigherGen.Generation != 51 {
		t.Fatalf("unexpected create result after higher-gen sync: %+v", resAfterHigherGen)
	}
}
