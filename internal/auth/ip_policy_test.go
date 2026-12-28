package auth

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"sync"
	"testing"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/storage"
)

func TestValidateAndNormalizeIPListRules(t *testing.T) {
	t.Parallel()

	// 1. 合法 IPv4 / IPv6 / CIDR / IPv4-mapped IPv6 归一化与去重
	normRule, err := NormalizeIPListRule(IPListRule{
		Allow: []string{"192.168.1.10", "10.0.0.5/8", "2001:0db8::0001", "2001:db8:abcd::5/48", "::ffff:203.0.113.5", "203.0.113.5"},
		Deny:  []string{"203.0.113.1/24", "::ffff:198.51.100.7/120"},
	})
	if err != nil {
		t.Fatalf("NormalizeIPListRule valid failed: %v", err)
	}
	wantAllow := []string{"192.168.1.10", "10.0.0.0/8", "2001:db8::1", "2001:db8:abcd::/48", "203.0.113.5"}
	wantDeny := []string{"203.0.113.0/24", "198.51.100.0/24"}
	if !reflect.DeepEqual(normRule.Allow, wantAllow) {
		t.Fatalf("normalized Allow = %#v, want %#v", normRule.Allow, wantAllow)
	}
	if !reflect.DeepEqual(normRule.Deny, wantDeny) {
		t.Fatalf("normalized Deny = %#v, want %#v", normRule.Deny, wantDeny)
	}
	if err := ValidateIPListRule(normRule); err != nil {
		t.Fatalf("ValidateIPListRule normalized failed: %v", err)
	}
	if err := ValidateIPListEntries([]string{"10.0.0.0/8", "fd00::/8"}); err != nil {
		t.Fatalf("ValidateIPListEntries valid failed: %v", err)
	}

	// 2. 非法条目一律返回 *KeyValidationError（同时匹配 *ValidationError）
	badEntries := []string{
		"",
		"not-an-ip",
		"999.1.1.1",
		"10.0.0.1/33",
		"2001:db8::/129",
		"::ffff:198.51.100.0/95",
		"http://1.2.3.4",
		" 192.168.1.1",
		"192.168.1.1 ",
		"10.0.0.0/8\n",
		"\t2001:db8::1",
		"fe80::1%eth0",
		"fe80::/64%eth0",
		"fe80::1%eth0/64",
	}
	for _, bad := range badEntries {
		var keyValErr *KeyValidationError
		if err := ValidateIPListEntries([]string{bad}); !errors.As(err, &keyValErr) {
			t.Fatalf("ValidateIPListEntries(%q) expected *KeyValidationError, got %T: %v", bad, err, err)
		}
		if err := ValidateIPListRule(IPListRule{Allow: []string{bad}}); !errors.As(err, &keyValErr) {
			t.Fatalf("ValidateIPListRule(Allow=%q) expected *KeyValidationError, got %T: %v", bad, err, err)
		}
		if err := ValidateIPListRule(IPListRule{Deny: []string{bad}}); !errors.As(err, &keyValErr) {
			t.Fatalf("ValidateIPListRule(Deny=%q) expected *KeyValidationError, got %T: %v", bad, err, err)
		}
	}
}

