package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/storage"
)

func openTestOpsStore(t *testing.T, instanceID string) (*Store, *storage.SQLStore) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), storage.DefaultSQLiteFileName)
	sqlStore, err := storage.OpenSQL(context.Background(), storage.SQLOpenOptions{
		Backend:    storage.BackendSQLite,
		SQLitePath: dbPath,
		Mode:       storage.OpenModeInitializeFresh,
		InstanceID: instanceID,
		AppVersion: "1.0.0",
	})
	if err != nil {
		t.Fatalf("OpenSQL failed: %v", err)
	}
	t.Cleanup(func() { _ = sqlStore.Close() })
	return NewStore(sqlStore), sqlStore
}

func waitForOperationTerminal(t *testing.T, store *Store, opID string, timeout time.Duration) OperationHeader {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		h, _, err := store.GetOperation(context.Background(), opID)
		if err != nil {
			t.Fatalf("GetOperation(%s) failed: %v", opID, err)
		}
		if !h.Counts.Conserved() {
			t.Fatalf("counts not conserved while polling %s: %+v", opID, h.Counts)
		}
		if IsTerminalOpStatus(h.Status) {
			return h
		}
		time.Sleep(10 * time.Millisecond)
	}
	h, _, _ := store.GetOperation(context.Background(), opID)
	t.Fatalf("operation %s did not reach terminal within %v: status=%s counts=%+v", opID, timeout, h.Status, h.Counts)
	return OperationHeader{}
}

type mockAccountRecord struct {
	ID         string
	Label      string
	ChannelID  string
	GroupID    string
	Enabled    bool
	Status     string
	CanProbe   bool
	CanRefresh bool
	Deleted    bool
}

type mockAccountPool struct {
	mu          sync.Mutex
	gen         uint64
	order       []string
	byID        map[string]*mockAccountRecord
	validGroups map[string]bool
	touched     map[string][]string
}

func newMockAccountPool(total, groupACount int, enabled bool) *mockAccountPool {
	p := &mockAccountPool{
		gen:         1,
		order:       make([]string, 0, total),
		byID:        make(map[string]*mockAccountRecord, total),
		validGroups: map[string]bool{"group-A": true, "group-B": true, "group-C": true, "group-P": true},
		touched:     make(map[string][]string),
	}
	status := "normal"
	if !enabled {
		status = "disabled"
	}
	for i := 1; i <= total; i++ {
		id := fmt.Sprintf("acc-%03d", i)
		group := "group-B"
		if i <= groupACount {
			group = "group-A"
		}
		p.order = append(p.order, id)
		p.byID[id] = &mockAccountRecord{
			ID:         id,
			Label:      fmt.Sprintf("user-%03d@example.test", i),
			ChannelID:  "chatgpt",
			GroupID:    group,
			Enabled:    enabled,
			Status:     status,
			CanProbe:   true,
			CanRefresh: true,
		}
	}
	return p
}

func (p *mockAccountPool) recordTouch(action, accountID string) {
	p.mu.Lock()
	p.touched[action] = append(p.touched[action], accountID)
	p.mu.Unlock()
}

func (p *mockAccountPool) touchedSet(action string) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := append([]string(nil), p.touched[action]...)
	sort.Strings(out)
	return out
}

func (p *mockAccountPool) resolveScope(_ context.Context, scope AccountScope) (ResolvedScope, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	toCand := func(r *mockAccountRecord) ScopedAccountCandidate {
		return ScopedAccountCandidate{
			AccountID:  r.ID,
			Label:      r.Label,
			ChannelID:  r.ChannelID,
			GroupID:    r.GroupID,
			Enabled:    r.Enabled,
			Status:     r.Status,
			CanProbe:   r.CanProbe,
			CanRefresh: r.CanRefresh,
		}
	}

	switch scope.Kind {
	case ScopeKindSingle:
		r, ok := p.byID[scope.AccountID]
		if !ok || r.Deleted {
			return ResolvedScope{AccountsGeneration: p.gen, ScopeSummary: "single:" + scope.AccountID}, nil
		}
		return ResolvedScope{
			AccountsGeneration: p.gen,
			Candidates:         []ScopedAccountCandidate{toCand(r)},
			ScopeSummary:       "single:" + r.ID,
		}, nil

	case ScopeKindIDs:
		cands := make([]ScopedAccountCandidate, 0, len(scope.IDs))
		for _, id := range scope.IDs {
			if r, ok := p.byID[id]; ok && !r.Deleted {
				cands = append(cands, toCand(r))
			}
		}
		return ResolvedScope{
			AccountsGeneration: p.gen,
			Candidates:         cands,
			ScopeSummary:       fmt.Sprintf("ids:%d", len(cands)),
		}, nil

	case ScopeKindFilter:
		allowedKeys := map[string]bool{"group_id": true, "channel": true, "status": true}
		for k := range scope.Filter {
			if !allowedKeys[k] {
				return ResolvedScope{}, fmt.Errorf("%w: unknown filter key %q", ErrInvalidInput, k)
			}
		}
		groupFilter, _ := scope.Filter["group_id"].(string)
		chanFilter, _ := scope.Filter["channel"].(string)
		statusFilter, _ := scope.Filter["status"].(string)
		isAll := groupFilter == "" && chanFilter == "" && statusFilter == ""
		isChanOnly := chanFilter != "" && groupFilter == "" && statusFilter == ""

		cands := make([]ScopedAccountCandidate, 0)
		for _, id := range p.order {
			r := p.byID[id]
			if r == nil || r.Deleted {
				continue
			}
			if groupFilter != "" && r.GroupID != groupFilter {
				continue
			}
			if chanFilter != "" && r.ChannelID != chanFilter {
				continue
			}
			if statusFilter != "" && r.Status != statusFilter {
				continue
			}
			cands = append(cands, toCand(r))
		}
		return ResolvedScope{
			AccountsGeneration:  p.gen,
			Candidates:          cands,
			IsUnfilteredAllPool: isAll,
			IsChannelOnlyFilter: isChanOnly,
			ScopeSummary:        fmt.Sprintf("filter:%d", len(cands)),
		}, nil
	default:
		return ResolvedScope{}, fmt.Errorf("%w: invalid scope kind", ErrInvalidInput)
	}
}

func (p *mockAccountPool) newEngine(t *testing.T, store *Store) *AccountJobEngine {
	t.Helper()
	engine := NewAccountJobEngine(AccountJobEngineConfig{
		Store:        store,
		ResolveScope: p.resolveScope,
		ValidateGroup: func(_ context.Context, groupID string) error {
			p.mu.Lock()
			ok := p.validGroups[groupID]
			p.mu.Unlock()
			if !ok {
				return fmt.Errorf("group %q does not exist", groupID)
			}
			return nil
		},
		ProbeAccount: func(_ context.Context, accountID string) (accounts.SingleProbeOutcome, error) {
			p.recordTouch(AccountActionProbe, accountID)
			q := 10
			return accounts.SingleProbeOutcome{Identity: accountID, Status: "succeeded", Result: "ok", Quota: &q}, nil
		},
		RefreshAccount: func(_ context.Context, accountID string) (AccountActionOutcome, error) {
			p.recordTouch(AccountActionRefresh, accountID)
			return AccountActionOutcome{Status: ItemStatusSucceeded, Result: map[string]any{"refreshed": true}}, nil
		},
		SetAccountEnabled: func(_ context.Context, accountID string, enabled bool) (AccountActionOutcome, error) {
			act := AccountActionDisable
			if enabled {
				act = AccountActionEnable
			}
			p.recordTouch(act, accountID)
			p.mu.Lock()
			if r, ok := p.byID[accountID]; ok && !r.Deleted {
				r.Enabled = enabled
				if enabled {
					r.Status = "normal"
				} else {
					r.Status = "disabled"
				}
				p.gen++
			}
			p.mu.Unlock()
			return AccountActionOutcome{Status: ItemStatusSucceeded}, nil
		},
		BindAccountGroup: func(_ context.Context, accountID string, groupID string) (AccountActionOutcome, error) {
			p.recordTouch(AccountActionGroup, accountID)
			p.mu.Lock()
			if r, ok := p.byID[accountID]; ok && !r.Deleted {
				r.GroupID = groupID
				p.gen++
			}
			p.mu.Unlock()
			return AccountActionOutcome{Status: ItemStatusSucceeded, Result: map[string]any{"group_id": groupID}}, nil
		},
		DeleteAccount: func(_ context.Context, accountID string) (AccountActionOutcome, error) {
			p.recordTouch(AccountActionDelete, accountID)
			p.mu.Lock()
			if r, ok := p.byID[accountID]; ok && !r.Deleted {
				r.Deleted = true
				p.gen++
			}
			p.mu.Unlock()
			return AccountActionOutcome{Status: ItemStatusSucceeded, Result: map[string]any{"deleted": true}}, nil
		},
		MaxWorkers: 8,
	})
	if err := engine.Start(context.Background()); err != nil {
		t.Fatalf("engine.Start failed: %v", err)
	}
	t.Cleanup(func() { _ = engine.Close() })
	return engine
}

