package httpapi

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/protocol"
	"github.com/jiujiu532/jovemage/internal/storage"
)

const accountsSummaryLoadTimeout = 15 * time.Second

// adminAccountsClock 允许离线确定性测试固定管理端账号有效状态采样时钟；生产环境恒返回 UTC 当前时间。
var adminAccountsClock = func() time.Time {
	return time.Now().UTC()
}

type accountsSummaryFlight struct {
	done    chan struct{}
	summary accounts.AccountPoolSummary
	err     error
}

var (
	accountsSummaryMu      sync.Mutex
	accountsSummaryFlights = map[*Server]*accountsSummaryFlight{}
)

func (s *Server) accountRuntimeSnapshotMap() map[string]accounts.AccountSnapshot {
	if s == nil {
		return nil
	}
	s.runtimeMu.RLock()
	pool := s.Accounts
	s.runtimeMu.RUnlock()
	if pool == nil {
		return nil
	}
	return pool.RuntimeSnapshotMap()
}

// handleAPIAccountsSummary 实现只读管理端 GET/HEAD /api/accounts/summary：
//   - 仅单管理员会话可读（匿名或应用 API Key 返回 401），固定 Cache-Control: no-store；
//   - 业务域未就绪返回 503 business_storage_not_ready，底层读取失败返回脱敏 503 accounts_read_failed（绝不返回 200 假零值）；
//   - 对高频并发读进行进程内单飞合并（仅复用在途计算，不缓存陈旧历史）；
//   - 统计口径与 /api/accounts?status_mode=effective、/api/accounts/ids?status_mode=effective 完全一致，且零凭据泄露。
func (s *Server) handleAPIAccountsSummary(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		s.methodNotAllowed(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	if s.AccountsRepo == nil && s.domainNotReady(storage.DomainAccounts) {
		s.writeBusinessStorageNotReady(w, r, storage.DomainAccounts)
		return
	}
	summary, err := s.loadAccountsSummaryCoalesced(r.Context())
	if err != nil {
		s.writeAccountsError(w, r, http.StatusServiceUnavailable, "accounts_read_failed", "账号汇总读取失败，请检查数据库连接后重试", nil)
		return
	}
	protocol.WriteJSONFor(w, r.Method, http.StatusOK, summary)
}

func (s *Server) loadAccountsSummaryCoalesced(ctx context.Context) (accounts.AccountPoolSummary, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return accounts.AccountPoolSummary{}, err
	}

	accountsSummaryMu.Lock()
	if existing, ok := accountsSummaryFlights[s]; ok {
		accountsSummaryMu.Unlock()
		select {
		case <-existing.done:
			return existing.summary, existing.err
		case <-ctx.Done():
			return accounts.AccountPoolSummary{}, ctx.Err()
		}
	}
	flight := &accountsSummaryFlight{done: make(chan struct{})}
	accountsSummaryFlights[s] = flight
	accountsSummaryMu.Unlock()

	completed := false
	defer func() {
		if !completed && flight.err == nil {
			flight.err = errors.New("accounts summary loader aborted unexpectedly")
		}
		accountsSummaryMu.Lock()
		if accountsSummaryFlights[s] == flight {
			delete(accountsSummaryFlights, s)
		}
		accountsSummaryMu.Unlock()
		close(flight.done)
	}()

	loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), accountsSummaryLoadTimeout)
	defer cancel()

	asOf := adminAccountsClock().UTC()
	all, err := s.loadAccountsForAPI(loadCtx)
	if err != nil {
		flight.err = err
		completed = true
		return accounts.AccountPoolSummary{}, err
	}
	runtimeMap := s.accountRuntimeSnapshotMap()
	flight.summary = accounts.SummarizeAccounts(all, runtimeMap, s.registry(), asOf)
	completed = true
	return flight.summary, nil
}