func TestSQLIPPolicyStore_GlobalPolicyCRUDClearCASAndRestart(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "global-policy.db")
	instanceID := "jm_global_policy_01"
	u64 := func(v uint64) *uint64 { return &v }

	store1, err := storage.OpenSQL(context.Background(), storage.SQLOpenOptions{
		Backend:    storage.BackendSQLite,
		SQLitePath: dbPath,
		Mode:       storage.OpenModeInitializeFresh,
		InstanceID: instanceID,
		AppVersion: "test-p3",
	})
	if err != nil {
		t.Fatalf("OpenSQL #1: %v", err)
	}
	policy1 := NewSQLIPPolicyStore(store1, SQLIPPolicyOptions{})

	// 1. 初始为空策略，gen=0
	got, gen, err := policy1.GetGlobalPolicy(context.Background())
	if err != nil || gen != 0 || !got.IsEmpty() {
		t.Fatalf("initial GetGlobalPolicy = (%+v, %d, %v)", got, gen, err)
	}
	snap0, err := policy1.SnapshotForKey(context.Background(), "any-key")
	if err != nil || !snap0.IsEmpty() {
		t.Fatalf("initial SnapshotForKey = (%+v, %v)", snap0, err)
	}

	// 2. CAS 预期不匹配拒绝写入
	_, _, casErr := policy1.SaveGlobalPolicy(context.Background(), IPListRule{Allow: []string{"10.0.0.0/8"}}, u64(2))
	var conflict *GenerationConflictError
	if !errors.As(casErr, &conflict) || conflict.Expected != 2 || conflict.Current != 0 {
		t.Fatalf("expected GenerationConflictError(2 vs 0), got %T: %v", casErr, casErr)
	}

	// 3. 合法写入并归一化
	vBefore := policy1.CacheVersion()
	saved, gen, err := policy1.SaveGlobalPolicy(context.Background(), IPListRule{
		Allow: []string{"::ffff:198.51.100.1/120", "2001:0db8::0001"},
		Deny:  []string{"::ffff:198.51.100.99"},
	}, u64(0))
	if err != nil || gen != 1 {
		t.Fatalf("SaveGlobalPolicy = (%+v, %d, %v)", saved, gen, err)
	}
	wantAllow := []string{"198.51.100.0/24", "2001:db8::1"}
	wantDeny := []string{"198.51.100.99"}
	if !reflect.DeepEqual(saved.Allow, wantAllow) || !reflect.DeepEqual(saved.Deny, wantDeny) {
		t.Fatalf("saved rule = %+v", saved)
	}
	if policy1.CacheVersion() <= vBefore {
		t.Fatalf("expected CacheVersion to increase after save")
	}

	// 4. 非法规则（非法 CIDR / IPv6 zone / 前后空白）必须拒绝且完整保留原有策略与 generation
	for _, badRule := range []IPListRule{
		{Allow: []string{"192.168.1.0/33"}},
		{Deny: []string{"fe80::1%eth0"}},
		{Allow: []string{" 10.0.0.1"}},
		{Deny: []string{""}},
	} {
		var valErr *KeyValidationError
		if _, _, err := policy1.SaveGlobalPolicy(context.Background(), badRule, u64(1)); !errors.As(err, &valErr) {
			t.Fatalf("invalid global rule %+v expected *KeyValidationError, got %T: %v", badRule, err, err)
		}
	}
	afterBad, genAfterBad, err := policy1.GetGlobalPolicy(context.Background())
	if err != nil || genAfterBad != 1 || !reflect.DeepEqual(afterBad.Allow, wantAllow) || !reflect.DeepEqual(afterBad.Deny, wantDeny) {
		t.Fatalf("invalid save corrupted prior global policy: rule=%+v gen=%d err=%v", afterBad, genAfterBad, err)
	}
	snapAfterBad, err := policy1.SnapshotForKey(context.Background(), "any-key")
	if err != nil || !reflect.DeepEqual(snapAfterBad.Global.Allow, wantAllow) || !reflect.DeepEqual(snapAfterBad.Global.Deny, wantDeny) {
		t.Fatalf("invalid save corrupted cache snapshot: %+v err=%v", snapAfterBad, err)
	}

	// 5. 关闭并重启实例：持久化全局策略与 generation 完整保留
	if err := store1.Close(); err != nil {
		t.Fatalf("Close #1: %v", err)
	}
	store2 := openTestAuthSQLStore(t, dbPath, storage.OpenModeOpenExisting, instanceID)
	policy2 := NewSQLIPPolicyStore(store2, SQLIPPolicyOptions{})

	reloaded, gen2, err := policy2.GetGlobalPolicy(context.Background())
	if err != nil || gen2 != 1 || !reflect.DeepEqual(reloaded.Allow, wantAllow) || !reflect.DeepEqual(reloaded.Deny, wantDeny) {
		t.Fatalf("restarted GetGlobalPolicy = (%+v, %d, %v)", reloaded, gen2, err)
	}
	snapRestart, err := policy2.SnapshotForKey(context.Background(), "any-key")
	if err != nil || !reflect.DeepEqual(snapRestart.Global.Allow, wantAllow) || !reflect.DeepEqual(snapRestart.Global.Deny, wantDeny) {
		t.Fatalf("restarted SnapshotForKey = (%+v, %v)", snapRestart, err)
	}

	// 6. 使用空切片清空全局策略
	cleared, gen3, err := policy2.SaveGlobalPolicy(context.Background(), IPListRule{Allow: []string{}, Deny: []string{}}, u64(1))
	if err != nil || gen3 != 2 || !cleared.IsEmpty() {
		t.Fatalf("clear global policy = (%+v, %d, %v)", cleared, gen3, err)
	}
	snapCleared, err := policy2.SnapshotForKey(context.Background(), "any-key")
	if err != nil || !snapCleared.Global.IsEmpty() {
		t.Fatalf("cleared SnapshotForKey = (%+v, %v)", snapCleared, err)
	}
}