// TestA05_ThreeScopesSixActionsExactTouchAndGuards 覆盖 A05：
// 160 账号池（A 组 120、B 组 40），逐一验证 filter(120) / ids(3) / single(1) × 6 个动作（共 18 组），
// 严格核对实际触达集合 == 期望集合、非目标零影响，以及空选/未知筛选/混合范围/无确认删除零写入拦阻。
func TestA05_ThreeScopesSixActionsExactTouchAndGuards(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	expectedFilter := make([]string, 0, 120)
	for i := 1; i <= 120; i++ {
		expectedFilter = append(expectedFilter, fmt.Sprintf("acc-%03d", i))
	}
	expectedIDs := []string{"acc-003", "acc-017", "acc-049"}
	expectedSingle := []string{"acc-007"}

	scopes := []struct {
		name     string
		scope    AccountScope
		expected []string
	}{
		{
			name:     "filter_group_A_120",
			scope:    AccountScope{Kind: ScopeKindFilter, Filter: map[string]any{"group_id": "group-A"}},
			expected: expectedFilter,
		},
		{
			name:     "manual_ids_3",
			scope:    AccountScope{Kind: ScopeKindIDs, IDs: expectedIDs},
			expected: expectedIDs,
		},
		{
			name:     "single_1",
			scope:    AccountScope{Kind: ScopeKindSingle, AccountID: "acc-007"},
			expected: expectedSingle,
		},
	}

	actions := []string{
		AccountActionProbe,
		AccountActionRefresh,
		AccountActionEnable,
		AccountActionDisable,
		AccountActionGroup,
		AccountActionDelete,
	}

	for _, sc := range scopes {
		for _, act := range actions {
			sc := sc
			act := act
			t.Run(sc.name+"/"+act, func(t *testing.T) {
				store, _ := openTestOpsStore(t, "jm_a05_"+sc.name+"_"+act)
				// 按动作准备资格一致的隔离夹具：enable 使用初始禁用池，其余使用初始启用池。
				pool := newMockAccountPool(160, 120, act != AccountActionEnable)
				engine := pool.newEngine(t, store)

				params := AccountJobParams{}
				if act == AccountActionGroup {
					params.GroupID = "group-C"
				}

				preview, err := engine.Preview(ctx, "admin", AccountJobPreviewRequest{
					Action: act,
					Scope:  sc.scope,
					Params: params,
				})
				if err != nil {
					t.Fatalf("Preview failed: %v", err)
				}
				if preview.MatchedCount != len(sc.expected) || preview.EligibleCount != len(sc.expected) || preview.SkippedCount != 0 {
					t.Fatalf("preview counts = matched:%d eligible:%d skipped:%d, want %d/%d/0",
						preview.MatchedCount, preview.EligibleCount, preview.SkippedCount, len(sc.expected), len(sc.expected))
				}

				submitParams := params
				if act == AccountActionDelete {
					submitParams.ConfirmDelete = true
				}
				gen := preview.AccountsGeneration
				header, replayed, err := engine.Submit(ctx, "admin", "127.0.0.1", AccountJobSubmitRequest{
					Action:             act,
					Scope:              sc.scope,
					Params:             submitParams,
					ExpectedGeneration: &gen,
					PreviewDigest:      preview.PreviewDigest,
					IdempotencyKey:     "idem-" + sc.name + "-" + act,
				})
				if err != nil {
					t.Fatalf("Submit failed: %v", err)
				}
				if replayed {
					t.Fatalf("first submit must not be replayed")
				}

				final := waitForOperationTerminal(t, store, header.OperationID, 10*time.Second)
				if final.Status != OpStatusSucceeded || final.Counts.Succeeded != len(sc.expected) || !final.Counts.Conserved() {
					t.Fatalf("final header = %+v", final)
				}

				gotTouched := pool.touchedSet(act)
				if !reflect.DeepEqual(gotTouched, sc.expected) {
					t.Fatalf("touched set mismatch: got %d (%v...), want %d", len(gotTouched), gotTouched[:min(5, len(gotTouched))], len(sc.expected))
				}

				// 核验非目标账号零变动。
				targetMap := map[string]bool{}
				for _, id := range sc.expected {
					targetMap[id] = true
				}
				pool.mu.Lock()
				for id, rec := range pool.byID {
					if targetMap[id] {
						continue
					}
					if act == AccountActionDelete && rec.Deleted {
						t.Fatalf("non-target account %s was deleted", id)
					}
					if act == AccountActionGroup && rec.GroupID == "group-C" {
						t.Fatalf("non-target account %s moved to group-C", id)
					}
					if act == AccountActionEnable && rec.Enabled {
						t.Fatalf("non-target account %s was enabled", id)
					}
					if act == AccountActionDisable && !rec.Enabled {
						t.Fatalf("non-target account %s was disabled", id)
					}
				}
				pool.mu.Unlock()
			})
		}
	}

	// 负例守卫验证：空选、未知筛选、混合范围、删除+分组冲突、无确认删除、全池删除缺短语，均零写入拒绝。
	t.Run("guards_zero_writes", func(t *testing.T) {
		store, _ := openTestOpsStore(t, "jm_a05_guards")
		pool := newMockAccountPool(160, 120, true)
		engine := pool.newEngine(t, store)

		// 1. 空选 ids
		if _, err := engine.Preview(ctx, "admin", AccountJobPreviewRequest{
			Action: AccountActionProbe,
			Scope:  AccountScope{Kind: ScopeKindIDs, IDs: nil},
		}); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("empty ids expected ErrInvalidInput, got %v", err)
		}

		// 2. 混合范围（filter + ids）
		if _, err := engine.Preview(ctx, "admin", AccountJobPreviewRequest{
			Action: AccountActionProbe,
			Scope:  AccountScope{Kind: ScopeKindFilter, IDs: []string{"acc-001"}, Filter: map[string]any{"group_id": "group-A"}},
		}); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("mixed scope expected ErrInvalidInput, got %v", err)
		}

		// 3. 未知筛选键
		if _, err := engine.Preview(ctx, "admin", AccountJobPreviewRequest{
			Action: AccountActionProbe,
			Scope:  AccountScope{Kind: ScopeKindFilter, Filter: map[string]any{"hacked_field": "1"}},
		}); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("unknown filter expected ErrInvalidInput, got %v", err)
		}

		// 4. 删除与分组参数冲突
		if _, err := engine.Preview(ctx, "admin", AccountJobPreviewRequest{
			Action: AccountActionDelete,
			Scope:  AccountScope{Kind: ScopeKindSingle, AccountID: "acc-001"},
			Params: AccountJobParams{GroupID: "group-B"},
		}); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("delete+group conflict expected ErrInvalidInput, got %v", err)
		}

		// 5. 无确认删除零写入
		prevDel, err := engine.Preview(ctx, "admin", AccountJobPreviewRequest{
			Action: AccountActionDelete,
			Scope:  AccountScope{Kind: ScopeKindSingle, AccountID: "acc-001"},
		})
		if err != nil {
			t.Fatalf("delete preview failed: %v", err)
		}
		if _, _, err := engine.Submit(ctx, "admin", "127.0.0.1", AccountJobSubmitRequest{
			Action:        AccountActionDelete,
			Scope:         AccountScope{Kind: ScopeKindSingle, AccountID: "acc-001"},
			PreviewDigest: prevDel.PreviewDigest,
		}); !errors.Is(err, ErrConfirmationRequired) {
			t.Fatalf("delete without confirm expected ErrConfirmationRequired, got %v", err)
		}

		// 6. 全池删除缺短语 "DELETE" 零写入
		prevAll, err := engine.Preview(ctx, "admin", AccountJobPreviewRequest{
			Action: AccountActionDelete,
			Scope:  AccountScope{Kind: ScopeKindFilter, Filter: map[string]any{}},
		})
		if err != nil {
			t.Fatalf("all-pool delete preview failed: %v", err)
		}
		if !prevAll.RequiresConfirmDelete || !prevAll.RequiresConfirmPhrase {
			t.Fatalf("all-pool delete must require phrase confirmation: %+v", prevAll)
		}
		if _, _, err := engine.Submit(ctx, "admin", "127.0.0.1", AccountJobSubmitRequest{
			Action:        AccountActionDelete,
			Scope:         AccountScope{Kind: ScopeKindFilter, Filter: map[string]any{}},
			Params:        AccountJobParams{ConfirmDelete: true, ConfirmPhrase: "wrong"},
			PreviewDigest: prevAll.PreviewDigest,
		}); !errors.Is(err, ErrConfirmationRequired) {
			t.Fatalf("all-pool delete without phrase expected ErrConfirmationRequired, got %v", err)
		}

		// 7. 单渠道筛选删除同样需要短语 "DELETE"
		prevChan, err := engine.Preview(ctx, "admin", AccountJobPreviewRequest{
			Action: AccountActionDelete,
			Scope:  AccountScope{Kind: ScopeKindFilter, Filter: map[string]any{"channel": "chatgpt"}},
		})
		if err != nil {
			t.Fatalf("channel-only delete preview failed: %v", err)
		}
		if !prevChan.RequiresConfirmPhrase {
			t.Fatalf("channel-only delete must require phrase confirmation")
		}
		if _, _, err := engine.Submit(ctx, "admin", "127.0.0.1", AccountJobSubmitRequest{
			Action:        AccountActionDelete,
			Scope:         AccountScope{Kind: ScopeKindFilter, Filter: map[string]any{"channel": "chatgpt"}},
			Params:        AccountJobParams{ConfirmDelete: true},
			PreviewDigest: prevChan.PreviewDigest,
		}); !errors.Is(err, ErrConfirmationRequired) {
			t.Fatalf("channel-only delete without phrase expected ErrConfirmationRequired, got %v", err)
		}

		// 8. 核验全程零操作入库、零账号被删。
		listed, err := store.ListOperations(ctx, ListOperationsFilter{})
		if err != nil {
			t.Fatalf("ListOperations failed: %v", err)
		}
		if listed.Total != 0 {
			t.Fatalf("expected 0 operations after rejected guards, got %d", listed.Total)
		}
		if got := pool.touchedSet(AccountActionDelete); len(got) != 0 {
			t.Fatalf("expected 0 deletes, got %v", got)
		}
	})
}

