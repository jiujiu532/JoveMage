package accounts

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/storage"
)

type trackingQuotaProbe struct {
	mu      sync.Mutex
	probed  []string
	handler func(ctx context.Context, account map[string]any) (channels.QuotaProbeResult, error)
}

func (p *trackingQuotaProbe) Probe(ctx context.Context, account map[string]any) (channels.QuotaProbeResult, error) {
	id, _ := account["id"].(string)
	if id == "" {
		id, _ = account["access_token"].(string)
	}
	p.mu.Lock()
	p.probed = append(p.probed, id)
	p.mu.Unlock()
	if p.handler != nil {
		return p.handler(ctx, account)
	}
	return channels.QuotaProbeResult{Outcome: channels.ProbeOK, Quota: intPtr(10), ImageQuotaUnknown: boolPtr(false)}, nil
}

func (p *trackingQuotaProbe) Probed() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.probed...)
}

type stubDurableProbeRepo struct {
	fn func(ctx context.Context, updates []ProbeApply, meta WriteMeta, actor Actor, now time.Time) (ProbeCommitResult, error)
}

func (s *stubDurableProbeRepo) Generation() uint64 { return 1 }

func (s *stubDurableProbeRepo) ApplyProbeResults(ctx context.Context, updates []ProbeApply, meta WriteMeta, actor Actor, now time.Time) (ProbeCommitResult, error) {
	return s.fn(ctx, updates, meta, actor, now)
}

func TestProbeSingleByIdentityExactTargetAndBypassesFreshness(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC)

	// 目标账号 acc-fresh 刚探测过（在新鲜窗口内），另有两个过期账号 acc-stale-1/2。
	// 精确单号探活必须绕过新鲜度窗口只探测 acc-fresh，绝不触达其他过期账号。
	pool := NewPoolFromRaw([]map[string]any{
		{
			"id":                     "acc-fresh",
			"access_token":           "tok-fresh",
			"source_type":            "web",
			"status":                 StatusNormal,
			"quota":                  5,
			"last_remote_checked_at": now.Add(-10 * time.Second).Format(time.RFC3339Nano),
		},
		{
			"id":                     "acc-stale-1",
			"access_token":           "tok-stale-1",
			"source_type":            "web",
			"status":                 StatusNormal,
			"quota":                  9,
			"last_remote_checked_at": now.Add(-2 * time.Hour).Format(time.RFC3339Nano),
		},
		{
			"id":                     "acc-stale-2",
			"access_token":           "tok-stale-2",
			"source_type":            "web",
			"status":                 StatusNormal,
			"quota":                  9,
			"last_remote_checked_at": now.Add(-3 * time.Hour).Format(time.RFC3339Nano),
		},
	}, PoolConfig{Now: func() time.Time { return now }})

	probe := &trackingQuotaProbe{
		handler: func(ctx context.Context, account map[string]any) (channels.QuotaProbeResult, error) {
			return channels.QuotaProbeResult{
				Outcome:           channels.ProbeOK,
				Quota:             intPtr(42),
				ImageQuotaUnknown: boolPtr(false),
				RestoreAt:         "2026-09-02T00:00:00Z",
			}, nil
		},
	}

	refresher := &ProbeRefresher{
		Pool:      pool,
		ProbeFor:  chatgptResolver(probe),
		Now:       func() time.Time { return now },
		Freshness: 30 * time.Minute,
	}

	out, err := refresher.ProbeSingleByIdentity(context.Background(), "acc-fresh")
	if err != nil {
		t.Fatalf("ProbeSingleByIdentity failed: %v", err)
	}
	if out.Identity != "acc-fresh" || out.Status != "succeeded" || out.Result != "ok" {
		t.Fatalf("unexpected outcome: %+v", out)
	}
	if out.Quota == nil || *out.Quota != 42 || out.RestoreAt != "2026-09-02T00:00:00Z" {
		t.Fatalf("unexpected quota/restoreAt: %+v", out)
	}

	probed := probe.Probed()
	if len(probed) != 1 || probed[0] != "tok-fresh" {
		t.Fatalf("expected only tok-fresh probed, got %v", probed)
	}

	byID := map[string]AccountSnapshot{}
	for _, snap := range pool.AllSnapshots() {
		byID[snap.Identity()] = snap
	}
	if byID["acc-fresh"].Quota != 42 {
		t.Fatalf("acc-fresh quota not updated: %+v", byID["acc-fresh"])
	}
	if byID["acc-stale-1"].Quota != 9 || byID["acc-stale-2"].Quota != 9 {
		t.Fatalf("non-target accounts mutated: stale1=%d stale2=%d", byID["acc-stale-1"].Quota, byID["acc-stale-2"].Quota)
	}
}