func TestSQLIPPolicyStore_TrustedProxiesCRUDClearCallbackAndRestart(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "trusted-proxies.db")
	instanceID := "jm_trusted_proxies_01"
	u64 := func(v uint64) *uint64 { return &v }

	store1, err := storage.OpenSQL(context.Background(), storage.SQLOpenOptions{
		Backend:    storage.BackendSQLite,
		SQLitePath: dbPath,
		Mode:       storage.OpenModeInitializeFresh,
		InstanceID: instanceID,
		AppVersion: "test-p3",
	})
	if err != nil {
		t.Fatalf("OpenSQL #1: %v", err)
	}

	var (
		cbMu      sync.Mutex
		cbHistory [][]string
	)
	policy1 := NewSQLIPPolicyStore(store1, SQLIPPolicyOptions{
		OnTrustedProxiesChange: func(proxies []string) {
			cbMu.Lock()
			cbHistory = append(cbHistory, cloneNonNilStringSlice(proxies))
			cbMu.Unlock()
		},
	})

	// 初始空列表，gen=0
	initProxies, gen, err := policy1.GetTrustedProxies(context.Background())
	if err != nil || gen != 0 || len(initProxies) != 0 {
		t.Fatalf("initial GetTrustedProxies = (%#v, %d, %v)", initProxies, gen, err)
	}
	cbMu.Lock()
	cbHistory = nil // 重置初始加载回调记录
	cbMu.Unlock()

	// 保存合法可信代理列表（含归一化与去重）
	saved, gen, err := policy1.SaveTrustedProxies(context.Background(), []string{
		"10.0.0.5/8",
		"::ffff:127.0.0.1",
		"127.0.0.1",
		"fd00::1/8",
	}, u64(0))
	if err != nil || gen != 1 {
		t.Fatalf("SaveTrustedProxies = (%#v, %d, %v)", saved, gen, err)
	}
	wantProxies := []string{"10.0.0.0/8", "127.0.0.1", "fd00::/8"}
	if !reflect.DeepEqual(saved, wantProxies) {
		t.Fatalf("saved trusted proxies = %#v, want %#v", saved, wantProxies)
	}
	cbMu.Lock()
	if len(cbHistory) != 1 || !reflect.DeepEqual(cbHistory[0], wantProxies) {
		t.Fatalf("callback history after save = %#v, want [%#v]", cbHistory, wantProxies)
	}
	cbMu.Unlock()

	// 非法代理条目必须返回 *KeyValidationError，既不覆盖旧值也不触发回调
	for _, bad := range []string{"bad-proxy", "fe80::1%eth0", " 10.0.0.1", "10.0.0.1/33"} {
		var valErr *KeyValidationError
		if _, _, err := policy1.SaveTrustedProxies(context.Background(), []string{bad}, u64(1)); !errors.As(err, &valErr) {
			t.Fatalf("invalid trusted proxy %q expected *KeyValidationError, got %T: %v", bad, err, err)
		}
	}
	cbMu.Lock()
	if len(cbHistory) != 1 {
		t.Fatalf("invalid SaveTrustedProxies triggered callback unexpectedly: %#v", cbHistory)
	}
	cbMu.Unlock()

	// CAS 冲突拒绝
	var conflict *GenerationConflictError
	if _, _, err := policy1.SaveTrustedProxies(context.Background(), []string{"127.0.0.1"}, u64(0)); !errors.As(err, &conflict) {
		t.Fatalf("stale trusted proxies expected *GenerationConflictError, got %T: %v", err, err)
	}

	// 重启后持久化生效，且新实例初始化即触发回调与缓存加载
	if err := store1.Close(); err != nil {
		t.Fatalf("Close #1: %v", err)
	}
	store2 := openTestAuthSQLStore(t, dbPath, storage.OpenModeOpenExisting, instanceID)
	var restartedCB []string
	policy2 := NewSQLIPPolicyStore(store2, SQLIPPolicyOptions{
		OnTrustedProxiesChange: func(proxies []string) {
			restartedCB = cloneNonNilStringSlice(proxies)
		},
	})
	if !reflect.DeepEqual(restartedCB, wantProxies) {
		t.Fatalf("restarted callback = %#v, want %#v", restartedCB, wantProxies)
	}
	cached, err := policy2.CachedTrustedProxies()
	if err != nil || !reflect.DeepEqual(cached, wantProxies) {
		t.Fatalf("restarted CachedTrustedProxies = (%#v, %v)", cached, err)
	}

	// 清空可信代理
	cleared, gen2, err := policy2.SaveTrustedProxies(context.Background(), []string{}, u64(1))
	if err != nil || gen2 != 2 || len(cleared) != 0 {
		t.Fatalf("clear trusted proxies = (%#v, %d, %v)", cleared, gen2, err)
	}
	if !reflect.DeepEqual(restartedCB, []string{}) {
		t.Fatalf("clear callback = %#v, want []", restartedCB)
	}
}