// TestA08_ConcurrentMultiBatchFairnessPerAccountLockFrozenScopeAndIdempotentComplete 覆盖 A08：
// A-probe + A-refresh + P-probe 三作业并发共存，P 不被 A 饿死，重叠账号严格串行无并发覆盖，
// 运行中移组不改变冻结目标集合，重复 CompleteItem 不双计。
func TestA08_ConcurrentMultiBatchFairnessPerAccountLockFrozenScopeAndIdempotentComplete(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _ := openTestOpsStore(t, "jm_a08_concurrent")

	pool := newMockAccountPool(60, 40, true)
	// 将后 20 个设为 group-P
	for i := 41; i <= 60; i++ {
		pool.byID[fmt.Sprintf("acc-%03d", i)].GroupID = "group-P"
	}

	var (
		inflightMu    sync.Mutex
		inflightAcct  = map[string]int{}
		maxConcurrent = map[string]int{}
		aProbeTouched = map[string]bool{}
		aRefTouched   = map[string]bool{}
		pProbeTouched = map[string]bool{}
		touchMu       sync.Mutex
	)

	enterAccount := func(id string) {
		inflightMu.Lock()
		inflightAcct[id]++
		if inflightAcct[id] > maxConcurrent[id] {
			maxConcurrent[id] = inflightAcct[id]
		}
		inflightMu.Unlock()
	}
	leaveAccount := func(id string) {
		inflightMu.Lock()
		inflightAcct[id]--
		inflightMu.Unlock()
	}

	engine := NewAccountJobEngine(AccountJobEngineConfig{
		Store:        store,
		ResolveScope: pool.resolveScope,
		ProbeAccount: func(_ context.Context, accountID string) (accounts.SingleProbeOutcome, error) {
			enterAccount(accountID)
			defer leaveAccount(accountID)
			if strings.Compare(accountID, "acc-040") <= 0 {
				time.Sleep(15 * time.Millisecond) // A 组探活偏慢，验证 P 组能公平超车完成
				touchMu.Lock()
				aProbeTouched[accountID] = true
				touchMu.Unlock()
			} else {
				time.Sleep(2 * time.Millisecond)
				touchMu.Lock()
				pProbeTouched[accountID] = true
				touchMu.Unlock()
			}
			q := 5
			return accounts.SingleProbeOutcome{Identity: accountID, Status: "succeeded", Result: "ok", Quota: &q}, nil
		},
		RefreshAccount: func(_ context.Context, accountID string) (AccountActionOutcome, error) {
			enterAccount(accountID)
			defer leaveAccount(accountID)
			time.Sleep(15 * time.Millisecond)
			touchMu.Lock()
			aRefTouched[accountID] = true
			touchMu.Unlock()
			return AccountActionOutcome{Status: ItemStatusSucceeded}, nil
		},
		MaxWorkers: 6,
	})
	if err := engine.Start(ctx); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() { _ = engine.Close() }()

	scopeA := AccountScope{Kind: ScopeKindFilter, Filter: map[string]any{"group_id": "group-A"}}
	scopeP := AccountScope{Kind: ScopeKindFilter, Filter: map[string]any{"group_id": "group-P"}}

	prevAProbe, err := engine.Preview(ctx, "admin", AccountJobPreviewRequest{Action: AccountActionProbe, Scope: scopeA})
	if err != nil {
		t.Fatal(err)
	}
	prevARef, err := engine.Preview(ctx, "admin", AccountJobPreviewRequest{Action: AccountActionRefresh, Scope: scopeA})
	if err != nil {
		t.Fatal(err)
	}
	prevPProbe, err := engine.Preview(ctx, "admin", AccountJobPreviewRequest{Action: AccountActionProbe, Scope: scopeP})
	if err != nil {
		t.Fatal(err)
	}

	opAProbe, _, err := engine.Submit(ctx, "admin", "127.0.0.1", AccountJobSubmitRequest{
		Action: AccountActionProbe, Scope: scopeA, PreviewDigest: prevAProbe.PreviewDigest, IdempotencyKey: "a08-a-probe",
	})
	if err != nil {
		t.Fatal(err)
	}
	opARef, _, err := engine.Submit(ctx, "admin", "127.0.0.1", AccountJobSubmitRequest{
		Action: AccountActionRefresh, Scope: scopeA, PreviewDigest: prevARef.PreviewDigest, IdempotencyKey: "a08-a-ref",
	})
	if err != nil {
		t.Fatal(err)
	}
	opPProbe, _, err := engine.Submit(ctx, "admin", "127.0.0.1", AccountJobSubmitRequest{
		Action: AccountActionProbe, Scope: scopeP, PreviewDigest: prevPProbe.PreviewDigest, IdempotencyKey: "a08-p-probe",
	})
	if err != nil {
		t.Fatal(err)
	}

	// 运行中动态把 group-P 的账号移进 group-A，并把 group-A 的账号移出：冻结目标集合绝不能漂移！
	pool.mu.Lock()
	pool.byID["acc-055"].GroupID = "group-A"
	pool.byID["acc-001"].GroupID = "group-B"
	pool.gen++
	pool.mu.Unlock()

	// P 组必须在 A 组完全结束前先完成（公平轮询，不被慢批饿死）。
	pFinal := waitForOperationTerminal(t, store, opPProbe.OperationID, 5*time.Second)
	aProbeSnap, _, err := store.GetOperation(ctx, opAProbe.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	aRefSnap, _, err := store.GetOperation(ctx, opARef.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	if IsTerminalOpStatus(aProbeSnap.Status) && IsTerminalOpStatus(aRefSnap.Status) {
		t.Logf("note: A batches already finished alongside P (fast machine), checking full completion")
	}

	aProbeFinal := waitForOperationTerminal(t, store, opAProbe.OperationID, 15*time.Second)
	aRefFinal := waitForOperationTerminal(t, store, opARef.OperationID, 15*time.Second)

	if pFinal.Status != OpStatusSucceeded || pFinal.Counts.Succeeded != 20 {
		t.Fatalf("P batch unexpected: %+v", pFinal)
	}
	if aProbeFinal.Status != OpStatusSucceeded || aProbeFinal.Counts.Succeeded != 40 {
		t.Fatalf("A probe unexpected: %+v", aProbeFinal)
	}
	if aRefFinal.Status != OpStatusSucceeded || aRefFinal.Counts.Succeeded != 40 {
		t.Fatalf("A refresh unexpected: %+v", aRefFinal)
	}

	// 验证同账号并发度永不超过 1。
	inflightMu.Lock()
	for acctID, maxC := range maxConcurrent {
		if maxC > 1 {
			t.Fatalf("account %s had concurrent overlapping executions: max=%d", acctID, maxC)
		}
	}
	inflightMu.Unlock()

	// 验证运行中移入 group-A 的 acc-055 未漂移进 A-probe/A-refresh。
	touchMu.Lock()
	if aProbeTouched["acc-055"] || aRefTouched["acc-055"] {
		t.Fatalf("frozen target set drifted: acc-055 touched by A batch")
	}
	if len(aProbeTouched) != 40 || len(aRefTouched) != 40 || len(pProbeTouched) != 20 {
		t.Fatalf("touched counts mismatch: aProbe=%d aRef=%d pProbe=%d", len(aProbeTouched), len(aRefTouched), len(pProbeTouched))
	}
	touchMu.Unlock()

	// 验证对已落终态的目标重复投递 CompleteItem 绝不重复计数或递增 revision。
	beforeRev := pFinal.Revision
	targetHash := storage.HashKeySHA256("acc-041")
	for _, dupStatus := range []string{ItemStatusSucceeded, ItemStatusFailed, ItemStatusSkipped} {
		afterDup, err := store.CompleteItem(ctx, opPProbe.OperationID, targetHash, dupStatus, "dup", "dup", nil)
		if err != nil {
			t.Fatalf("duplicate CompleteItem(%s) failed: %v", dupStatus, err)
		}
		if afterDup.Revision != beforeRev || afterDup.Counts != pFinal.Counts {
			t.Fatalf("duplicate CompleteItem mutated header: before rev=%d counts=%+v, after rev=%d counts=%+v",
				beforeRev, pFinal.Counts, afterDup.Revision, afterDup.Counts)
		}
	}
}

// TestA09_TenThousandTargetsIdempotencyConflictSelectiveCancelAndAbnormalPagination 覆盖 A09：
// 10,000 目标分块冻结、同意图幂等重放、异载荷冲突 409、仅停止其中一批不影响另一批、
// 计数全程守恒、异常项有界分页与完成后幂等重放不误报 scope_changed。
func TestA09_TenThousandTargetsIdempotencyConflictSelectiveCancelAndAbnormalPagination(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _ := openTestOpsStore(t, "jm_a09_10k")

	const bigN = 10000
	const smallN = 120

	bigCands := make([]ScopedAccountCandidate, bigN)
	for i := 0; i < bigN; i++ {
		bigCands[i] = ScopedAccountCandidate{
			AccountID:  fmt.Sprintf("big-%05d", i+1),
			Label:      fmt.Sprintf("big-%05d@example.test", i+1),
			ChannelID:  "chatgpt",
			GroupID:    "group-big",
			Enabled:    true,
			Status:     "normal",
			CanProbe:   true,
			CanRefresh: true,
		}
	}
	smallCands := make([]ScopedAccountCandidate, smallN)
	for i := 0; i < smallN; i++ {
		smallCands[i] = ScopedAccountCandidate{
			AccountID:  fmt.Sprintf("small-%03d", i+1),
			Label:      fmt.Sprintf("small-%03d@example.test", i+1),
			ChannelID:  "chatgpt",
			GroupID:    "group-small",
			Enabled:    true,
			Status:     "normal",
			CanProbe:   true,
			CanRefresh: true,
		}
	}

	var gen atomic.Uint64
	gen.Store(10)

	bigGate := make(chan struct{})
	var bigStarted atomic.Int32

	engine := NewAccountJobEngine(AccountJobEngineConfig{
		Store: store,
		ResolveScope: func(_ context.Context, scope AccountScope) (ResolvedScope, error) {
			g, _ := scope.Filter["group_id"].(string)
			switch g {
			case "group-big":
				return ResolvedScope{
					AccountsGeneration: gen.Load(),
					Candidates:         bigCands,
					ScopeSummary:       "group-big (10000)",
				}, nil
			case "group-small":
				return ResolvedScope{
					AccountsGeneration: gen.Load(),
					Candidates:         smallCands,
					ScopeSummary:       "group-small (120)",
				}, nil
			default:
				return ResolvedScope{AccountsGeneration: gen.Load()}, nil
			}
		},
		ProbeAccount: func(pctx context.Context, accountID string) (accounts.SingleProbeOutcome, error) {
			if strings.HasPrefix(accountID, "big-") {
				if bigStarted.Add(1) <= 2 {
					q := 1
					return accounts.SingleProbeOutcome{Identity: accountID, Status: "succeeded", Result: "ok", Quota: &q}, nil
				}
				select {
				case <-pctx.Done():
					return accounts.SingleProbeOutcome{}, pctx.Err()
				case <-bigGate:
					q := 1
					return accounts.SingleProbeOutcome{Identity: accountID, Status: "succeeded", Result: "ok", Quota: &q}, nil
				}
			}
			// small 批次制造可预测的成功 / 失败 / 跳过混合异常，便于验证 only_abnormal 分页。
			var idx int
			_, _ = fmt.Sscanf(accountID, "small-%03d", &idx)
			switch {
			case idx%10 == 0:
				return accounts.SingleProbeOutcome{Identity: accountID, Status: "failed", Result: "unreachable", ReasonCode: "upstream_unreachable", Message: "timeout"}, nil
			case idx%15 == 0:
				return accounts.SingleProbeOutcome{Identity: accountID, Status: "skipped", Result: "skipped", ReasonCode: "account_disabled"}, nil
			default:
				q := 8
				return accounts.SingleProbeOutcome{Identity: accountID, Status: "succeeded", Result: "ok", Quota: &q}, nil
			}
		},
		MaxWorkers: 8,
	})
	if err := engine.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = engine.Close()
		close(bigGate)
	}()

	bigScope := AccountScope{Kind: ScopeKindFilter, Filter: map[string]any{"group_id": "group-big"}}
	smallScope := AccountScope{Kind: ScopeKindFilter, Filter: map[string]any{"group_id": "group-small"}}

	startFreeze := time.Now()
	bigPrev, err := engine.Preview(ctx, "admin", AccountJobPreviewRequest{Action: AccountActionProbe, Scope: bigScope})
	if err != nil {
		t.Fatalf("10k preview failed: %v", err)
	}
	if bigPrev.MatchedCount != bigN || bigPrev.EligibleCount != bigN || len(bigPrev.SampleTargets) != MaxPreviewSampleTargets {
		t.Fatalf("10k preview mismatch: matched=%d eligible=%d samples=%d", bigPrev.MatchedCount, bigPrev.EligibleCount, len(bigPrev.SampleTargets))
	}

	gVal := bigPrev.AccountsGeneration
	bigOp, replayed, err := engine.Submit(ctx, "admin", "127.0.0.1", AccountJobSubmitRequest{
		Action:             AccountActionProbe,
		Scope:              bigScope,
		ExpectedGeneration: &gVal,
		PreviewDigest:      bigPrev.PreviewDigest,
		IdempotencyKey:     "idem-big-10k",
	})
	if err != nil {
		t.Fatalf("10k submit failed: %v", err)
	}
	freezeElapsed := time.Since(startFreeze)
	t.Logf("10,000-target freeze elapsed: %v", freezeElapsed)
	if replayed || bigOp.Counts.Total != bigN || !bigOp.Counts.Conserved() {
		t.Fatalf("unexpected bigOp: replayed=%v header=%+v", replayed, bigOp)
	}

	// 同幂等键同意图重放 -> 返回同一 operation_id。
	bigReplay, isReplay, err := engine.Submit(ctx, "admin", "127.0.0.1", AccountJobSubmitRequest{
		Action:             AccountActionProbe,
		Scope:              bigScope,
		ExpectedGeneration: &gVal,
		PreviewDigest:      bigPrev.PreviewDigest,
		IdempotencyKey:     "idem-big-10k",
	})
	if err != nil || !isReplay || bigReplay.OperationID != bigOp.OperationID {
		t.Fatalf("idempotent replay failed: op=%+v isReplay=%v err=%v", bigReplay, isReplay, err)
	}

	// 同幂等键改载荷 -> ErrIdempotencyConflict。
	if _, _, err := engine.Submit(ctx, "admin", "127.0.0.1", AccountJobSubmitRequest{
		Action:             AccountActionProbe,
		Scope:              smallScope,
		ExpectedGeneration: &gVal,
		PreviewDigest:      bigPrev.PreviewDigest,
		IdempotencyKey:     "idem-big-10k",
	}); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("expected ErrIdempotencyConflict on changed payload, got %v", err)
	}

	// 并发提交第 2 批 small（120 目标）。
	smallPrev, err := engine.Preview(ctx, "admin", AccountJobPreviewRequest{Action: AccountActionProbe, Scope: smallScope})
	if err != nil {
		t.Fatal(err)
	}
	smallGen := smallPrev.AccountsGeneration
	smallOp, _, err := engine.Submit(ctx, "admin", "127.0.0.1", AccountJobSubmitRequest{
		Action:             AccountActionProbe,
		Scope:              smallScope,
		ExpectedGeneration: &smallGen,
		PreviewDigest:      smallPrev.PreviewDigest,
		IdempotencyKey:     "idem-small-120",
	})
	if err != nil {
		t.Fatal(err)
	}

	// 等待大作业至少开始处理并取消大作业，确认不影响小作业自然跑完！
	deadline := time.Now().Add(15 * time.Second)
	for bigStarted.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}

	cancelResp, err := engine.Cancel(ctx, bigOp.OperationID)
	if err != nil {
		t.Fatalf("Cancel(bigOp) failed: %v", err)
	}
	if cancelResp.Status != OpStatusCancelRequested && cancelResp.Status != OpStatusCancelled {
		t.Fatalf("unexpected cancel response status: %+v", cancelResp)
	}

	bigFinal := waitForOperationTerminal(t, store, bigOp.OperationID, 30*time.Second)
	if bigFinal.Status != OpStatusCancelled || !bigFinal.Counts.Conserved() || bigFinal.Counts.Cancelled == 0 {
		t.Fatalf("bigFinal unexpected: %+v", bigFinal)
	}

	// 二次重复取消终态作业必须幂等不倒退。
	cancelAgain, err := engine.Cancel(ctx, bigOp.OperationID)
	if err != nil {
		t.Fatalf("idempotent second Cancel failed: %v", err)
	}
	if cancelAgain.Status != OpStatusCancelled || cancelAgain.Revision != bigFinal.Revision {
		t.Fatalf("second cancel regressed header: %+v vs %+v", cancelAgain, bigFinal)
	}

	// 验证第 2 批 small 丝毫未受取消第 1 批影响，自然完成为 partial。
	smallFinal := waitForOperationTerminal(t, store, smallOp.OperationID, 30*time.Second)
	// 1..120 中：idx%10==0 共 12 个 failed；idx%15==0 且 idx%10!=0（15,45,75,105）共 4 个 skipped；其余 104 个 succeeded。
	if smallFinal.Status != OpStatusPartial || !smallFinal.Counts.Conserved() ||
		smallFinal.Counts.Succeeded != 104 || smallFinal.Counts.Failed != 12 || smallFinal.Counts.Skipped != 4 {
		t.Fatalf("smallFinal mismatch: %+v", smallFinal)
	}

	// 账号 generation 推进后，重放已完成批次的幂等键仍必须返回原作业而非 ErrScopeChanged！
	gen.Add(5)
	smallReplay, isSmallReplay, err := engine.Submit(ctx, "admin", "127.0.0.1", AccountJobSubmitRequest{
		Action:             AccountActionProbe,
		Scope:              smallScope,
		ExpectedGeneration: &smallGen,
		PreviewDigest:      smallPrev.PreviewDigest,
		IdempotencyKey:     "idem-small-120",
	})
	if err != nil || !isSmallReplay || smallReplay.OperationID != smallOp.OperationID {
		t.Fatalf("post-completion replay failed: op=%+v replay=%v err=%v", smallReplay, isSmallReplay, err)
	}

	// 验证 only_abnormal 有界分页：small 异常总数应正好为 16（12 failed + 4 skipped）。
	abPage1, err := store.ListOperationItems(ctx, smallOp.OperationID, ListItemsFilter{OnlyAbnormal: true, Page: 1, PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}
	abPage2, err := store.ListOperationItems(ctx, smallOp.OperationID, ListItemsFilter{OnlyAbnormal: true, Page: 2, PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}
	if abPage1.Total != 16 || len(abPage1.Items) != 10 || abPage2.Total != 16 || len(abPage2.Items) != 6 {
		t.Fatalf("abnormal pagination mismatch: p1=%d/%d p2=%d/%d", len(abPage1.Items), abPage1.Total, len(abPage2.Items), abPage2.Total)
	}
	prevIdx := -1
	for _, it := range append(abPage1.Items, abPage2.Items...) {
		if !IsAbnormalItemStatus(it.Status) {
			t.Fatalf("non-abnormal item returned: %+v", it)
		}
		if it.TargetIndex <= prevIdx {
			t.Fatalf("abnormal items not ordered by target_index ASC: %d <= %d", it.TargetIndex, prevIdx)
		}
		prevIdx = it.TargetIndex
	}
}

// TestA10_StartupInterruptionNoAutoReplayPauseDrainAndSecretSentinelRedaction 覆盖 A10：
// 启动中断恢复（未决标 unknown / 操作标 interrupted 且零自动重放）、维护排空/恢复、
// 控制台代次隔离、同步审计事务写入，以及全表+响应零敏感哨兵验证。
func TestA10_StartupInterruptionNoAutoReplayPauseDrainAndSecretSentinelRedaction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, sqlStore := openTestOpsStore(t, "jm_a10_interrupt_redact")

	// 1. 模拟崩溃遗留：1 个纯 queued 批次（3 项）和 1 个运行中批次（4 项：1 succeeded、1 running、2 queued）。
	opQueued, _, err := store.CreateBatchOperation(ctx, BatchCreateInput{
		Module:    "accounts",
		Action:    AccountActionDelete,
		ActorID:   "admin",
		ScopeKind: ScopeKindIDs,
		CanCancel: true,
		Summary:   "crashed queued delete",
		Items: []BatchItemInput{
			{TargetType: "account", TargetID: "crash-q1", TargetLabel: "q1"},
			{TargetType: "account", TargetID: "crash-q2", TargetLabel: "q2"},
			{TargetType: "account", TargetID: "crash-q3", TargetLabel: "q3"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	opRunning, _, err := store.CreateBatchOperation(ctx, BatchCreateInput{
		Module:    "accounts",
		Action:    AccountActionRefresh,
		ActorID:   "admin",
		ScopeKind: ScopeKindIDs,
		CanCancel: true,
		Summary:   "crashed running refresh",
		Items: []BatchItemInput{
			{TargetType: "account", TargetID: "crash-r1", TargetLabel: "r1"},
			{TargetType: "account", TargetID: "crash-r2", TargetLabel: "r2"},
			{TargetType: "account", TargetID: "crash-r3", TargetLabel: "r3"},
			{TargetType: "account", TargetID: "crash-r4", TargetLabel: "r4"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	it1, ok, err := store.ClaimNextQueuedItem(ctx, opRunning.OperationID)
	if err != nil || !ok {
		t.Fatalf("claim r1: ok=%v err=%v", ok, err)
	}
	if _, err := store.CompleteItem(ctx, opRunning.OperationID, it1.TargetIDHash, ItemStatusSucceeded, "", "", nil); err != nil {
		t.Fatal(err)
	}
	// 认领第 2 项后不落终态，模拟进程硬崩溃。
	if _, ok, err := store.ClaimNextQueuedItem(ctx, opRunning.OperationID); err != nil || !ok {
		t.Fatalf("claim r2: ok=%v err=%v", ok, err)
	}

	var replayedCallbacks atomic.Int32
	engine := NewAccountJobEngine(AccountJobEngineConfig{
		Store: store,
		ResolveScope: func(_ context.Context, _ AccountScope) (ResolvedScope, error) {
			return ResolvedScope{
				AccountsGeneration: 1,
				Candidates: []ScopedAccountCandidate{
					{AccountID: "acc-live-1", Label: "live@example.test", Enabled: true, Status: "normal", CanProbe: true},
				},
			}, nil
		},
		ProbeAccount: func(_ context.Context, id string) (accounts.SingleProbeOutcome, error) {
			replayedCallbacks.Add(1)
			q := 1
			return accounts.SingleProbeOutcome{Identity: id, Status: "succeeded", Result: "ok", Quota: &q}, nil
		},
		RefreshAccount: func(_ context.Context, _ string) (AccountActionOutcome, error) {
			replayedCallbacks.Add(1)
			return AccountActionOutcome{Status: ItemStatusSucceeded}, nil
		},
		DeleteAccount: func(_ context.Context, _ string) (AccountActionOutcome, error) {
			replayedCallbacks.Add(1)
			return AccountActionOutcome{Status: ItemStatusSucceeded}, nil
		},
	})

	if err := engine.Start(ctx); err != nil {
		t.Fatalf("engine.Start failed: %v", err)
	}
	defer func() { _ = engine.Close() }()

	// 启动后绝不能自动重放崩溃遗留的删除/续期作业！
	time.Sleep(50 * time.Millisecond)
	if got := replayedCallbacks.Load(); got != 0 {
		t.Fatalf("startup auto-replayed %d callbacks from crashed operations", got)
	}

	qHeader, _, err := store.GetOperation(ctx, opQueued.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	if qHeader.Status != OpStatusInterrupted || qHeader.CanCancel || !qHeader.Counts.Conserved() ||
		qHeader.Counts.Unknown != 3 || qHeader.Counts.Queued != 0 || qHeader.Counts.Running != 0 {
		t.Fatalf("crashed queued op not properly interrupted: %+v", qHeader)
	}

	rHeader, _, err := store.GetOperation(ctx, opRunning.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	if rHeader.Status != OpStatusInterrupted || rHeader.CanCancel || !rHeader.Counts.Conserved() ||
		rHeader.Counts.Succeeded != 1 || rHeader.Counts.Unknown != 3 || rHeader.Counts.Queued != 0 || rHeader.Counts.Running != 0 {
		t.Fatalf("crashed running op not properly interrupted: %+v", rHeader)
	}

	// 2. 验证 PauseAndDrain 阻断新提交、Resume 恢复受理。
	if err := engine.PauseAndDrain(ctx); err != nil {
		t.Fatalf("PauseAndDrain failed: %v", err)
	}
	prevLive, err := engine.Preview(ctx, "admin", AccountJobPreviewRequest{
		Action: AccountActionProbe,
		Scope:  AccountScope{Kind: ScopeKindSingle, AccountID: "acc-live-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := engine.Submit(ctx, "admin", "127.0.0.1", AccountJobSubmitRequest{
		Action:        AccountActionProbe,
		Scope:         AccountScope{Kind: ScopeKindSingle, AccountID: "acc-live-1"},
		PreviewDigest: prevLive.PreviewDigest,
	}); !errors.Is(err, ErrEnginePaused) {
		t.Fatalf("Submit while paused expected ErrEnginePaused, got %v", err)
	}
	engine.Resume()
	liveOp, _, err := engine.Submit(ctx, "admin", "127.0.0.1", AccountJobSubmitRequest{
		Action:        AccountActionProbe,
		Scope:         AccountScope{Kind: ScopeKindSingle, AccountID: "acc-live-1"},
		PreviewDigest: prevLive.PreviewDigest,
	})
	if err != nil {
		t.Fatalf("Submit after Resume failed: %v", err)
	}
	liveFinal := waitForOperationTerminal(t, store, liveOp.OperationID, 5*time.Second)
	if liveFinal.Status != OpStatusSucceeded || liveFinal.Counts.Succeeded != 1 {
		t.Fatalf("liveFinal unexpected: %+v", liveFinal)
	}

	// 3. 验证同步操作不可取消、事件上限 200 条、代次隔离。
	syncOp, err := store.RecordSyncOperation(ctx, SyncOperationInput{
		Module:      "keys",
		Action:      "rotate",
		ActorID:     "admin",
		SourceIP:    "10.0.0.1",
		TargetType:  "api_key",
		TargetID:    "key-1",
		TargetLabel: "prod-key",
		Summary:     "rotated key for token:0123456789",
		Diff: map[string]any{
			"name":          map[string]any{"before": "old", "after": "new"},
			"access_token":  map[string]any{"before": "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.SENTINEL_JWT_DIFF", "after": "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIyIn0.SENTINEL_JWT_DIFF2"},
			"refresh_token": "rt_SENTINEL_RT_DIFF",
			"session_token": "sess_SENTINEL_SESS_DIFF",
			"password":      "SENTINEL_PW_DIFF",
			"passphrase":    "SENTINEL_PP_DIFF",
			"cookie":        "SENTINEL_CK_DIFF",
			"proxy_url":     "http://proxyuser:SENTINEL_PROXY_DIFF@127.0.0.1:8080",
		},
		Scope: map[string]any{
			"authorization": "Bearer SENTINEL_SCOPE_BEARER",
			"api_key":       "jm_live_SENTINEL_SCOPE_KEY",
			"note":          "Basic U0VOVElORUxfU0NPUEVfQkFTSUM= sk-SENTINEL_OPENAI_12345678 rtok_SENTINEL_RTOK_99",
		},
		EventType:    "recorded",
		EventMessage: "Cookie: session=SENTINEL_EVENT_COOKIE Authorization: Bearer SENTINEL_EVENT_BEARER",
		EventMeta: map[string]any{
			"password":   "SENTINEL_META_PW",
			"proxy":      "socks5h://u:SENTINEL_META_PROXY@10.0.0.2:1080",
			"raw_string": "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIzIn0.SENTINEL_META_JWT",
		},
	})
	if err != nil {
		t.Fatalf("RecordSyncOperation failed: %v", err)
	}
	if _, err := store.RequestCancel(ctx, syncOp.OperationID); !errors.Is(err, ErrNotCancellable) {
		t.Fatalf("cancel sync op expected ErrNotCancellable, got %v", err)
	}

	// 验证保留不透明账号标识 token:0123456789 而不被误杀。
	if !strings.Contains(syncOp.Summary, "token:0123456789") {
		t.Fatalf("opaque account id should be preserved in summary, got %q", syncOp.Summary)
	}
	// 验证 Diff 中所有敏感键均转为 {"changed": true}。
	for _, sensitiveKey := range []string{"access_token", "refresh_token", "session_token", "password", "passphrase", "cookie"} {
		gotVal, ok := syncOp.Diff[sensitiveKey].(map[string]any)
		if !ok || gotVal["changed"] != true || len(gotVal) != 1 {
			t.Fatalf("diff[%q] = %#v, want map[changed:true]", sensitiveKey, syncOp.Diff[sensitiveKey])
		}
	}
	if gotProxy, _ := syncOp.Diff["proxy_url"].(string); !strings.Contains(gotProxy, "127.0.0.1:8080") || strings.Contains(gotProxy, "SENTINEL_PROXY_DIFF") {
		t.Fatalf("diff proxy_url improperly redacted: %q", gotProxy)
	}

	// 在批次项 ErrorMessage 和 ResultJSON 中也注入全量秘密哨兵并检查脱敏。
	secretItemOp, _, err := store.CreateBatchOperation(ctx, BatchCreateInput{
		Module:    "accounts",
		Action:    AccountActionProbe,
		ActorID:   "admin",
		ScopeKind: ScopeKindSingle,
		CanCancel: true,
		Summary:   "Authorization: Bearer SENTINEL_SUM_BEARER jm_live_SENTINEL_SUM_JM",
		Items: []BatchItemInput{
			{TargetType: "account", TargetID: "acc-sec-1", TargetLabel: "user http://u:SENTINEL_LABEL_PASS@1.2.3.4:80"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CompleteItem(
		ctx,
		secretItemOp.OperationID,
		storage.HashKeySHA256("acc-sec-1"),
		ItemStatusFailed,
		"upstream_unreachable",
		"failed with Cookie: a=SENTINEL_ERR_COOKIE; Basic U0VOVElORUxfRVJSX0JBU0lD; rt_SENTINEL_ERR_RT; sess_SENTINEL_ERR_SESS; rtok_SENTINEL_ERR_RTOK; sk-SENTINEL_ERR_SK12345; access_token=SENTINEL_ERR_AT; passphrase=SENTINEL_ERR_PP",
		map[string]any{
			"refresh_token": "rt_SENTINEL_RES_RT",
			"proxy_url":     "http://user:SENTINEL_RES_PROXY@proxy.local:3128",
			"raw":           "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiI0In0.SENTINEL_RES_JWT",
		},
	); err != nil {
		t.Fatal(err)
	}

	// 核验原始 SQL 行（三张表）及读取接口中零敏感哨兵泄露！
	sentinels := []string{
		"SENTINEL_JWT_DIFF", "SENTINEL_JWT_DIFF2", "SENTINEL_RT_DIFF", "SENTINEL_SESS_DIFF",
		"SENTINEL_PW_DIFF", "SENTINEL_PP_DIFF", "SENTINEL_CK_DIFF", "SENTINEL_PROXY_DIFF",
		"SENTINEL_SCOPE_BEARER", "SENTINEL_SCOPE_KEY", "U0VOVElORUxfU0NPUEVfQkFTSUM=",
		"SENTINEL_OPENAI_12345678", "SENTINEL_RTOK_99", "SENTINEL_EVENT_COOKIE",
		"SENTINEL_EVENT_BEARER", "SENTINEL_META_PW", "SENTINEL_META_PROXY", "SENTINEL_META_JWT",
		"SENTINEL_SUM_BEARER", "SENTINEL_SUM_JM", "SENTINEL_LABEL_PASS", "SENTINEL_ERR_COOKIE",
		"U0VOVElORUxfRVJSX0JBU0lD", "SENTINEL_ERR_RT", "SENTINEL_ERR_SESS", "SENTINEL_ERR_RTOK",
		"SENTINEL_ERR_SK12345", "SENTINEL_ERR_AT", "SENTINEL_ERR_PP", "SENTINEL_RES_RT",
		"SENTINEL_RES_PROXY", "SENTINEL_RES_JWT",
	}

	var opRows []storage.AdminOperationRow
	if err := sqlStore.DB().Find(&opRows).Error; err != nil {
		t.Fatal(err)
	}
	var itemRows []storage.AdminOperationItemRow
	if err := sqlStore.DB().Find(&itemRows).Error; err != nil {
		t.Fatal(err)
	}
	var eventRows []storage.AdminOperationEventRow
	if err := sqlStore.DB().Find(&eventRows).Error; err != nil {
		t.Fatal(err)
	}

	dumpBytes, _ := json.Marshal(map[string]any{
		"ops":    opRows,
		"items":  itemRows,
		"events": eventRows,
	})
	dumpText := string(dumpBytes)
	for _, s := range sentinels {
		if strings.Contains(dumpText, s) {
			t.Fatalf("SECRET SENTINEL %q leaked into database rows!", s)
		}
	}

	// 验证事件条数上限 MaxEventsPerOperation (200)。
	for i := 0; i < MaxEventsPerOperation+25; i++ {
		if err := store.AppendEvent(ctx, syncOp.OperationID, "info", "tick", fmt.Sprintf("event-%d", i), nil); err != nil {
			t.Fatalf("AppendEvent[%d] failed: %v", i, err)
		}
	}
	_, events, err := store.GetOperation(ctx, syncOp.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != MaxEventsPerOperation {
		t.Fatalf("event count = %d, want capped at %d", len(events), MaxEventsPerOperation)
	}

	// 验证控制台恢复代次隔离（BumpConsoleGenerationTx 后默认仅查当前代次）。
	if err := sqlStore.WithTx(ctx, func(tx *gorm.DB) error {
		nextGen, err := sqlStore.BumpConsoleGenerationTx(tx, time.Now().UTC().UnixMilli())
		if err != nil {
			return err
		}
		if nextGen != 2 {
			return fmt.Errorf("expected nextGen=2, got %d", nextGen)
		}
		_, err = store.RecordSyncOperationTx(tx, nextGen, SyncOperationInput{
			Module:  "backup",
			Action:  "restore",
			ActorID: "admin",
			Summary: "gen2 restore completed",
		})
		return err
	}); err != nil {
		t.Fatalf("bump gen + RecordSyncOperationTx failed: %v", err)
	}

	gen2Only, err := store.ListOperations(ctx, ListOperationsFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if gen2Only.ConsoleGeneration != 2 || gen2Only.Total != 1 || gen2Only.Items[0].Action != "restore" {
		t.Fatalf("generation isolation failed: %+v", gen2Only)
	}

	allGens, err := store.ListOperations(ctx, ListOperationsFilter{IncludePreviousGenerations: true})
	if err != nil {
		t.Fatal(err)
	}
	if allGens.Total <= 1 {
		t.Fatalf("IncludePreviousGenerations should return previous ops too, got total=%d", allGens.Total)
	}
}

func TestOpsStoreFiltersAllSkippedNaturalCancelDrainAndQueueSaturation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _ := openTestOpsStore(t, "jm_ops_edge_cases")

	// 1. 全部不可操作目标 -> 立即落终态 succeeded + reason_code=all_skipped，零回调执行。
	var callbackCount atomic.Int32
	gate := make(chan struct{})
	inFlightStarted := make(chan struct{}, 4)

	engine := NewAccountJobEngine(AccountJobEngineConfig{
		Store: store,
		ResolveScope: func(_ context.Context, scope AccountScope) (ResolvedScope, error) {
			switch scope.AccountID {
			case "acc-disabled":
				return ResolvedScope{
					AccountsGeneration: 1,
					Candidates: []ScopedAccountCandidate{
						{AccountID: "acc-disabled", Label: "disabled_100%_label", Enabled: false, Status: "disabled", CanProbe: true},
					},
					ScopeSummary: "single:acc-disabled",
				}, nil
			case "acc-natural":
				return ResolvedScope{
					AccountsGeneration: 1,
					Candidates: []ScopedAccountCandidate{
						{AccountID: "acc-natural", Label: "natural@example.test", Enabled: true, Status: "normal", CanProbe: true},
					},
					ScopeSummary: "single:acc-natural",
				}, nil
			default:
				return ResolvedScope{
					AccountsGeneration: 1,
					Candidates: []ScopedAccountCandidate{
						{AccountID: "acc-drain-1", Label: "drain-1", Enabled: true, Status: "normal", CanProbe: true},
						{AccountID: "acc-drain-2", Label: "drain-2", Enabled: true, Status: "normal", CanProbe: true},
						{AccountID: "acc-drain-3", Label: "drain-3", Enabled: true, Status: "normal", CanProbe: true},
					},
					ScopeSummary: "filter:drain-3",
				}, nil
			}
		},
		ProbeAccount: func(_ context.Context, id string) (accounts.SingleProbeOutcome, error) {
			callbackCount.Add(1)
			inFlightStarted <- struct{}{}
			<-gate
			q := 7
			return accounts.SingleProbeOutcome{Identity: id, Status: "succeeded", Result: "ok", Quota: &q}, nil
		},
		MaxWorkers:  1,
		MaxQueueOps: 1,
	})
	if err := engine.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() {
		select {
		case <-gate:
		default:
			close(gate)
		}
		_ = engine.Close()
	}()

	prevSkip, err := engine.Preview(ctx, "admin", AccountJobPreviewRequest{
		Action: AccountActionProbe,
		Scope:  AccountScope{Kind: ScopeKindSingle, AccountID: "acc-disabled"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if prevSkip.EligibleCount != 0 || prevSkip.SkippedCount != 1 || prevSkip.SkipReasons["account_disabled"] != 1 {
		t.Fatalf("unexpected all-skipped preview: %+v", prevSkip)
	}
	opSkip, _, err := engine.Submit(ctx, "admin", "127.0.0.1", AccountJobSubmitRequest{
		Action:        AccountActionProbe,
		Scope:         AccountScope{Kind: ScopeKindSingle, AccountID: "acc-disabled"},
		PreviewDigest: prevSkip.PreviewDigest,
	})
	if err != nil {
		t.Fatal(err)
	}
	if opSkip.Status != OpStatusSucceeded || opSkip.ReasonCode != "all_skipped" || opSkip.CanCancel || !opSkip.Counts.Conserved() {
		t.Fatalf("all-skipped header mismatch: %+v", opSkip)
	}
	if callbackCount.Load() != 0 {
		t.Fatalf("all-skipped batch invoked %d callbacks", callbackCount.Load())
	}

	// 2. 验证带 LIKE 特殊字符（% 和 _）的安全子串搜索与 Summary 过滤口径一致。
	queried, err := store.ListOperations(ctx, ListOperationsFilter{
		Module: "accounts",
		Query:  "disabled_100%",
	})
	if err != nil {
		t.Fatalf("ListOperations with escaped LIKE failed: %v", err)
	}
	if queried.Total != 1 || queried.Summary.Total != 1 || queried.Summary.Succeeded != 1 || queried.Items[0].OperationID != opSkip.OperationID {
		t.Fatalf("escaped query mismatch: %+v", queried)
	}

	// 3. 验证单目标正在运行中请求取消但动作自然成功完成（0 cancelled）：终态必须如实为 succeeded 而非伪造 cancelled！
	//    同时验证队列满（MaxQueueOps=1）时第 2 个提交被 ErrQueueSaturated 拦截。
	prevNat, err := engine.Preview(ctx, "admin", AccountJobPreviewRequest{
		Action: AccountActionProbe,
		Scope:  AccountScope{Kind: ScopeKindSingle, AccountID: "acc-natural"},
	})
	if err != nil {
		t.Fatal(err)
	}
	opNat, _, err := engine.Submit(ctx, "admin", "127.0.0.1", AccountJobSubmitRequest{
		Action:        AccountActionProbe,
		Scope:         AccountScope{Kind: ScopeKindSingle, AccountID: "acc-natural"},
		PreviewDigest: prevNat.PreviewDigest,
	})
	if err != nil {
		t.Fatal(err)
	}
	<-inFlightStarted

	// 队列已达上限 1 -> 下一个提交返回 ErrQueueSaturated。
	prevDrain, err := engine.Preview(ctx, "admin", AccountJobPreviewRequest{
		Action: AccountActionProbe,
		Scope:  AccountScope{Kind: ScopeKindFilter, Filter: map[string]any{}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := engine.Submit(ctx, "admin", "127.0.0.1", AccountJobSubmitRequest{
		Action:        AccountActionProbe,
		Scope:         AccountScope{Kind: ScopeKindFilter, Filter: map[string]any{}},
		PreviewDigest: prevDrain.PreviewDigest,
	}); !errors.Is(err, ErrQueueSaturated) {
		t.Fatalf("expected ErrQueueSaturated, got %v", err)
	}

	// 活跃查询必须看到 opNat。
	activeList, err := store.ListOperations(ctx, ListOperationsFilter{Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	if activeList.Total != 1 || activeList.Summary.Active != 1 || activeList.Items[0].OperationID != opNat.OperationID {
		t.Fatalf("active list mismatch: %+v", activeList)
	}

	// 在唯一目标已 running（0 queued）时发起取消 -> 进入 cancel_requested，随后放行让其自然成功。
	cancelPending, err := engine.Cancel(ctx, opNat.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	if cancelPending.Status != OpStatusCancelRequested || !cancelPending.CancelRequested {
		t.Fatalf("expected cancel_requested, got %+v", cancelPending)
	}

	gate <- struct{}{} // 放行唯一 in-flight 项
	natFinal := waitForOperationTerminal(t, store, opNat.OperationID, 5*time.Second)
	if natFinal.Status != OpStatusSucceeded || natFinal.Counts.Succeeded != 1 || natFinal.Counts.Cancelled != 0 || !natFinal.Counts.Conserved() {
		t.Fatalf("naturally completed cancel_requested op must be succeeded, got %+v", natFinal)
	}

	// 4. 验证 PauseAndDrain：提交 3 目标批次，第 1 项在途时发起 PauseAndDrain，
	//    等待第 1 项完成落定后，剩余 2 项标为 unknown 且批次标为 interrupted（paused_for_maintenance）。
	opDrain, _, err := engine.Submit(ctx, "admin", "127.0.0.1", AccountJobSubmitRequest{
		Action:        AccountActionProbe,
		Scope:         AccountScope{Kind: ScopeKindFilter, Filter: map[string]any{}},
		PreviewDigest: prevDrain.PreviewDigest,
	})
	if err != nil {
		t.Fatal(err)
	}
	<-inFlightStarted

	drainDone := make(chan error, 1)
	go func() {
		drainDone <- engine.PauseAndDrain(ctx)
	}()
	time.Sleep(25 * time.Millisecond)
	close(gate) // 放行在途第 1 项

	if err := <-drainDone; err != nil {
		t.Fatalf("PauseAndDrain failed: %v", err)
	}
	drainFinal, _, err := store.GetOperation(ctx, opDrain.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	if drainFinal.Status != OpStatusInterrupted || drainFinal.ReasonCode != "paused_for_maintenance" ||
		drainFinal.Counts.Succeeded != 1 || drainFinal.Counts.Unknown != 2 || !drainFinal.Counts.Conserved() {
		t.Fatalf("drainFinal mismatch: %+v", drainFinal)
	}
}

// TestC02ReviewRegressions 验证独立审查发现的 3 CRITICAL / 5 WARNING / NIT 回归守卫：
//   - CRITICAL-1: PauseAndDrain 等待在途 Submit 且 enqueueReservedJob 拒绝暂停期入队；
//   - CRITICAL-2: Close() 关停中断记为 unknown/process_interrupted，绝不误判为 cancelled_by_admin 或 succeeded；
//   - CRITICAL-3: JSON cookie/authorization、含 @ 代理密码、带空格引号密码、连字符敏感键全量脱敏；
//   - WARNING-1: 同 idempotency_key 换动作触发 ErrIdempotencyConflict，恢复代次推进后不再跨代冲突；
//   - NIT-2: isChannelOnlyOrEmptyFilter 正确忽略 status_mode 与 "all"。
func TestC02ReviewRegressions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("critical3_redaction_edge_cases", func(t *testing.T) {
		raw := `{"cookie": "sid=SECRET_JSON_COOKIE; flag=1", "authorization": "Token SECRET_TOKEN_VAL", "x-api-key": "SECRET_XAPI", "x-auth-token": "SECRET_XAUTH"} ` +
			`cookie: "sid=SECRET_QUOTED_COOKIE" ` +
			`http://alice:p@ssword_secret@proxy.example.com:8080/path ` +
			`password="my secret pass phrase" api-key=SECRET_HYPHEN_KEY token:0123456789`
		sanitized := SanitizeText(raw, 4096)
		for _, forbidden := range []string{
			"SECRET_JSON_COOKIE",
			"SECRET_TOKEN_VAL",
			"SECRET_XAPI",
			"SECRET_XAUTH",
			"SECRET_QUOTED_COOKIE",
			"p@ssword_secret",
			"ssword_secret",
			"my secret pass phrase",
			"SECRET_HYPHEN_KEY",
		} {
			if strings.Contains(sanitized, forbidden) {
				t.Fatalf("SanitizeText leaked %q in %q", forbidden, sanitized)
			}
		}
		if !strings.Contains(sanitized, "token:0123456789") {
			t.Fatalf("SanitizeText unexpectedly stripped opaque account id in %q", sanitized)
		}
		if !strings.Contains(sanitized, "http://[REDACTED]@proxy.example.com:8080/path") {
			t.Fatalf("SanitizeText failed to preserve sanitized proxy host in %q", sanitized)
		}

		cleanMap := SanitizeMap(map[string]any{
			"x-api-key":    "MAP_SECRET_1",
			"api-key":      "MAP_SECRET_2",
			"x-auth-token": "MAP_SECRET_3",
			"Set-Cookie":   "MAP_SECRET_4",
			"has_api_key":  true,
		})
		for _, k := range []string{"x-api-key", "api-key", "x-auth-token", "Set-Cookie"} {
			if cleanMap[k] != "[REDACTED]" {
				t.Fatalf("SanitizeMap did not redact %s: got %v", k, cleanMap[k])
			}
		}
		if cleanMap["has_api_key"] != true {
			t.Fatalf("SanitizeMap must keep boolean existence flag has_api_key=true")
		}
	})

	t.Run("warning1_idempotency_action_conflict_and_generation_isolation", func(t *testing.T) {
		store, sqlStore := openTestOpsStore(t, "jm_rev_idem")
		pool := newMockAccountPool(5, 3, true)
		engine := pool.newEngine(t, store)

		scope := AccountScope{Kind: ScopeKindSingle, AccountID: "acc-001"}
		prevProbe, err := engine.Preview(ctx, "admin", AccountJobPreviewRequest{Action: AccountActionProbe, Scope: scope})
		if err != nil {
			t.Fatal(err)
		}
		op1, replayed, err := engine.Submit(ctx, "admin", "127.0.0.1", AccountJobSubmitRequest{
			Action:         AccountActionProbe,
			Scope:          scope,
			PreviewDigest:  prevProbe.PreviewDigest,
			IdempotencyKey: "same-key-across-action",
		})
		if err != nil || replayed {
			t.Fatalf("first submit failed: op=%+v replayed=%v err=%v", op1, replayed, err)
		}
		waitForOperationTerminal(t, store, op1.OperationID, 5*time.Second)

		// 同代次复用同一 idempotency_key 但改换动作 refresh -> 必须返回 ErrIdempotencyConflict！
		prevRef, err := engine.Preview(ctx, "admin", AccountJobPreviewRequest{Action: AccountActionRefresh, Scope: scope})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := engine.Submit(ctx, "admin", "127.0.0.1", AccountJobSubmitRequest{
			Action:         AccountActionRefresh,
			Scope:          scope,
			PreviewDigest:  prevRef.PreviewDigest,
			IdempotencyKey: "same-key-across-action",
		}); !errors.Is(err, ErrIdempotencyConflict) {
			t.Fatalf("expected ErrIdempotencyConflict when reusing key for different action, got %v", err)
		}

		// 恢复切换推进 console_generation 后，同 idempotency_key 属于新代次，不应再与旧代次冲突。
		if err := sqlStore.WithTx(ctx, func(tx *gorm.DB) error {
			_, bumpErr := sqlStore.BumpConsoleGenerationTx(tx, time.Now().UTC().UnixMilli())
			return bumpErr
		}); err != nil {
			t.Fatalf("BumpConsoleGenerationTx failed: %v", err)
		}
		op2, replayed2, err := engine.Submit(ctx, "admin", "127.0.0.1", AccountJobSubmitRequest{
			Action:         AccountActionRefresh,
			Scope:          scope,
			PreviewDigest:  prevRef.PreviewDigest,
			IdempotencyKey: "same-key-across-action",
		})
		if err != nil || replayed2 || op2.OperationID == op1.OperationID {
			t.Fatalf("new console generation should accept fresh operation: op2=%+v replayed=%v err=%v", op2, replayed2, err)
		}
		waitForOperationTerminal(t, store, op2.OperationID, 5*time.Second)
	})

	t.Run("critical1_pause_and_drain_waits_for_inflight_submit_and_blocks_enqueue", func(t *testing.T) {
		store, _ := openTestOpsStore(t, "jm_rev_pause_race")
		enteredResolve := make(chan struct{}, 1)
		releaseResolve := make(chan struct{})
		var probeCalls atomic.Int32

		cand := []ScopedAccountCandidate{{
			AccountID: "acc-race-1", Label: "race@example.test", ChannelID: "chatgpt",
			Enabled: true, Status: "normal", CanProbe: true,
		}}
		var blockResolve atomic.Bool
		engine := NewAccountJobEngine(AccountJobEngineConfig{
			Store: store,
			ResolveScope: func(_ context.Context, _ AccountScope) (ResolvedScope, error) {
				if blockResolve.Load() {
					select {
					case enteredResolve <- struct{}{}:
					default:
					}
					<-releaseResolve
				}
				return ResolvedScope{AccountsGeneration: 1, Candidates: cand, ScopeSummary: "race(1)"}, nil
			},
			ProbeAccount: func(_ context.Context, id string) (accounts.SingleProbeOutcome, error) {
				probeCalls.Add(1)
				return accounts.SingleProbeOutcome{Identity: id, Status: "succeeded", Result: "ok"}, nil
			},
			MaxWorkers: 2,
		})
		if err := engine.Start(ctx); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = engine.Close() }()

		scope := AccountScope{Kind: ScopeKindSingle, AccountID: "acc-race-1"}
		prev, err := engine.Preview(ctx, "admin", AccountJobPreviewRequest{Action: AccountActionProbe, Scope: scope})
		if err != nil {
			t.Fatal(err)
		}

		blockResolve.Store(true)
		type submitRes struct {
			header OperationHeader
			err    error
		}
		submitDone := make(chan submitRes, 1)
		go func() {
			h, _, sErr := engine.Submit(ctx, "admin", "127.0.0.1", AccountJobSubmitRequest{
				Action: AccountActionProbe, Scope: scope, PreviewDigest: prev.PreviewDigest,
			})
			submitDone <- submitRes{header: h, err: sErr}
		}()

		<-enteredResolve
		drainDone := make(chan error, 1)
		go func() {
			drainDone <- engine.PauseAndDrain(ctx)
		}()

		// 在 Submit 仍阻塞于 ResolveScope 时，PauseAndDrain 绝不能提前返回。
		select {
		case dErr := <-drainDone:
			t.Fatalf("PauseAndDrain returned prematurely while Submit was in flight: err=%v", dErr)
		case <-time.After(40 * time.Millisecond):
		}

		close(releaseResolve)
		sr := <-submitDone
		// PauseAndDrain 已在 ResolveScope 期间置 paused=true，reserveQueueSlot 必须直接拒绝写入（零脏记录）。
		if !errors.Is(sr.err, ErrEnginePaused) {
			t.Fatalf("expected in-flight Submit to fail cleanly with ErrEnginePaused, got header=%+v err=%v", sr.header, sr.err)
		}
		if err := <-drainDone; err != nil {
			t.Fatalf("PauseAndDrain failed: %v", err)
		}

		// 同时直接核验第二竞态窗口：即使 Submit 已通过 reserveQueueSlot，paused=true 时 enqueueReservedJob 也必须拒绝入队。
		engine.schedMu.Lock()
		engine.reservedSlots = 1
		engine.schedMu.Unlock()
		if enqueued := engine.enqueueReservedJob("op_paused_guard", AccountActionProbe, AccountJobParams{}); enqueued {
			t.Fatalf("enqueueReservedJob must refuse enqueue while engine is paused")
		}
		if engine.ActiveCount() != 0 {
			t.Fatalf("expected 0 active jobs after PauseAndDrain, got %d", engine.ActiveCount())
		}
		engine.Resume()
		time.Sleep(40 * time.Millisecond)
		if probeCalls.Load() != 0 {
			t.Fatalf("pre-restore job executed after Resume! probeCalls=%d", probeCalls.Load())
		}
	})

	t.Run("critical2_close_marks_unknown_interrupted_not_succeeded_or_cancelled", func(t *testing.T) {
		store, _ := openTestOpsStore(t, "jm_rev_close_int")
		started := make(chan struct{}, 1)
		cand := []ScopedAccountCandidate{{
			AccountID: "acc-shut-1", Label: "shut@example.test", ChannelID: "chatgpt",
			Enabled: true, Status: "normal", CanProbe: true,
		}}
		engine := NewAccountJobEngine(AccountJobEngineConfig{
			Store: store,
			ResolveScope: func(_ context.Context, _ AccountScope) (ResolvedScope, error) {
				return ResolvedScope{AccountsGeneration: 1, Candidates: cand, ScopeSummary: "shut(1)"}, nil
			},
			ProbeAccount: func(pctx context.Context, id string) (accounts.SingleProbeOutcome, error) {
				select {
				case started <- struct{}{}:
				default:
				}
				<-pctx.Done()
				return accounts.SingleProbeOutcome{}, pctx.Err()
			},
			MaxWorkers: 1,
		})
		if err := engine.Start(ctx); err != nil {
			t.Fatal(err)
		}

		scope := AccountScope{Kind: ScopeKindSingle, AccountID: "acc-shut-1"}
		prev, err := engine.Preview(ctx, "admin", AccountJobPreviewRequest{Action: AccountActionProbe, Scope: scope})
		if err != nil {
			t.Fatal(err)
		}
		op, _, err := engine.Submit(ctx, "admin", "127.0.0.1", AccountJobSubmitRequest{
			Action: AccountActionProbe, Scope: scope, PreviewDigest: prev.PreviewDigest,
		})
		if err != nil {
			t.Fatal(err)
		}
		<-started

		// 关闭进程级引擎（未调用 Cancel）-> 必须落 interrupted/unknown，绝非 succeeded/cancelled_by_admin！
		if err := engine.Close(); err != nil {
			t.Fatalf("engine.Close failed: %v", err)
		}
		hdr, _, err := store.GetOperation(ctx, op.OperationID)
		if err != nil {
			t.Fatal(err)
		}
		if hdr.Status != OpStatusInterrupted || hdr.Counts.Unknown != 1 || hdr.Counts.Cancelled != 0 || hdr.Counts.Succeeded != 0 {
			t.Fatalf("shutdown-interrupted job has wrong terminal state: %+v", hdr)
		}
		items, err := store.ListOperationItems(ctx, op.OperationID, ListItemsFilter{})
		if err != nil || len(items.Items) != 1 {
			t.Fatalf("ListOperationItems failed: items=%+v err=%v", items, err)
		}
		if items.Items[0].Status != ItemStatusUnknown || items.Items[0].ReasonCode != "process_interrupted" {
			t.Fatalf("shutdown-interrupted item mismatch: %+v", items.Items[0])
		}

		// 同时验证 computeTerminalStatus 绝不把 CancelledCount>0 或 UnknownCount>0 判为 succeeded。
		st1, _ := computeTerminalStatus(storage.AdminOperationRow{TotalCount: 2, SucceededCount: 1, CancelledCount: 1})
		if st1 != OpStatusCancelled {
			t.Fatalf("expected cancelled when CancelledCount>0 without CancelRequested, got %s", st1)
		}
		st2, _ := computeTerminalStatus(storage.AdminOperationRow{TotalCount: 2, CancelRequested: true, CancelledCount: 1, UnknownCount: 1})
		if st2 != OpStatusInterrupted {
			t.Fatalf("expected interrupted when UnknownCount>0 even with CancelRequested, got %s", st2)
		}
	})

	t.Run("nit2_isChannelOnlyOrEmptyFilter_ignores_status_mode_and_all", func(t *testing.T) {
		if !isChannelOnlyOrEmptyFilter(map[string]any{"status_mode": "effective", "group_id": "ALL", "status": "all"}) {
			t.Fatalf("expected all+status_mode filter to be treated as empty all-pool")
		}
		if !isChannelOnlyOrEmptyFilter(map[string]any{"status_mode": "effective", "channel": "chatgpt", "group_id": "all"}) {
			t.Fatalf("expected channel+status_mode+all filter to be treated as channel-only")
		}
		if isChannelOnlyOrEmptyFilter(map[string]any{"status_mode": "effective", "channel": "chatgpt", "group_id": "group-a"}) {
			t.Fatalf("expected channel+specific group_id NOT to be channel-only")
		}
	})
}

func TestSanitizeText_FastPathEquivalence(t *testing.T) {
	t.Parallel()
	safeInputs := []string{
		"big-00001@example.test",
		"gpt-image-2.6",
		"group-alpha",
		"plain safe message ok",
	}
	for _, in := range safeInputs {
		if mayNeedOpsSanitize(in) {
			t.Fatalf("expected fast path (false) for safe input %q", in)
		}
		if got := SanitizeText(in, 255); got != in {
			t.Fatalf("SanitizeText(%q) = %q, want %q", in, got, in)
		}
	}

	sensitiveInputs := []struct {
		raw       string
		forbidden string
	}{
		{"Bearer SecretToken123456", "SecretToken123456"},
		{"Basic dXNlcjpwYXNz", "dXNlcjpwYXNz"},
		{"ba\u017fic dXNlcjpwYXNz", "dXNlcjpwYXNz"},   // Unicode SimpleFold 长 s U+017F（6 字节匹配）
		{"Ba\u017fic SecretPass999", "SecretPass999"}, // 大小写混合 + U+017F
		{"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjMifQ.sig", "eyJhbGciOiJIUzI1NiJ9"},
		{"jm_live_secretkey999", "jm_live_secretkey999"},
		{"sk-1234567890abcdef", "sk-1234567890abcdef"},
		{"rt_refresh99999", "rt_refresh99999"},
		{"sess_session99999", "sess_session99999"},
		{"rtok_token99999", "rtok_token99999"},
		{"http://user:p@ss@127.0.0.1:8080", "p@ss"},
		{"password=SuperSecret123", "SuperSecret123"},
	}
	for _, tc := range sensitiveInputs {
		if !mayNeedOpsSanitize(tc.raw) {
			t.Fatalf("expected slow path (true) for sensitive input %q", tc.raw)
		}
		got := SanitizeText(tc.raw, 512)
		if strings.Contains(got, tc.forbidden) {
			t.Fatalf("SanitizeText(%q) leaked %q in %q", tc.raw, tc.forbidden, got)
		}
	}
}