func TestProbeSingleByIdentitySkipsNotFoundDisabledAndUnsupportedZeroOutbound(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC)

	pool := NewPoolFromRaw([]map[string]any{
		{"id": "acc-disabled-status", "access_token": "tok-d1", "source_type": "web", "status": StatusDisabled},
		{"id": "acc-disabled-flag", "access_token": "tok-d2", "source_type": "web", "status": StatusNormal, "enabled": false},
		{"id": "acc-vivify", "cookie": "vivify-ck", "source_type": "vivify", "status": StatusNormal},
	}, PoolConfig{Now: func() time.Time { return now }})

	probe := &trackingQuotaProbe{}
	refresher := &ProbeRefresher{
		Pool:     pool,
		ProbeFor: chatgptResolver(probe),
		Now:      func() time.Time { return now },
	}

	// 1. 不存在账号 -> not_found，零出站
	out, err := refresher.ProbeSingleByIdentity(context.Background(), "acc-does-not-exist")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if out.Status != "skipped" || out.Result != "not_found" || out.ReasonCode != "account_not_found" {
		t.Fatalf("not_found outcome = %+v", out)
	}

	// 2. status=禁用 -> account_disabled，零出站
	out, err = refresher.ProbeSingleByIdentity(context.Background(), "acc-disabled-status")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if out.Status != "skipped" || out.Result != "skipped" || out.ReasonCode != "account_disabled" {
		t.Fatalf("disabled status outcome = %+v", out)
	}

	// 3. enabled=false -> account_disabled，零出站
	out, err = refresher.ProbeSingleByIdentity(context.Background(), "acc-disabled-flag")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if out.Status != "skipped" || out.Result != "skipped" || out.ReasonCode != "account_disabled" {
		t.Fatalf("disabled flag outcome = %+v", out)
	}

	// 4. ProbeFor 返回 !ok -> probe_unsupported，零出站
	out, err = refresher.ProbeSingleByIdentity(context.Background(), "acc-vivify")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if out.Status != "skipped" || out.Result != "skipped" || out.ReasonCode != "probe_unsupported" {
		t.Fatalf("unsupported outcome = %+v", out)
	}

	if got := probe.Probed(); len(got) != 0 {
		t.Fatalf("expected 0 outbound probe calls, got %v", got)
	}
}