func TestSQLIPPolicyStore_CorruptDBFailClosed(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		setup func(t *testing.T, store *storage.SQLStore, keyID string)
	}{
		{
			name: "corrupt_global_malformed_json",
			setup: func(t *testing.T, store *storage.SQLStore, _ string) {
				if err := store.DB().Exec("UPDATE jm_system_policies SET payload_json = ? WHERE policy_key = ?", "{bad-json", SystemPolicyKeyIPAccessGlobal).Error; err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "corrupt_global_null_json",
			setup: func(t *testing.T, store *storage.SQLStore, _ string) {
				if err := store.DB().Exec("UPDATE jm_system_policies SET payload_json = ? WHERE policy_key = ?", "null", SystemPolicyKeyIPAccessGlobal).Error; err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "corrupt_global_invalid_cidr",
			setup: func(t *testing.T, store *storage.SQLStore, _ string) {
				if err := store.DB().Exec("UPDATE jm_system_policies SET payload_json = ? WHERE policy_key = ?", `{"allow":["10.0.0.1/33"],"deny":[]}`, SystemPolicyKeyIPAccessGlobal).Error; err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "corrupt_global_ipv6_zone",
			setup: func(t *testing.T, store *storage.SQLStore, _ string) {
				if err := store.DB().Exec("UPDATE jm_system_policies SET payload_json = ? WHERE policy_key = ?", `{"allow":[],"deny":["fe80::1%eth0"]}`, SystemPolicyKeyIPAccessGlobal).Error; err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "corrupt_trusted_proxies_json",
			setup: func(t *testing.T, store *storage.SQLStore, _ string) {
				if err := store.DB().Exec("UPDATE jm_system_policies SET payload_json = ? WHERE policy_key = ?", `["not-an-ip"]`, SystemPolicyKeyTrustedProxies).Error; err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "corrupt_key_ip_allow_json",
			setup: func(t *testing.T, store *storage.SQLStore, keyID string) {
				if err := store.DB().Exec("UPDATE jm_auth_keys SET ip_allow_json = ? WHERE key_id = ?", "{broken", keyID).Error; err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "corrupt_key_ip_deny_null",
			setup: func(t *testing.T, store *storage.SQLStore, keyID string) {
				if err := store.DB().Exec("UPDATE jm_auth_keys SET ip_deny_json = ? WHERE key_id = ?", "null", keyID).Error; err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "corrupt_key_ip_deny_invalid_ip",
			setup: func(t *testing.T, store *storage.SQLStore, keyID string) {
				if err := store.DB().Exec("UPDATE jm_auth_keys SET ip_deny_json = ? WHERE key_id = ?", `["999.1.1.1"]`, keyID).Error; err != nil {
					t.Fatal(err)
				}
			},
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store, _, _ := newFreshTestAuthSQLStore(t)
			policy := NewSQLIPPolicyStore(store, SQLIPPolicyOptions{})
			keyRepo := NewSQLKeyRepository(SQLKeyRepositoryOptions{
				Store:    store,
				Registry: channels.Default(),
			})

			if _, _, err := policy.SaveGlobalPolicy(context.Background(), IPListRule{Allow: []string{"10.0.0.0/8"}}, nil); err != nil {
				t.Fatal(err)
			}
			if _, _, err := policy.SaveTrustedProxies(context.Background(), []string{"127.0.0.1"}, nil); err != nil {
				t.Fatal(err)
			}
			created, err := keyRepo.Create(context.Background(), APIKeyCreate{
				Name:    "Client",
				IPAllow: []string{"198.51.100.10"},
			}, DomainWriteMeta{}, Actor{ID: "admin"})
			if err != nil {
				t.Fatal(err)
			}
			keyID := created.Item["id"].(string)

			// 注入损坏数据
			tc.setup(t, store, keyID)

			// Reload 必须失败并进入 fail-closed，SnapshotForKey 绝不可回退为空快照放行！
			if err := policy.Reload(context.Background()); err == nil {
				t.Fatalf("Reload expected error for %s", tc.name)
			}
			if _, err := policy.SnapshotForKey(context.Background(), keyID); err == nil {
				t.Fatalf("SnapshotForKey must fail closed for %s", tc.name)
			}
			if _, err := policy.CachedTrustedProxies(); err == nil {
				t.Fatalf("CachedTrustedProxies must fail closed for %s", tc.name)
			}

			// 全新构造实例（模拟重启加载损坏库）也必须 fail-closed！
			fresh := NewSQLIPPolicyStore(store, SQLIPPolicyOptions{})
			if _, err := fresh.SnapshotForKey(context.Background(), keyID); err == nil {
				t.Fatalf("fresh store SnapshotForKey must fail closed for %s", tc.name)
			}
		})
	}
}

func TestSQLIPPolicyStore_ConsistentRefreshOnKeyLifecycle(t *testing.T) {
	t.Parallel()
	store, _, _ := newFreshTestAuthSQLStore(t)

	policy := NewSQLIPPolicyStore(store, SQLIPPolicyOptions{})
	keyRepo := NewSQLKeyRepository(SQLKeyRepositoryOptions{
		Store:    store,
		Registry: channels.Default(),
		OnPolicyChange: func() {
			_ = policy.Reload(context.Background())
		},
	})

	// 1. 设置全局策略 + 创建带单密钥 IP 规则的应用密钥 → SnapshotForKey 同时返回一致双层规则
	if _, _, err := policy.SaveGlobalPolicy(context.Background(), IPListRule{
		Allow: []string{"198.51.100.0/24"},
		Deny:  []string{"198.51.100.99"},
	}, nil); err != nil {
		t.Fatalf("SaveGlobalPolicy: %v", err)
	}
	created, err := keyRepo.Create(context.Background(), APIKeyCreate{
		Name:    "ACL Client",
		IPAllow: []string{"198.51.100.10", "198.51.100.11"},
		IPDeny:  []string{"198.51.100.11"},
	}, DomainWriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("Create key: %v", err)
	}
	keyID := created.Item["id"].(string)

	snap1, err := policy.SnapshotForKey(context.Background(), keyID)
	if err != nil {
		t.Fatalf("SnapshotForKey after Create: %v", err)
	}
	if !reflect.DeepEqual(snap1.Global.Allow, []string{"198.51.100.0/24"}) ||
		!reflect.DeepEqual(snap1.Global.Deny, []string{"198.51.100.99"}) ||
		!reflect.DeepEqual(snap1.Key.Allow, []string{"198.51.100.10", "198.51.100.11"}) ||
		!reflect.DeepEqual(snap1.Key.Deny, []string{"198.51.100.11"}) {
		t.Fatalf("unexpected snap1: %+v", snap1)
	}

	// 验证调用方篡改返回切片绝不污染内部快照缓存
	snap1.Global.Allow[0] = "0.0.0.0/0"
	snap1.Key.Allow[0] = "0.0.0.0/0"
	snapCheck, err := policy.SnapshotForKey(context.Background(), keyID)
	if err != nil || snapCheck.Global.Allow[0] != "198.51.100.0/24" || snapCheck.Key.Allow[0] != "198.51.100.10" {
		t.Fatalf("caller slice mutation polluted atomic policy cache: %+v err=%v", snapCheck, err)
	}

	// 2. Update 修改单密钥规则（自动触发 OnPolicyChange 刷新策略缓存）
	if _, err := keyRepo.Update(context.Background(), keyID, APIKeyPatch{
		Fields:  map[string]bool{"ip_allow": true},
		IPAllow: []string{"198.51.100.20"},
	}, DomainWriteMeta{}, Actor{ID: "admin"}); err != nil {
		t.Fatalf("Update key ip_allow: %v", err)
	}
	snap2, err := policy.SnapshotForKey(context.Background(), keyID)
	if err != nil {
		t.Fatalf("SnapshotForKey after Update: %v", err)
	}
	if !reflect.DeepEqual(snap2.Key.Allow, []string{"198.51.100.20"}) || !reflect.DeepEqual(snap2.Key.Deny, []string{"198.51.100.11"}) {
		t.Fatalf("SnapshotForKey not refreshed after Update: %+v", snap2)
	}

	// 3. Rotate 后密钥 IP 规则完整保留
	if _, err := keyRepo.Rotate(context.Background(), keyID, DomainWriteMeta{}, Actor{ID: "admin"}); err != nil {
		t.Fatalf("Rotate key: %v", err)
	}
	snap3, err := policy.SnapshotForKey(context.Background(), keyID)
	if err != nil {
		t.Fatalf("SnapshotForKey after Rotate: %v", err)
	}
	if !reflect.DeepEqual(snap3.Key.Allow, []string{"198.51.100.20"}) || !reflect.DeepEqual(snap3.Key.Deny, []string{"198.51.100.11"}) {
		t.Fatalf("SnapshotForKey lost key policy after Rotate: %+v", snap3)
	}

	// 4. Delete 后立即清除该密钥规则，全局规则不受影响
	if _, err := keyRepo.Delete(context.Background(), keyID, DomainWriteMeta{}, Actor{ID: "admin"}); err != nil {
		t.Fatalf("Delete key: %v", err)
	}
	snap4, err := policy.SnapshotForKey(context.Background(), keyID)
	if err != nil {
		t.Fatalf("SnapshotForKey after Delete: %v", err)
	}
	if !snap4.Key.IsEmpty() || !reflect.DeepEqual(snap4.Global.Allow, []string{"198.51.100.0/24"}) {
		t.Fatalf("SnapshotForKey after Delete mismatch: %+v", snap4)
	}

	// 5. 高并发无锁 SnapshotForKey 与策略写入并发执行，验证 -race 下零竞争
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 40; j++ {
				if _, err := policy.SnapshotForKey(context.Background(), keyID); err != nil {
					t.Errorf("concurrent SnapshotForKey: %v", err)
					return
				}
			}
		}()
	}
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, _, err := policy.SaveGlobalPolicy(context.Background(), IPListRule{Allow: []string{"10.0.0.0/8"}}, nil); err != nil {
				t.Errorf("concurrent SaveGlobalPolicy: %v", err)
			}
			if _, _, err := policy.SaveTrustedProxies(context.Background(), []string{"127.0.0.1"}, nil); err != nil {
				t.Errorf("concurrent SaveTrustedProxies: %v", err)
			}
		}()
	}
	wg.Wait()
}

// TestSQLIPPolicyStore_SavePoliciesAtomicityPartialAndCorruptRepair 回归验证 W6：
//  1. 写前全量校验：任一字段非法返回 *KeyValidationError 且零数据库/缓存/回调副作用；
//  2. 单事务原子性：全局与可信代理同批提交时若 ExpectedProxyGen 冲突，全局策略同步回滚；
//  3. 局部更新：仅更新 GlobalAllow 时保留原 GlobalDeny，反之亦然；
//  4. 损坏行自愈：全量替换（HasGlobalAllow && HasGlobalDeny）或 HasTrustedProxies 不解码旧损坏 JSON，
//     仍校验 ExpectedGen，覆盖成功后即恢复健康缓存并触发回调；局部更新遇到损坏行则失败回滚。
func TestSQLIPPolicyStore_SavePoliciesAtomicityPartialAndCorruptRepair(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _, _ := newFreshTestAuthSQLStore(t)
	u64 := func(v uint64) *uint64 { return &v }

	var (
		cbMu      sync.Mutex
		cbHistory [][]string
	)
	policy := NewSQLIPPolicyStore(store, SQLIPPolicyOptions{
		OnTrustedProxiesChange: func(proxies []string) {
			cbMu.Lock()
			cbHistory = append(cbHistory, cloneNonNilStringSlice(proxies))
			cbMu.Unlock()
		},
	})
	cbMu.Lock()
	cbHistory = nil
	cbMu.Unlock()

	// 1. 初始批量同时保存全局黑白名单与可信代理（单事务同时推进至 gen=1）。
	initRes, err := policy.SavePolicies(ctx, PolicyBatchUpdate{
		HasGlobalAllow:    true,
		GlobalAllow:       []string{"::ffff:198.51.100.1/120"},
		HasGlobalDeny:     true,
		GlobalDeny:        []string{"198.51.100.99"},
		HasTrustedProxies: true,
		TrustedProxies:    []string{"10.0.0.9/8", "127.0.0.1"},
		ExpectedGlobalGen: u64(0),
		ExpectedProxyGen:  u64(0),
	})
	if err != nil {
		t.Fatalf("initial SavePolicies failed: %v", err)
	}
	if initRes.GlobalGen != 1 || initRes.ProxyGen != 1 ||
		!reflect.DeepEqual(initRes.GlobalRule.Allow, []string{"198.51.100.0/24"}) ||
		!reflect.DeepEqual(initRes.GlobalRule.Deny, []string{"198.51.100.99"}) ||
		!reflect.DeepEqual(initRes.TrustedProxies, []string{"10.0.0.0/8", "127.0.0.1"}) {
		t.Fatalf("unexpected initial SavePolicies result: %+v", initRes)
	}
	cbMu.Lock()
	if len(cbHistory) != 1 || !reflect.DeepEqual(cbHistory[0], []string{"10.0.0.0/8", "127.0.0.1"}) {
		cbMu.Unlock()
		t.Fatalf("unexpected callback after initial SavePolicies: %#v", cbHistory)
	}
	cbMu.Unlock()

	// 2. 写前全量校验：GlobalAllow 合法但 TrustedProxies 非法 -> *KeyValidationError，零变更、零回调。
	var valErr *KeyValidationError
	if _, err := policy.SavePolicies(ctx, PolicyBatchUpdate{
		HasGlobalAllow:    true,
		GlobalAllow:       []string{"203.0.113.0/24"},
		HasTrustedProxies: true,
		TrustedProxies:    []string{"fe80::1%eth0"},
		ExpectedGlobalGen: u64(1),
		ExpectedProxyGen:  u64(1),
	}); !errors.As(err, &valErr) {
		t.Fatalf("expected *KeyValidationError on invalid TrustedProxies, got %T: %v", err, err)
	}
	gotRule, gotGlobalGen, err := policy.GetGlobalPolicy(ctx)
	if err != nil || gotGlobalGen != 1 || !reflect.DeepEqual(gotRule.Allow, []string{"198.51.100.0/24"}) {
		t.Fatalf("invalid batch mutated global policy: rule=%+v gen=%d err=%v", gotRule, gotGlobalGen, err)
	}
	cbMu.Lock()
	if len(cbHistory) != 1 {
		cbMu.Unlock()
		t.Fatalf("invalid batch triggered callback unexpectedly: %#v", cbHistory)
	}
	cbMu.Unlock()

	// 3. 单事务原子性：ExpectedGlobalGen=1 匹配但 ExpectedProxyGen=99 冲突 -> 全局策略一并回滚！
	vBeforeConflict := policy.CacheVersion()
	var conflict *GenerationConflictError
	if _, err := policy.SavePolicies(ctx, PolicyBatchUpdate{
		HasGlobalAllow:    true,
		GlobalAllow:       []string{"203.0.113.0/24"},
		HasGlobalDeny:     true,
		GlobalDeny:        []string{},
		HasTrustedProxies: true,
		TrustedProxies:    []string{"127.0.0.1"},
		ExpectedGlobalGen: u64(1),
		ExpectedProxyGen:  u64(99),
	}); !errors.As(err, &conflict) || conflict.Domain != SystemPolicyKeyTrustedProxies {
		t.Fatalf("expected GenerationConflictError on trusted_proxies, got %T: %v", err, err)
	}
	gotRule, gotGlobalGen, err = policy.GetGlobalPolicy(ctx)
	if err != nil || gotGlobalGen != 1 ||
		!reflect.DeepEqual(gotRule.Allow, []string{"198.51.100.0/24"}) ||
		!reflect.DeepEqual(gotRule.Deny, []string{"198.51.100.99"}) {
		t.Fatalf("global policy did NOT roll back on proxy gen conflict: rule=%+v gen=%d err=%v", gotRule, gotGlobalGen, err)
	}
	if policy.CacheVersion() != vBeforeConflict {
		t.Fatalf("cache mutated on rolled-back SavePolicies")
	}
	cbMu.Lock()
	if len(cbHistory) != 1 {
		cbMu.Unlock()
		t.Fatalf("rolled-back SavePolicies fired callback unexpectedly: %#v", cbHistory)
	}
	cbMu.Unlock()

	// 4. 局部 allow-only 更新：仅更新 GlobalAllow，保留现有 GlobalDeny，不触发代理回调。
	partialRes, err := policy.SavePolicies(ctx, PolicyBatchUpdate{
		HasGlobalAllow:    true,
		GlobalAllow:       []string{"203.0.113.5", "203.0.113.6"},
		ExpectedGlobalGen: u64(1),
	})
	if err != nil {
		t.Fatalf("allow-only SavePolicies failed: %v", err)
	}
	if partialRes.GlobalGen != 2 || partialRes.ProxyGen != 1 ||
		!reflect.DeepEqual(partialRes.GlobalRule.Allow, []string{"203.0.113.5", "203.0.113.6"}) ||
		!reflect.DeepEqual(partialRes.GlobalRule.Deny, []string{"198.51.100.99"}) ||
		!reflect.DeepEqual(partialRes.TrustedProxies, []string{"10.0.0.0/8", "127.0.0.1"}) {
		t.Fatalf("allow-only result mismatch: %+v", partialRes)
	}
	cbMu.Lock()
	if len(cbHistory) != 1 {
		cbMu.Unlock()
		t.Fatalf("allow-only update should not trigger trusted proxies callback: %#v", cbHistory)
	}
	cbMu.Unlock()

	// 5. 损坏行修复：破坏 ip_access_global 的 JSON 后：
	//    - Reload/SnapshotForKey 必须 fail-closed；
	//    - 局部更新（仅 HasGlobalAllow）即使同批带 HasTrustedProxies 也必须失败且整事务回滚；
	//    - 全量替换（HasGlobalAllow && HasGlobalDeny）携带错误 ExpectedGlobalGen 仍报 409；
	//    - 全量替换携带正确 ExpectedGlobalGen=2 直接覆盖修复并恢复快照健康。
	if err := store.DB().Exec("UPDATE jm_system_policies SET payload_json = ? WHERE policy_key = ?", "{corrupt-global", SystemPolicyKeyIPAccessGlobal).Error; err != nil {
		t.Fatal(err)
	}
	if err := policy.Reload(ctx); err == nil {
		t.Fatal("Reload must fail closed on corrupt ip_access_global")
	}
	if _, err := policy.SnapshotForKey(ctx, "any"); err == nil {
		t.Fatal("SnapshotForKey must fail closed on corrupt ip_access_global")
	}

	// 局部更新遇到损坏行必须失败且回滚同批 trusted_proxies。
	if _, err := policy.SavePolicies(ctx, PolicyBatchUpdate{
		HasGlobalAllow:    true,
		GlobalAllow:       []string{"10.1.0.0/16"},
		HasTrustedProxies: true,
		TrustedProxies:    []string{"192.168.0.1"},
		ExpectedGlobalGen: u64(2),
		ExpectedProxyGen:  u64(1),
	}); err == nil {
		t.Fatal("partial allow-only update on corrupt global row must fail")
	}
	gotProxies, gotProxyGen, err := policy.GetTrustedProxies(ctx)
	if err != nil || gotProxyGen != 1 || !reflect.DeepEqual(gotProxies, []string{"10.0.0.0/8", "127.0.0.1"}) {
		t.Fatalf("trusted_proxies did NOT roll back when partial global decode failed: %#v gen=%d err=%v", gotProxies, gotProxyGen, err)
	}

	// 全量替换若 ExpectedGlobalGen 不匹配仍须拒绝（证明未跳过 version 校验）。
	if _, err := policy.SavePolicies(ctx, PolicyBatchUpdate{
		HasGlobalAllow:    true,
		GlobalAllow:       []string{"10.1.0.0/16"},
		HasGlobalDeny:     true,
		GlobalDeny:        []string{},
		ExpectedGlobalGen: u64(999),
	}); !errors.As(err, &conflict) || conflict.Current != 2 {
		t.Fatalf("expected GenerationConflictError(current=2) on corrupt row with stale gen, got %T: %v", err, err)
	}

	// 全量替换携带正确 ExpectedGlobalGen=2 修复损坏行并恢复健康快照。
	repairedGlobal, err := policy.SavePolicies(ctx, PolicyBatchUpdate{
		HasGlobalAllow:    true,
		GlobalAllow:       []string{"10.1.0.0/16"},
		HasGlobalDeny:     true,
		GlobalDeny:        []string{"10.1.0.9"},
		ExpectedGlobalGen: u64(2),
	})
	if err != nil {
		t.Fatalf("full-replacement repair of corrupt global policy failed: %v", err)
	}
	if repairedGlobal.GlobalGen != 3 ||
		!reflect.DeepEqual(repairedGlobal.GlobalRule.Allow, []string{"10.1.0.0/16"}) ||
		!reflect.DeepEqual(repairedGlobal.GlobalRule.Deny, []string{"10.1.0.9"}) {
		t.Fatalf("unexpected repaired global result: %+v", repairedGlobal)
	}
	snapRepaired, err := policy.SnapshotForKey(ctx, "any")
	if err != nil || !reflect.DeepEqual(snapRepaired.Global.Allow, []string{"10.1.0.0/16"}) {
		t.Fatalf("SnapshotForKey after repair = (%+v, %v)", snapRepaired, err)
	}

	// 6. 损坏 trusted_proxies 行后，通过 HasTrustedProxies=true 直接覆盖修复并触发回调。
	if err := store.DB().Exec("UPDATE jm_system_policies SET payload_json = ? WHERE policy_key = ?", "{corrupt-proxies", SystemPolicyKeyTrustedProxies).Error; err != nil {
		t.Fatal(err)
	}
	if err := policy.Reload(ctx); err == nil {
		t.Fatal("Reload must fail closed on corrupt trusted_proxies")
	}
	repairedProxy, err := policy.SavePolicies(ctx, PolicyBatchUpdate{
		HasTrustedProxies: true,
		TrustedProxies:    []string{"127.0.0.1", "fd00::/8"},
		ExpectedProxyGen:  u64(1),
	})
	if err != nil {
		t.Fatalf("repair corrupt trusted_proxies via SavePolicies failed: %v", err)
	}
	if repairedProxy.ProxyGen != 2 || !reflect.DeepEqual(repairedProxy.TrustedProxies, []string{"127.0.0.1", "fd00::/8"}) {
		t.Fatalf("unexpected repaired proxy result: %+v", repairedProxy)
	}
	cachedProxies, err := policy.CachedTrustedProxies()
	if err != nil || !reflect.DeepEqual(cachedProxies, []string{"127.0.0.1", "fd00::/8"}) {
		t.Fatalf("CachedTrustedProxies after repair = (%#v, %v)", cachedProxies, err)
	}
	cbMu.Lock()
	if len(cbHistory) != 2 || !reflect.DeepEqual(cbHistory[1], []string{"127.0.0.1", "fd00::/8"}) {
		cbMu.Unlock()
		t.Fatalf("callback not invoked after proxy repair: %#v", cbHistory)
	}
	cbMu.Unlock()
}
