package accounts

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/storage"
)

// 本文件覆盖 Phase C3b Account Groups 域仓库（internal/accounts/groups_repository.go）：
// accounts transaction mutex + DomainAccounts generation/idempotency + 两文件事务
// （delete 先解绑 accounts 再删 config，失败补偿恢复）+ 原地刷新 Proxy registry +
// 按同 generation 原地 reconcile AccountPool + 严格 accounts.json reload/.bak。

func noopEnv(string) (string, bool) { return "", false }

func newGroupRepo(t *testing.T, configBody string, accounts []map[string]any, now time.Time) (*AccountGroupsRepository, *config.Store, *proxy.GroupRegistry, *Pool, string) {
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
	repo := NewAccountGroupRepository(store, writer, accountsPath, registry, pool)
	return repo, store, registry, pool, dir
}

func TestAccountGroupBindUpdatesAccountsAndReconcilesPool(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	repo, _, _, pool, dir := newGroupRepo(t, `{"auth-key":"k","account_groups":[{"id":"sales","name":"Sales","proxy":"","enabled":true,"notes":""}]}`, []map[string]any{
		{"access_token": "tok-a", "source_type": "web"},
		{"access_token": "tok-b", "source_type": "web"},
	}, now)

	result, err := repo.Bind(context.Background(), AccountGroupBind{
		AccessTokens: []string{"tok-a", "tok-missing"},
		GroupID:      "sales",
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
	if result.Generation != 1 || result.CurrentGeneration != 1 || result.PreviousGeneration != 0 {
		t.Fatalf("generation = %d/%d/%d", result.Generation, result.CurrentGeneration, result.PreviousGeneration)
	}
	if repo.Generation() != 1 {
		t.Fatalf("repo generation = %d", repo.Generation())
	}
	// accounts.json 落盘 group_id。
	raw, _ := os.ReadFile(filepath.Join(dir, "accounts.json"))
	if !strings.Contains(string(raw), `"group_id": "sales"`) {
		t.Fatalf("accounts.json = %s", raw)
	}
	// Pool 原地 reconcile：appliedGeneration 推进且 group_id 同步进 snapshot Fields。
	if pool.AppliedGeneration() != 1 {
		t.Fatalf("pool applied generation = %d", pool.AppliedGeneration())
	}
	found := false
	for _, snap := range pool.repo.List() {
		if snap.AccessToken == "tok-a" {
			if asString(snap.Fields["group_id"]) != "sales" {
				t.Fatalf("pool group_id not synced: %+v", snap.Fields)
			}
			found = true
		}
	}
	if !found {
		t.Fatal("tok-a missing after bind reconcile")
	}
}

func TestAccountGroupBindUnbindAndPoolClear(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	repo, _, _, pool, _ := newGroupRepo(t, `{"auth-key":"k","account_groups":[{"id":"sales","name":"Sales","proxy":"","enabled":true,"notes":""}]}`, []map[string]any{
		{"access_token": "tok-a", "source_type": "web"},
	}, now)

	if _, err := repo.Bind(context.Background(), AccountGroupBind{AccessTokens: []string{"tok-a"}, GroupID: "sales"}, WriteMeta{}, Actor{ID: "admin"}); err != nil {
		t.Fatal(err)
	}
	result, err := repo.Bind(context.Background(), AccountGroupBind{AccessTokens: []string{"tok-a"}, GroupID: ""}, WriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Updated != 1 {
		t.Fatalf("updated = %d", result.Updated)
	}
	if result.Generation != 2 {
		t.Fatalf("generation = %d", result.Generation)
	}
	for _, snap := range pool.repo.List() {
		if snap.AccessToken == "tok-a" && asString(snap.Fields["group_id"]) != "" {
			t.Fatalf("pool group_id must be cleared: %+v", snap.Fields)
		}
	}
}

// TestAccountGroupIdemRecordNeverStoresCredentialsAndReplayRebuildsItems：idempotency
// record 只保存脱敏/标量字段，绝不缓存 Items/raw access_token/refresh_token；幂等重放
// 时 admin items 从当前 accounts.json 严格重建（access_token 可见、refresh_token 脱敏）。
// TestAccountGroupBindReconcileFailureMarksCommittedButDegraded：durable 提交成功后
// pool reconcile 失败 → 200 结果必须标记 committed-but-degraded（degraded=true），
// 且 pool fail-closed（禁止继续用旧快照选择账号）。
func TestAccountGroupBindReconcileFailureMarksCommittedButDegraded(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	repo, _, _, pool, _ := newGroupRepo(t, `{"auth-key":"k","account_groups":[{"id":"sales","name":"Sales","proxy":"","enabled":true,"notes":""}]}`, []map[string]any{
		{"access_token": "tok-a", "source_type": "web"},
	}, now)
	// 强制 pool reconcile 失败：stale generation（新提交 generation=1 < applied=99）。
	pool.appliedGeneration = 99

	result, err := repo.Bind(context.Background(), AccountGroupBind{AccessTokens: []string{"tok-a"}, GroupID: "sales"}, WriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("commit must succeed even when reconcile fails: %v", err)
	}
	if !result.Degraded {
		t.Fatalf("result must be committed-but-degraded: %#v", result)
	}
	if result.Generation != 1 || result.CurrentGeneration != 1 {
		t.Fatalf("generation = %#v", result)
	}
	// accounts.json 已 durable 提交（group_id=sales）。
	raw, _ := os.ReadFile(filepath.Join(repo.accountsPath))
	if !strings.Contains(string(raw), `"group_id": "sales"`) {
		t.Fatalf("accounts.json must be committed: %s", raw)
	}
	// pool 已 fail-closed。
	if pool.UnavailableErr() == nil {
		t.Fatal("pool must be marked unavailable after reconcile failure")
	}
}

func TestAccountGroupIdemRecordNeverStoresCredentialsAndReplayRebuildsItems(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	repo, _, _, _, _ := newGroupRepo(t, `{"auth-key":"k","account_groups":[{"id":"sales","name":"Sales","proxy":"","enabled":true,"notes":""}]}`, []map[string]any{
		{"access_token": "tok-a", "source_type": "web", "refresh_token": "refresh-secret"},
	}, now)

	meta := WriteMeta{IdempotencyKey: "bind-secure"}
	if _, err := repo.Bind(context.Background(), AccountGroupBind{AccessTokens: []string{"tok-a"}, GroupID: "sales"}, meta, Actor{ID: "admin"}); err != nil {
		t.Fatal(err)
	}
	rec, ok := repo.idem["bind-secure"]
	if !ok {
		t.Fatal("idempotency record missing")
	}
	// 序列化整条 record：绝不能包含任何原始凭据。
	encoded, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"tok-a", "refresh-secret", "refresh_token"} {
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("idempotency record leaked credential field %q: %s", secret, encoded)
		}
	}
	// 幂等重放：从当前 accounts.json 重建 admin items。
	second, err := repo.Bind(context.Background(), AccountGroupBind{AccessTokens: []string{"tok-a"}, GroupID: "sales"}, meta, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if !second.Idempotent || second.Generation != 1 || second.CurrentGeneration != 1 {
		t.Fatalf("replay = %#v", second)
	}
	if len(second.Items) != 1 {
		t.Fatalf("replay items = %#v", second.Items)
	}
	item := second.Items[0]
	if asString(item["access_token"]) != "tok-a" || asString(item["refresh_token"]) != "refresh-secret" {
		t.Fatalf("replay admin items must expose access_token and refresh_token: %#v", item)
	}
	if generic := storage.ProjectRecord(item); asString(generic["refresh_token"]) != "[REDACTED]" {
		t.Fatalf("generic ProjectRecord must still redact refresh_token: %#v", generic)
	}
}

func TestAccountGroupBindGenerationAndIdempotency(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	repo, _, _, _, _ := newGroupRepo(t, `{"auth-key":"k","account_groups":[{"id":"sales","name":"Sales","proxy":"","enabled":true,"notes":""}]}`, []map[string]any{
		{"access_token": "tok-a", "source_type": "web"},
	}, now)

	// generation conflict。
	gen := uint64(99)
	_, err := repo.Bind(context.Background(), AccountGroupBind{AccessTokens: []string{"tok-a"}, GroupID: "sales"}, WriteMeta{ExpectedGeneration: &gen}, Actor{ID: "admin"})
	var conflict *GenerationConflictError
	if !errors.As(err, &conflict) {
		t.Fatalf("expected GenerationConflictError, got %v", err)
	}
	if conflict.Expected != 99 || conflict.Current != 0 {
		t.Fatalf("conflict = %#v", conflict)
	}

	// idempotent replay。
	meta := WriteMeta{IdempotencyKey: "bind-1"}
	first, err := repo.Bind(context.Background(), AccountGroupBind{AccessTokens: []string{"tok-a"}, GroupID: "sales"}, meta, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if first.Idempotent || first.Generation != 1 {
		t.Fatalf("first = %#v", first)
	}
	second, err := repo.Bind(context.Background(), AccountGroupBind{AccessTokens: []string{"tok-a"}, GroupID: "sales"}, meta, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if !second.Idempotent || second.Generation != 1 || second.CurrentGeneration != 1 {
		t.Fatalf("replay = %#v", second)
	}

	// 同 key 不同请求 → 冲突。
	_, err = repo.Bind(context.Background(), AccountGroupBind{AccessTokens: []string{"tok-b"}, GroupID: "sales"}, meta, Actor{ID: "admin"})
	var idem *IdempotencyConflictError
	if !errors.As(err, &idem) {
		t.Fatalf("expected IdempotencyConflictError, got %v", err)
	}
}

func TestAccountGroupTxnMarkerFailsClosedAfterRestart(t *testing.T) {
	dir := t.TempDir()
	accountsPath := filepath.Join(dir, "accounts.json")
	if err := os.WriteFile(accountsPath, []byte(`[]`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeAccountGroupsTxnMarker(accountsPath, "sales"); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadFromMap(map[string]any{"auth-key": "k"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	domain := NewAccountsDomain(cfg, nil, accountsPath, nil, nil)
	if domain.unavailableErr == nil {
		t.Fatal("restart must detect an unfinished account-groups transaction")
	}
	if !strings.Contains(domain.unavailableErr.Error(), "requires reconciliation") {
		t.Fatalf("unexpected marker error: %v", domain.unavailableErr)
	}
	if _, err := FromAccountDomain(domain).Bind(context.Background(), AccountGroupBind{
		AccessTokens: []string{"tok-a"}, GroupID: "",
	}, WriteMeta{}, Actor{ID: "admin"}); err == nil {
		t.Fatal("domain with unfinished transaction must remain fail-closed")
	}
}
func TestAccountGroupDeleteUnbindsAccountsRemovesGroupAndReconcilesPool(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	repo, _, registry, pool, dir := newGroupRepo(t, `{"auth-key":"k","account_groups":[{"id":"sales","name":"Sales","proxy":"","enabled":true,"notes":""}]}`, []map[string]any{
		{"access_token": "tok-a", "source_type": "web", "group_id": "sales"},
	}, now)

	if _, ok := registry.AccountGroup("sales"); !ok {
		t.Fatalf("registry must have sales before delete")
	}
	result, err := repo.Delete(context.Background(), "sales", WriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Deleted != "sales" || result.Generation != 1 {
		t.Fatalf("result = %#v", result)
	}
	if len(result.Groups) != 0 {
		t.Fatalf("result groups = %#v", result.Groups)
	}
	// accounts.json 解绑。
	raw, _ := os.ReadFile(filepath.Join(dir, "accounts.json"))
	if strings.Contains(string(raw), `"group_id": "sales"`) {
		t.Fatalf("accounts.json still bound: %s", raw)
	}
	// config.json group 删除。
	cfgRaw, _ := os.ReadFile(filepath.Join(dir, "config.json"))
	if strings.Contains(string(cfgRaw), `"id":"sales"`) {
		t.Fatalf("config.json still has group: %s", cfgRaw)
	}
	// Proxy registry 原地刷新（同一 pointer）。
	if _, ok := registry.AccountGroup("sales"); ok {
		t.Fatal("registry must drop sales after delete")
	}
	// Pool reconcile：group_id 清除。
	if pool.AppliedGeneration() != 1 {
		t.Fatalf("pool applied generation = %d", pool.AppliedGeneration())
	}
	for _, snap := range pool.repo.List() {
		if snap.AccessToken == "tok-a" && asString(snap.Fields["group_id"]) != "" {
			t.Fatalf("pool group_id not cleared: %+v", snap.Fields)
		}
	}
}

func TestAccountGroupDeleteRestoresAccountsWhenConfigWriteFails(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	// pathless config store：AccountGroups() 可读 raw，但 DeleteAccountGroup 因无路径必失败。
	cfgStore, err := config.LoadFromMap(map[string]any{
		"auth-key": "k",
		"account_groups": []any{
			map[string]any{"id": "sales", "name": "Sales", "proxy": "", "enabled": true, "notes": ""},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writer := storage.NewJSONWriter(storage.JSONOptions{DataDir: dir})
	accountsPath, _, _ := writer.Paths()
	if err := writer.SaveAccounts(context.Background(), []map[string]any{
		{"access_token": "tok-a", "source_type": "web", "group_id": "sales"},
	}); err != nil {
		t.Fatal(err)
	}
	pool := NewPool(NewMemoryRepository(), PoolConfig{Now: func() time.Time { return now }})
	repo := NewAccountGroupRepository(cfgStore, writer, accountsPath, proxy.NewGroupRegistry(), pool)

	_, err = repo.Delete(context.Background(), "sales", WriteMeta{}, Actor{ID: "admin"})
	if err == nil {
		t.Fatal("delete must fail when config write fails")
	}
	// generation 不推进。
	if repo.Generation() != 0 {
		t.Fatalf("generation must not advance on failed delete: %d", repo.Generation())
	}
	// accounts.json 补偿恢复到写前快照（group_id 回到 sales）。
	raw, _ := os.ReadFile(filepath.Join(dir, "accounts.json"))
	if !strings.Contains(string(raw), `"group_id": "sales"`) {
		t.Fatalf("accounts.json not restored: %s", raw)
	}
	if repo.unavailableErr != nil {
		t.Fatalf("restore succeeded, repository must not be unavailable: %v", repo.unavailableErr)
	}
}

func TestAccountGroupRestoreFailureClosesDomain(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	cfgStore, err := config.LoadFromMap(map[string]any{"auth-key": "k"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writer := storage.NewJSONWriter(storage.JSONOptions{DataDir: dir})
	accountsPath, _, _ := writer.Paths()
	if err := writer.SaveAccounts(context.Background(), []map[string]any{
		{"access_token": "tok-a", "source_type": "web"},
	}); err != nil {
		t.Fatal(err)
	}
	pool := NewPool(NewMemoryRepository(), PoolConfig{Now: func() time.Time { return now }})
	repo := NewAccountGroupRepository(cfgStore, writer, accountsPath, proxy.NewGroupRegistry(), pool)
	// 目标路径是目录：restore 的原子写/替换失败（replaceFile 明确拒绝用文件覆盖目录）。
	if err := os.Remove(accountsPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(accountsPath, 0o755); err != nil {
		t.Fatal(err)
	}

	prev := []map[string]any{{"access_token": "tok-a", "source_type": "web"}}
	if err := repo.restoreAccountsLocked(accountsPath, prev, true); err == nil {
		t.Fatal("restore must fail when target is a directory")
	}
	if repo.unavailableErr == nil {
		t.Fatal("repository must be marked unavailable after restore failure")
	}
	// fail-closed：后续写全部被拒。
	var unavailable *UnavailableError
	_, err = repo.Bind(context.Background(), AccountGroupBind{AccessTokens: []string{"tok-a"}, GroupID: ""}, WriteMeta{}, Actor{ID: "admin"})
	if !errors.As(err, &unavailable) {
		t.Fatalf("post-fail write must be unavailable, got %v", err)
	}
}

func TestAccountGroupBindReloadsFreshAccountsOnEachWrite(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	repo, _, _, _, _ := newGroupRepo(t, `{"auth-key":"k","account_groups":[{"id":"sales","name":"Sales","proxy":"","enabled":true,"notes":""}]}`, []map[string]any{
		{"access_token": "tok-a", "source_type": "web"},
	}, now)

	// 外部在两次写之间给 accounts.json 增加一个账号：写前必须 reload，不能基于陈旧内存。
	items, _, err := readAccountsSnapshot(repo.accountsPath)
	if err != nil {
		t.Fatal(err)
	}
	items = append(items, map[string]any{"access_token": "tok-ext", "source_type": "web"})
	if err := repo.writer.SaveAccounts(context.Background(), items); err != nil {
		t.Fatal(err)
	}
	result, err := repo.Bind(context.Background(), AccountGroupBind{AccessTokens: []string{"tok-ext"}, GroupID: "sales"}, WriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Updated != 1 {
		t.Fatalf("updated = %d, tok-ext must be visible from fresh reload: %#v", result.Updated, result)
	}
}

// TestAccountGroupUpsertFailsClosedWhenUnavailable：仓库恢复失败持久标记 unavailable 后，
// 即使只写 config.json 的 upsert 也必须 fail-closed（Accounts 域整体禁止陈旧内存写入）。
func TestAccountGroupUpsertFailsClosedWhenUnavailable(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	repo, _, _, _, _ := newGroupRepo(t, `{"auth-key":"k"}`, nil, now)
	repo.unavailableErr = errors.New("simulated restore failure")

	_, err := repo.Upsert(context.Background(), AccountGroupUpsert{ID: "g", Name: "G"}, WriteMeta{}, Actor{ID: "admin"})
	var unavailable *UnavailableError
	if !errors.As(err, &unavailable) {
		t.Fatalf("upsert must fail-closed when repository unavailable, got %v", err)
	}
	if repo.Generation() != 0 {
		t.Fatalf("generation must not advance: %d", repo.Generation())
	}
}

// TestAccountGroupFinishLockedCompletesSideEffectsOnCancelledCtx：durable 提交已成功后，
// 即使请求 context 在提交后被取消，post-commit side effect（generation 推进 /
// idempotency 记录 / registry 刷新 / pool reconcile）也必须完成，不能半途放弃。
func TestAccountGroupFinishLockedCompletesSideEffectsOnCancelledCtx(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	repo, _, registry, pool, _ := newGroupRepo(t, `{"auth-key":"k"}`, []map[string]any{
		{"access_token": "tok-a", "source_type": "web", "group_id": "sales"},
	}, now)

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // 模拟请求在提交后被取消
	readback, _, err := readAccountsSnapshot(repo.accountsPath)
	if err != nil {
		t.Fatal(err)
	}
	result := AccountGroupResult{Groups: []map[string]any{}}
	_, err = repo.finishLocked(ctx, 0, "bind_accounts", "sales", "fp", "k1", "admin", result, false, true, readback)
	if err != nil {
		t.Fatalf("finishLocked must not abandon post-commit side effects: %v", err)
	}
	if repo.Generation() != 1 {
		t.Fatalf("generation must advance after commit: %d", repo.Generation())
	}
	if _, ok := repo.idem["k1"]; !ok {
		t.Fatal("idempotency record must be written after commit")
	}
	if pool.AppliedGeneration() != 1 {
		t.Fatalf("pool must reconcile after commit: %d", pool.AppliedGeneration())
	}
	if _, ok := registry.AccountGroup("sales"); ok {
		t.Fatalf("registry refresh after commit must run")
	}
}