func TestProbeSingleByIdentityOutcomeMappingAndRedaction(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC)

	pool := NewPoolFromRaw([]map[string]any{
		{"id": "acc-exhausted", "access_token": "tok-exh", "source_type": "web", "status": StatusNormal, "quota": 3},
		{"id": "acc-invalid", "access_token": "tok-inv", "source_type": "web", "status": StatusNormal, "quota": 3},
		{"id": "acc-unreachable", "access_token": "tok-unr", "source_type": "web", "status": StatusNormal, "quota": 3},
	}, PoolConfig{Now: func() time.Time { return now }})

	probe := &trackingQuotaProbe{
		handler: func(ctx context.Context, account map[string]any) (channels.QuotaProbeResult, error) {
			tok, _ := account["access_token"].(string)
			switch tok {
			case "tok-exh":
				return channels.QuotaProbeResult{
					Outcome:           channels.ProbeExhausted,
					Quota:             intPtr(0),
					ImageQuotaUnknown: boolPtr(false),
					RestoreAt:         "2026-09-01T12:00:00Z",
				}, nil
			case "tok-inv":
				return channels.QuotaProbeResult{Outcome: channels.ProbeInvalid}, errors.New("401 unauthorized Bearer eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJ1In0.secret_sig")
			default:
				return channels.QuotaProbeResult{Outcome: channels.ProbeUnreachable}, errors.New("proxy http://alice:superpass@127.0.0.1:9999 failed Authorization: Bearer sk-secret-1234567890123456")
			}
		},
	}

	refresher := &ProbeRefresher{
		Pool:     pool,
		ProbeFor: chatgptResolver(probe),
		Now:      func() time.Time { return now },
	}

	exh, err := refresher.ProbeSingleByIdentity(context.Background(), "acc-exhausted")
	if err != nil {
		t.Fatal(err)
	}
	if exh.Status != "succeeded" || exh.Result != "exhausted" || exh.RestoreAt != "2026-09-01T12:00:00Z" || exh.Quota == nil || *exh.Quota != 0 {
		t.Fatalf("exhausted outcome = %+v", exh)
	}

	inv, err := refresher.ProbeSingleByIdentity(context.Background(), "acc-invalid")
	if err != nil {
		t.Fatal(err)
	}
	if inv.Status != "succeeded" || inv.Result != "invalid" {
		t.Fatalf("invalid outcome = %+v", inv)
	}
	if strings.Contains(inv.Message, "secret_sig") || strings.Contains(inv.Message, "eyJhbGciOiJIUzI1NiJ9") {
		t.Fatalf("JWT leaked in invalid outcome message: %q", inv.Message)
	}

	unr, err := refresher.ProbeSingleByIdentity(context.Background(), "acc-unreachable")
	if err != nil {
		t.Fatal(err)
	}
	if unr.Status != "failed" || unr.Result != "unreachable" || unr.ReasonCode != "upstream_unreachable" {
		t.Fatalf("unreachable outcome = %+v", unr)
	}
	for _, secret := range []string{"superpass", "alice:superpass", "sk-secret-1234567890123456"} {
		if strings.Contains(unr.Message, secret) {
			t.Fatalf("secret %q leaked in unreachable outcome message: %q", secret, unr.Message)
		}
	}
}

func TestProbeSingleByIdentityCASConflictAndDeletedDuringProbe(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC)

	dbPath := filepath.Join(t.TempDir(), storage.DefaultSQLiteFileName)
	sqlStore, err := storage.OpenSQL(ctx, storage.SQLOpenOptions{
		Backend:    storage.BackendSQLite,
		SQLitePath: dbPath,
		Mode:       storage.OpenModeInitializeFresh,
		InstanceID: "jm_probe_single_cas",
		AppVersion: "1.0.0",
	})
	if err != nil {
		t.Fatalf("OpenSQL: %v", err)
	}
	defer func() { _ = sqlStore.Close() }()

	pool := NewPoolFromRaw(nil, PoolConfig{Now: func() time.Time { return now }})
	domain := NewSQLAccountsDomain(sqlStore, nil, pool)
	repo := NewSQLAccountsRepository(domain)

	if _, err := repo.Create(ctx, AccountCreateInput{
		Accounts: []map[string]any{
			{"id": "acc-cas", "access_token": "tok-old-1", "source_type": "web", "status": StatusNormal, "quota": 5},
			{"id": "acc-del", "access_token": "tok-del-1", "source_type": "web", "status": StatusNormal, "quota": 5},
		},
	}, WriteMeta{}, Actor{ID: "admin"}); err != nil {
		t.Fatalf("seed accounts: %v", err)
	}

	// 探活期间并发替换 acc-cas 的 access_token；写回时必须触发 CAS 冲突且不得覆盖新凭据或新额度。
	probe := &trackingQuotaProbe{
		handler: func(pctx context.Context, account map[string]any) (channels.QuotaProbeResult, error) {
			tok, _ := account["access_token"].(string)
			switch tok {
			case "tok-old-1":
				newTok := "tok-new-2"
				newQuota := 99
				if _, err := repo.Update(pctx, AccountUpdateInput{
					AccountID:      "acc-cas",
					HasAccountID:   true,
					NewAccessToken: &newTok,
					Quota:          &newQuota,
				}, WriteMeta{}, Actor{ID: "admin"}); err != nil {
					return channels.QuotaProbeResult{}, err
				}
				return channels.QuotaProbeResult{Outcome: channels.ProbeExhausted, Quota: intPtr(0), ImageQuotaUnknown: boolPtr(false)}, nil
			case "tok-del-1":
				if _, err := repo.Delete(pctx, AccountDeleteInput{
					AccountIDs:    []string{"acc-del"},
					HasAccountIDs: true,
				}, WriteMeta{}, Actor{ID: "admin"}); err != nil {
					return channels.QuotaProbeResult{}, err
				}
				return channels.QuotaProbeResult{Outcome: channels.ProbeOK, Quota: intPtr(7), ImageQuotaUnknown: boolPtr(false)}, nil
			default:
				return channels.QuotaProbeResult{Outcome: channels.ProbeOK, Quota: intPtr(1), ImageQuotaUnknown: boolPtr(false)}, nil
			}
		},
	}

	refresher := &ProbeRefresher{
		Pool:     pool,
		Durable:  repo,
		ProbeFor: chatgptResolver(probe),
		Now:      func() time.Time { return now },
	}

	casOut, err := refresher.ProbeSingleByIdentity(ctx, "acc-cas")
	if err != nil {
		t.Fatalf("ProbeSingleByIdentity CAS failed: %v", err)
	}
	if casOut.Status != "failed" || casOut.Result != "conflict" || casOut.ReasonCode != "stale_credential_conflict" {
		t.Fatalf("expected stale_credential_conflict, got %+v", casOut)
	}

	// 验证新凭据与额度 99 完好无损。
	var afterCAS AccountSnapshot
	for _, snap := range pool.AllSnapshots() {
		if snap.Identity() == "acc-cas" {
			afterCAS = snap
		}
	}
	if afterCAS.AccessToken != "tok-new-2" || afterCAS.Quota != 99 || afterCAS.Status != StatusNormal {
		t.Fatalf("stale probe overwrote updated account: %+v", afterCAS)
	}

	// 探活期间被删除的账号必须报 not_found / account_deleted，绝不复活账号！
	delOut, err := refresher.ProbeSingleByIdentity(ctx, "acc-del")
	if err != nil {
		t.Fatalf("ProbeSingleByIdentity deleted failed: %v", err)
	}
	if delOut.Status != "skipped" || delOut.Result != "not_found" || delOut.ReasonCode != "account_deleted" {
		t.Fatalf("expected account_deleted, got %+v", delOut)
	}
	for _, snap := range pool.AllSnapshots() {
		if snap.Identity() == "acc-del" {
			t.Fatalf("deleted account resurrected in pool: %+v", snap)
		}
	}
}

func TestProbeSingleByIdentitySyncsPoolWithCustomDurableRepo(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC)
	pool := NewPoolFromRaw([]map[string]any{
		{"id": "acc-sync", "access_token": "tok-sync", "source_type": "web", "status": StatusNormal, "quota": 1},
	}, PoolConfig{Now: func() time.Time { return now }})

	calledDurable := 0
	durable := &stubDurableProbeRepo{
		fn: func(ctx context.Context, updates []ProbeApply, meta WriteMeta, actor Actor, now time.Time) (ProbeCommitResult, error) {
			calledDurable++
			if len(updates) != 1 || updates[0].Identity != "acc-sync" {
				t.Fatalf("unexpected durable updates: %+v", updates)
			}
			return ProbeCommitResult{
				Updated:           1,
				AppliedIdentities: []string{"acc-sync"},
			}, nil
		},
	}

	probe := &trackingQuotaProbe{
		handler: func(ctx context.Context, account map[string]any) (channels.QuotaProbeResult, error) {
			return channels.QuotaProbeResult{Outcome: channels.ProbeOK, Quota: intPtr(15), ImageQuotaUnknown: boolPtr(false)}, nil
		},
	}

	refresher := &ProbeRefresher{
		Pool:     pool,
		Durable:  durable,
		ProbeFor: chatgptResolver(probe),
		Now:      func() time.Time { return now },
	}
	out, err := refresher.ProbeSingleByIdentity(context.Background(), "acc-sync")
	if err != nil {
		t.Fatalf("ProbeSingleByIdentity failed: %v", err)
	}
	if out.Status != "succeeded" || out.Result != "ok" || calledDurable != 1 {
		t.Fatalf("outcome=%+v calledDurable=%d", out, calledDurable)
	}
	snaps := pool.AllSnapshots()
	if len(snaps) != 1 || snaps[0].Quota != 15 {
		t.Fatalf("pool not updated after durable apply: %+v", snaps)
	}
}
