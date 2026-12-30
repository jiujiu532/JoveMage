//go:build dbintegration && p7capacity

package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/jiujiu532/jovemage/internal/logs"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/policy"
	"github.com/jiujiu532/jovemage/internal/storage"
)

const (
	f2CapRaisedBudget   = 220
	f2CapHistSeedCount  = 60
	f2CapMaxStatsLagRow = 2000
)

type f2LatencyMetrics struct {
	mu       sync.Mutex
	ok       int64
	busy     int64
	errCount int64
	samples  []int64 // 微秒
}

func (m *f2LatencyMetrics) recordOK(us int64) {
	m.mu.Lock()
	m.ok++
	m.samples = append(m.samples, us)
	m.mu.Unlock()
}

func (m *f2LatencyMetrics) recordBusy() {
	m.mu.Lock()
	m.busy++
	m.mu.Unlock()
}

func (m *f2LatencyMetrics) recordErr() {
	m.mu.Lock()
	m.errCount++
	m.mu.Unlock()
}

func (m *f2LatencyMetrics) snapshot() (ok, busy, errCount, p50, p95 int64) {
	m.mu.Lock()
	ok, busy, errCount = m.ok, m.busy, m.errCount
	cp := append([]int64(nil), m.samples...)
	m.mu.Unlock()
	if len(cp) == 0 {
		return ok, busy, errCount, 0, 0
	}
	slices.Sort(cp)
	p := func(pct int) int64 {
		idx := (len(cp)*pct - 1) / 100
		if idx < 0 {
			idx = 0
		}
		if idx >= len(cp) {
			idx = len(cp) - 1
		}
		return cp[idx]
	}
	return ok, busy, errCount, p(50), p(95)
}

type f2PhaseSummary struct {
	status         string
	rpm            int64
	totalOK        int64
	logsEnqueued   int64
	logsFlushed    int64
	logsDropped    int64
	logsUncertain  int64
	peakLagRows    int64
	finalLagRows   int64
	peakLagAgeMs   int64
	statsTicks     int64
	monitorOK      int64
	monitorErr     int64
	monitorP95Us   int64
	coldOK         int64
	coldBusy       int64
	coldErr        int64
	coldP95Us      int64
	warmOK         int64
	warmBusy       int64
	warmErr        int64
	warmP95Us      int64
	planUsesIndex  bool
	bucketParityOK bool
}

// TestF2StatsAndMonitorConcurrentCapacity 验证 F2 历史统计 + 实时监控与高并发生图叠加对照（A8）：
//   - 严格沿用 P7 三库隔离门禁（JOVEMAGE_TEST_BACKEND=sqlite|mysql|postgres 与 JOVEMAGE_P7_SMOKE=1 仅限 SQLite 采样）；
//   - 先跑无管理端查询、暂停统计写入的短基线对照（baseline），再在同一隔离库上叠加：
//     CallStatsEngine 持续追新 + 历史回填 + 周期 GET /api/monitor/realtime（完整模式 5s）+ 冷/热 GET /api/overview/stats 查询；
//   - 输出脱敏结构化指标（F2_METRIC），绝不输出任何凭据、Token 或 DSN；
//   - 受限环境、日志退化、吞吐不足或 smoke 采样诚实标明状态（limited / log_degraded / below / sample），绝不冒称达标。
func TestF2StatsAndMonitorConcurrentCapacity(t *testing.T) {
	backend := os.Getenv("JOVEMAGE_TEST_BACKEND")
	smoke := os.Getenv("JOVEMAGE_P7_SMOKE")
	if smoke != "" && (smoke != "1" || backend != storage.BackendSQLite) {
		t.Fatal("smoke requires 1 and sqlite")
	}
	if p7CPUMillis == nil {
		t.Fatal("process CPU measurement unavailable")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()

	f := newP7CapacityFixture(t, backend)
	offset, _ := f2CompletedMinuteClockOffset(time.Now())
	f.opts.MediaNow = func() time.Time { return time.Now().Add(offset) }

	mode := "full"
	baselineDur := 5 * time.Second
	steadyDur := time.Minute
	steadyWindows := 2
	monitorEvery := 5 * time.Second
	overviewEvery := 1 * time.Second
	statsDriveEvery := 500 * time.Millisecond
	if smoke == "1" {
		mode = "smoke"
		baselineDur = 300 * time.Millisecond
		steadyDur = 400 * time.Millisecond
		steadyWindows = 2
		monitorEvery = 100 * time.Millisecond
		overviewEvery = 80 * time.Millisecond
		statsDriveEvery = 50 * time.Millisecond
	}

	t.Logf("F2_METRIC backend=%s phase=config mode=%s cpus=%d procs=%d accounts=%d concurrency=%d rate=%d baseline_ms=%d steady_ms=%d steady_windows=%d monitor_every_ms=%d overview_every_ms=%d stats_drive_ms=%d",
		backend, mode, runtime.NumCPU(), runtime.GOMAXPROCS(0), p7Limit, p7Limit, p7Rate,
		baselineDur.Milliseconds(), steadyDur.Milliseconds(), steadyWindows,
		monitorEvery.Milliseconds(), overviewEvery.Milliseconds(), statsDriveEvery.Milliseconds())

	if media.MeasureDiskUsage(filepath.Dir(f.opts.DataDir)).Free < p7Reserve {
		t.Logf("F2_METRIC backend=%s phase=summary mode=%s capacity=limited reason=disk bucket_parity=skipped", backend, mode)
		return
	}

	// 阶段 1：无管理端查询、无统计后台写入的基线对照。
	baseline := f2RunBaselinePhase(ctx, t, f, backend, mode, baselineDur)
	if baseline.status == "limited" {
		t.Logf("F2_METRIC backend=%s phase=summary mode=%s capacity=limited reason=baseline_resource baseline_rpm=%d independent_ok=%d bucket_parity=skipped",
			backend, mode, baseline.rpm, baseline.totalOK)
		return
	}

	// 阶段 2：叠加 CallStatsEngine 持续追新 + 历史回填 + 周期实时监控 + 冷/热概览查询。
	concurrent := f2RunConcurrentPhase(ctx, t, f, backend, mode, steadyDur, steadyWindows, monitorEvery, overviewEvery, statsDriveEvery)

	parityLabel := "mismatch"
	if concurrent.bucketParityOK {
		parityLabel = "exact"
	}
	t.Logf("F2_METRIC backend=%s phase=summary mode=%s capacity=%s baseline_rpm=%d steady_rpm=%d baseline_ok=%d steady_ok=%d cumulative_verified=%d logs_enqueued=%d logs_flushed=%d logs_dropped=%d logs_uncertain=%d stats_ticks=%d stats_lag_peak_rows=%d stats_lag_final_rows=%d stats_lag_peak_ms=%d monitor_polls=%d monitor_errors=%d monitor_p95_us=%d overview_cold_ok=%d overview_cold_busy=%d overview_cold_err=%d overview_cold_p95_us=%d overview_warm_ok=%d overview_warm_busy=%d overview_warm_err=%d overview_warm_p95_us=%d plan_uses_index=%t bucket_parity=%s",
		backend, mode, concurrent.status, baseline.rpm, concurrent.rpm, baseline.totalOK, concurrent.totalOK, len(f.images),
		concurrent.logsEnqueued, concurrent.logsFlushed, concurrent.logsDropped, concurrent.logsUncertain,
		concurrent.statsTicks, concurrent.peakLagRows, concurrent.finalLagRows, concurrent.peakLagAgeMs,
		concurrent.monitorOK, concurrent.monitorErr, concurrent.monitorP95Us,
		concurrent.coldOK, concurrent.coldBusy, concurrent.coldErr, concurrent.coldP95Us,
		concurrent.warmOK, concurrent.warmBusy, concurrent.warmErr, concurrent.warmP95Us,
		concurrent.planUsesIndex, parityLabel)

	if concurrent.monitorErr > 0 || concurrent.coldErr > 0 || concurrent.warmErr > 0 {
		t.Fatalf("admin observability queries failed under concurrent load: monitorErr=%d coldErr=%d warmErr=%d",
			concurrent.monitorErr, concurrent.coldErr, concurrent.warmErr)
	}
	if concurrent.status != "limited" && (concurrent.monitorOK == 0 || concurrent.coldOK == 0 || concurrent.warmOK == 0) {
		t.Fatalf("expected non-zero observability queries during concurrent phase: monitor=%d cold=%d warm=%d",
			concurrent.monitorOK, concurrent.coldOK, concurrent.warmOK)
	}
	if backend == storage.BackendSQLite && concurrent.status != "limited" && !concurrent.planUsesIndex {
		t.Fatal("sqlite overview stats query plan must use jm_call_stats composite index")
	}
	if !concurrent.bucketParityOK {
		t.Fatal("derived stats bucket parity reconciliation failed")
	}
}

func f2RunBaselinePhase(
	ctx context.Context,
	t *testing.T,
	f *p7CapacityFixture,
	backend string,
	mode string,
	duration time.Duration,
) f2PhaseSummary {
	t.Helper()
	opts := f.opts
	opts.Budget = policy.NewRateBudget(policy.RateBudgetConfig{PerSec: f2CapRaisedBudget, Capacity: f2CapRaisedBudget})
	application, err := New(opts)
	if err != nil {
		t.Fatal("cannot open isolated F2 baseline app")
	}
	defer func() {
		if application.CallStats != nil {
			application.CallStats.Resume()
		}
		if application.Close() != nil {
			t.Error("F2 baseline shutdown failed")
		}
	}()
	if application.SQLStore == nil || application.SQLStore.BackendName() != backend || application.sqlLogs == nil || application.CallStats == nil {
		t.Fatal("unexpected F2 storage or CallStats wiring")
	}

	f.seed(t, application)
	if len(application.Accounts.AllSnapshots()) != p7Limit {
		t.Fatal("missing F2 capacity test accounts")
	}

	srv := httptest.NewServer(application.Handler())
	defer srv.Close()
	srv.Client().Timeout = p7Timeout
	srv.Client().CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	// 预热 4 次生图并核对读回。
	before := p7Footprint(t, f.opts.DataDir)
	for i := range p7Warm {
		id := fmt.Sprintf("f2-warm-base-%d", i)
		kind, rel := f.generate(ctx, srv, id)
		if kind != "ok" {
			t.Fatalf("F2 baseline warmup failed: kind=%s blocked=%d", kind, f.blocked.Load())
		}
		f.images[id] = rel
		if i == 0 {
			f.readBack(t, srv, rel)
		}
	}
	if err := application.sqlLogs.Flush(ctx); err != nil {
		t.Fatal("F2 baseline warmup log flush failed")
	}
	after := p7Footprint(t, f.opts.DataDir)
	perImage := max(uint64(64<<10), (max(after, before)-before)/p7Warm)
	plan := max(1, int(duration*time.Duration(p7Rate)/time.Second))
	free := media.MeasureDiskUsage(f.opts.DataDir).Free
	need := p7Reserve + 2*uint64(plan)*perImage
	if free < need {
		srv.Close()
		f.reconcile(ctx, t, application, "f2-baseline")
		return f2PhaseSummary{status: "limited"}
	}

	// 基线测量窗口暂停 CallStatsEngine，且不发任何管理端监控/概览查询，得到纯粹的对照基线。
	if err := application.CallStats.PauseAndDrain(ctx); err != nil {
		t.Fatalf("pause CallStats for baseline: %v", err)
	}

	results, samples, reason := f.schedule(ctx, srv, application, "f2-baseline", p7Rate, duration, plan, 1)
	sampled := false
	var invalid int
	for _, r := range results {
		if r.kind == "invalid" {
			invalid++
		}
		if r.kind == "ok" {
			f.images[r.id] = r.rel
			if !sampled {
				f.readBack(t, srv, r.rel)
				sampled = true
			}
		}
	}
	srv.Close()
	if invalid > 0 {
		t.Fatal("invalid generation response in F2 baseline")
	}

	var out f2PhaseSummary
	if len(samples) >= 2 {
		w := p7Summarize(results, samples[0], samples[1])
		durMs := max(int64(1), samples[1].at.Sub(samples[0].at).Milliseconds())
		okCount := int64(w.counts["ok"])
		out.totalOK = okCount
		out.rpm = okCount * 60_000 / durMs
		p50, p95, p99 := f2Percentiles(w.latency)
		t.Logf("F2_METRIC backend=%s phase=baseline mode=%s duration_ms=%d planned=%d arrived=%d ok=%d rpm=%d p50_us=%d p95_us=%d p99_us=%d cpu_ms=%d peak_heap_bytes=%d stop=%s",
			backend, mode, durMs, plan, w.arrived, okCount, out.rpm, p50, p95, p99, samples[1].cpu-samples[0].cpu, samples[1].peakHeap, reason)
	}

	f.reconcile(ctx, t, application, "f2-baseline")
	logStats := application.sqlLogs.Stats()
	out.logsEnqueued = logStats.Enqueued
	out.logsFlushed = logStats.Flushed
	out.logsDropped = logStats.DroppedFull + logStats.DroppedWriteFailed
	out.logsUncertain = logStats.UncertainCommits
	if reason != "none" {
		out.status = "limited"
	} else {
		out.status = "ok"
	}
	return out
}

// f2SeedHistoricalCallLogs 在叠加压测前写入少量跨日历史调用日志并失效旧统计代次，
// 使并发阶段同时承受「历史回填 + 实时追新 + 冷多日区间查询」。
func f2SeedHistoricalCallLogs(ctx context.Context, t *testing.T, store *storage.SQLStore) {
	t.Helper()
	nowCN := time.Now().In(f2AsiaShanghaiZone)
	channelsList := []string{"chatgpt", "vivify", "igly"}
	modelsList := []string{"gpt-image-2.6", "vivify-flux", "igly-fast"}
	statuses := []string{"success", "success", "success", "failed", "limited"}

	rows := make([]storage.CallLogRow, 0, f2CapHistSeedCount)
	for i := 0; i < f2CapHistSeedCount; i++ {
		// 均匀分布在过去 1..6 天内的安全完整小时，避免触及未来或当前未完分钟。
		daysAgo := 1 + (i % 6)
		hour := (i * 3) % 24
		minute := (i * 7) % 60
		ts := time.Date(nowCN.Year(), nowCN.Month(), nowCN.Day()-daysAgo, hour, minute, 15, 0, f2AsiaShanghaiZone)
		logID := fmt.Sprintf("f2-cap-hist-%03d", i)
		ch := channelsList[i%len(channelsList)]
		mod := modelsList[i%len(modelsList)]
		st := statuses[i%len(statuses)]
		durMs := 80 + (i%12)*35
		rows = append(rows, storage.CallLogRow{
			LogID:        logID,
			LogIDHash:    storage.HashKeySHA256(logID),
			LogType:      "call",
			TimeStr:      ts.Format("2006-01-02 15:04:05"),
			DateStr:      ts.Format("2006-01-02"),
			CreatedAtMs:  ts.UTC().UnixMilli(),
			StatusCode:   200,
			StatusBucket: st,
			Endpoint:     "/v1/images/generations",
			Model:        mod,
			ChannelID:    ch,
			AccountID:    "hist-acc",
			Summary:      "historical seed",
			DetailJSON:   storage.JSONText(fmt.Sprintf(`{"duration_ms":%d}`, durMs)),
		})
	}
	if err := store.WithTx(ctx, func(tx *gorm.DB) error {
		if err := tx.CreateInBatches(&rows, 50).Error; err != nil {
			return err
		}
		_, err := storage.InvalidateCallStatsTx(tx, time.Now().UTC().UnixMilli())
		return err
	}); err != nil {
		t.Fatalf("seed historical call_logs for F2 concurrent capacity: %v", err)
	}
}

func f2RunConcurrentPhase(
	ctx context.Context,
	t *testing.T,
	f *p7CapacityFixture,
	backend string,
	mode string,
	duration time.Duration,
	windows int,
	monitorEvery time.Duration,
	overviewEvery time.Duration,
	statsDriveEvery time.Duration,
) f2PhaseSummary {
	t.Helper()
	opts := f.opts
	opts.Budget = policy.NewRateBudget(policy.RateBudgetConfig{PerSec: f2CapRaisedBudget, Capacity: f2CapRaisedBudget})
	application, err := New(opts)
	if err != nil {
		t.Fatal("cannot open isolated F2 concurrent app")
	}
	defer func() {
		if application.Close() != nil {
			t.Error("F2 concurrent shutdown failed")
		}
	}()
	if application.SQLStore == nil || application.SQLStore.BackendName() != backend || application.sqlLogs == nil || application.CallStats == nil {
		t.Fatal("unexpected F2 concurrent storage or CallStats wiring")
	}
	if len(application.Accounts.AllSnapshots()) != p7Limit {
		t.Fatal("missing test accounts in F2 concurrent phase")
	}

	// 暂停统计 -> 注入跨日历史日志并失效代次 -> 恢复统计，确保叠加阶段覆盖真实回填与追新。
	if err := application.CallStats.PauseAndDrain(ctx); err != nil {
		t.Fatalf("pause CallStats before historical seed: %v", err)
	}
	f2SeedHistoricalCallLogs(ctx, t, application.SQLStore)
	application.CallStats.Resume()

	admin := loginP6Admin(t, application.Handler(), p7Admin)
	srv := httptest.NewServer(application.Handler())
	defer srv.Close()
	srv.Client().Timeout = p7Timeout
	srv.Client().CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	adminClient := &http.Client{
		Timeout: p7Timeout,
		Transport: &http.Transport{
			MaxIdleConns:        16,
			MaxIdleConnsPerHost: 16,
		},
	}
	defer adminClient.CloseIdleConnections()

	// 预热 4 次生图，估算剩余磁盘是否满足测量窗口。
	before := p7Footprint(t, f.opts.DataDir)
	for i := range p7Warm {
		id := fmt.Sprintf("f2-warm-conc-%d", i)
		kind, rel := f.generate(ctx, srv, id)
		if kind != "ok" {
			t.Fatalf("F2 concurrent warmup failed: kind=%s blocked=%d", kind, f.blocked.Load())
		}
		f.images[id] = rel
		if i == 0 {
			f.readBack(t, srv, rel)
		}
	}
	if err := application.sqlLogs.Flush(ctx); err != nil {
		t.Fatal("F2 concurrent warmup log flush failed")
	}
	after := p7Footprint(t, f.opts.DataDir)
	perImage := max(uint64(64<<10), (max(after, before)-before)/p7Warm)
	plan := max(1, int(duration*time.Duration(p7Rate)/time.Second))
	free := media.MeasureDiskUsage(f.opts.DataDir).Free
	need := p7Reserve + 2*uint64(plan*windows)*perImage
	if free < need {
		srv.Close()
		f.reconcile(ctx, t, application, "f2-concurrent")
		return f2PhaseSummary{status: "limited"}
	}

	// 启动并发观测与统计追新工作协程。
	obsCtx, cancelObs := context.WithCancel(ctx)
	var (
		obsWG        sync.WaitGroup
		statsTicks   atomic.Int64
		peakLagRows  atomic.Int64
		peakLagAgeMs atomic.Int64
		monitorStats f2LatencyMetrics
		coldStats    f2LatencyMetrics
		warmStats    f2LatencyMetrics
	)

	sampleStatsLag := func() {
		var maxSeq int64
		if err := application.SQLStore.DB().WithContext(obsCtx).
			Raw("SELECT COALESCE(MAX(seq_id), 0) FROM " + storage.TableCallLogs).
			Scan(&maxSeq).Error; err != nil {
			return
		}
		var st storage.CallStatsStateRow
		if err := application.SQLStore.DB().WithContext(obsCtx).
			Where("id = ?", storage.CallStatsStateRowID).
			First(&st).Error; err != nil {
			return
		}
		var lag int64
		if uint64(maxSeq) > st.LiveCursor {
			lag = int64(uint64(maxSeq) - st.LiveCursor)
		}
		for {
			cur := peakLagRows.Load()
			if lag <= cur || peakLagRows.CompareAndSwap(cur, lag) {
				break
			}
		}
		if st.WatermarkMs > 0 {
			age := max(int64(0), time.Now().UTC().UnixMilli()-st.WatermarkMs)
			for {
				cur := peakLagAgeMs.Load()
				if age <= cur || peakLagAgeMs.CompareAndSwap(cur, age) {
					break
				}
			}
		}
	}

	// 协程 1：先采样真实累积滞后，再驱动 CallStatsEngine 持续追新。
	obsWG.Add(1)
	go func() {
		defer obsWG.Done()
		step := func() {
			sampleStatsLag()
			if err := application.CallStats.RunOnce(obsCtx); err == nil {
				statsTicks.Add(1)
			}
		}
		step()
		ticker := time.NewTicker(statsDriveEvery)
		defer ticker.Stop()
		for {
			select {
			case <-obsCtx.Done():
				return
			case <-ticker.C:
				step()
			}
		}
	}()

	// 协程 2：周期轮询 GET /api/monitor/realtime（完整模式每 5s）。
	obsWG.Add(1)
	go func() {
		defer obsWG.Done()
		poll := func() {
			start := time.Now()
			req, err := http.NewRequestWithContext(obsCtx, http.MethodGet, srv.URL+"/api/monitor/realtime", nil)
			if err != nil {
				return
			}
			req.AddCookie(admin.cookie)
			res, err := adminClient.Do(req)
			if err != nil {
				if obsCtx.Err() == nil {
					monitorStats.recordErr()
				}
				return
			}
			raw, readErr := io.ReadAll(io.LimitReader(res.Body, 512<<10))
			_ = res.Body.Close()
			if readErr != nil || res.StatusCode != http.StatusOK {
				if obsCtx.Err() == nil {
					monitorStats.recordErr()
				}
				return
			}
			var payload map[string]any
			if json.Unmarshal(raw, &payload) != nil {
				monitorStats.recordErr()
				return
			}
			monitorStats.recordOK(time.Since(start).Microseconds())
		}
		poll()
		ticker := time.NewTicker(monitorEvery)
		defer ticker.Stop()
		for {
			select {
			case <-obsCtx.Done():
				return
			case <-ticker.C:
				poll()
			}
		}
	}()

	// 协程 3：周期交替执行冷查询（跨多日轮换）与热查询（range=24h / 今日单日）。
	nowCN := time.Now().In(f2AsiaShanghaiZone)
	todayStr := nowCN.Format("2006-01-02")
	coldPaths := []string{
		fmt.Sprintf("/api/overview/stats?start_date=%s&end_date=%s", nowCN.AddDate(0, 0, -6).Format("2006-01-02"), todayStr),
		fmt.Sprintf("/api/overview/stats?start_date=%s&end_date=%s", nowCN.AddDate(0, 0, -29).Format("2006-01-02"), todayStr),
		fmt.Sprintf("/api/overview/stats?start_date=%s&end_date=%s", nowCN.AddDate(0, 0, -89).Format("2006-01-02"), todayStr),
		fmt.Sprintf("/api/overview/stats?start_date=%s&end_date=%s", nowCN.AddDate(0, 0, -13).Format("2006-01-02"), todayStr),
	}
	warmPaths := []string{
		"/api/overview/stats?range=24h",
		fmt.Sprintf("/api/overview/stats?start_date=%s&end_date=%s", todayStr, todayStr),
	}
	queryOverview := func(path string, target *f2LatencyMetrics) {
		start := time.Now()
		req, err := http.NewRequestWithContext(obsCtx, http.MethodGet, srv.URL+path, nil)
		if err != nil {
			return
		}
		req.AddCookie(admin.cookie)
		res, err := adminClient.Do(req)
		if err != nil {
			if obsCtx.Err() == nil && !errors.Is(err, context.Canceled) {
				target.recordErr()
			}
			return
		}
		raw, readErr := io.ReadAll(io.LimitReader(res.Body, 512<<10))
		_ = res.Body.Close()
		if readErr != nil {
			if obsCtx.Err() == nil {
				target.recordErr()
			}
			return
		}
		if res.StatusCode == http.StatusServiceUnavailable && strings.Contains(string(raw), "overview_stats_busy") {
			target.recordBusy()
			return
		}
		if res.StatusCode != http.StatusOK {
			if obsCtx.Err() == nil {
				target.recordErr()
			}
			return
		}
		var out logs.OverviewStatsResponse
		if json.Unmarshal(raw, &out) != nil || out.Scope != logs.OverviewStatsScopeDerived {
			target.recordErr()
			return
		}
		var sumB int64
		for _, b := range out.Buckets {
			sumB += b.Total
		}
		if sumB != out.Totals.Total {
			target.recordErr()
			return
		}
		target.recordOK(time.Since(start).Microseconds())
	}

	obsWG.Add(1)
	go func() {
		defer obsWG.Done()
		step := 0
		runOnce := func() {
			queryOverview(coldPaths[step%len(coldPaths)], &coldStats)
			queryOverview(warmPaths[step%len(warmPaths)], &warmStats)
			step++
		}
		runOnce()
		ticker := time.NewTicker(overviewEvery)
		defer ticker.Stop()
		for {
			select {
			case <-obsCtx.Done():
				return
			case <-ticker.C:
				runOnce()
			}
		}
	}()

	// 执行固定到达率的并发生图负载。
	results, samples, reason := f.schedule(ctx, srv, application, "f2-concurrent", p7Rate, duration, plan, windows)
	cancelObs()
	obsWG.Wait()

	limited := reason != "none"
	sampled := false
	var invalid int
	for _, r := range results {
		if r.kind == "invalid" {
			invalid++
		}
		if r.kind == "ok" {
			f.images[r.id] = r.rel
			if !sampled {
				f.readBack(t, srv, r.rel)
				sampled = true
			}
		}
	}
	srv.Close()
	if invalid > 0 {
		t.Fatal("invalid generation response in F2 concurrent phase")
	}

	met := mode == "full" && duration == time.Minute && windows == 2 && !limited
	var totalWindowOK, totalWindowMs int64
	for i := 1; i < len(samples); i++ {
		w := p7Summarize(results, samples[i-1], samples[i])
		durMs := max(int64(1), samples[i].at.Sub(samples[i-1].at).Milliseconds())
		okCnt := int64(w.counts["ok"])
		rpm := okCnt * 60_000 / durMs
		totalWindowOK += okCnt
		totalWindowMs += durMs
		p50, p95, p99 := f2Percentiles(w.latency)
		t.Logf("F2_METRIC backend=%s phase=concurrent mode=%s window=%d duration_ms=%d planned=%d arrived=%d ok=%d rpm=%d p50_us=%d p95_us=%d p99_us=%d start_active=%d end_active=%d peak_active=%d peak_log_queue=%d pending_logs=%d dropped_logs=%d uncertain_logs=%d stats_lag_peak_rows=%d cpu_ms=%d peak_heap_bytes=%d pool_waits=%d stop=%s",
			backend, mode, i, durMs, plan, w.arrived, okCnt, rpm, p50, p95, p99,
			w.start, w.end, samples[i].peakActive, samples[i].peakQueue,
			samples[i].logs.Enqueued-samples[i].logs.Flushed,
			samples[i].logs.DroppedFull-samples[i-1].logs.DroppedFull+samples[i].logs.DroppedWriteFailed-samples[i-1].logs.DroppedWriteFailed,
			samples[i].logs.UncertainCommits-samples[i-1].logs.UncertainCommits,
			peakLagRows.Load(), samples[i].cpu-samples[i-1].cpu, samples[i].peakHeap,
			samples[i].pool.WaitCount-samples[i-1].pool.WaitCount, reason)
		if okCnt < 10000 || (i > 1 && w.end > w.start) {
			met = false
		}
	}

	// 排空日志、核验零重复结算、追平统计并核对执行计划与 100% 逐桶对账。
	f.reconcile(ctx, t, application, "f2-concurrent")
	logStats := application.sqlLogs.Stats()
	finalState := f2DrainCallStatsReady(ctx, t, application)

	var maxSeqFinal int64
	if err := application.SQLStore.DB().WithContext(ctx).
		Raw("SELECT COALESCE(MAX(seq_id), 0) FROM " + storage.TableCallLogs).
		Scan(&maxSeqFinal).Error; err != nil {
		t.Fatalf("read final max seq_id: %v", err)
	}
	var finalLag int64
	if uint64(maxSeqFinal) > finalState.LiveCursor {
		finalLag = int64(uint64(maxSeqFinal) - finalState.LiveCursor)
	}

	// 校验派生统计查询计划走派生表且不触及 jm_call_logs。
	wmMin := finalState.WatermarkMs / 60_000
	planUsesIndex := f2CheckCallStatsExplainPlan(ctx, t, application.SQLStore, finalState.Generation, wmMin-1440, wmMin)

	// 逐桶对账：range=24h、今日单日、近 7 日多日，以及派生小时桶全局总和 == 源表总调用条数。
	checkPaths := []string{
		"/api/overview/stats?range=24h",
		fmt.Sprintf("/api/overview/stats?start_date=%s&end_date=%s", todayStr, todayStr),
		fmt.Sprintf("/api/overview/stats?start_date=%s&end_date=%s", nowCN.AddDate(0, 0, -6).Format("2006-01-02"), todayStr),
	}
	for _, p := range checkPaths {
		rec := admin.do(application.Handler(), http.MethodGet, p, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("final overview parity GET %s = %d", p, rec.Code)
		}
		resp := f2DecodeOverviewStats(t, rec.Body.Bytes())
		if resp.Coverage.Status != storage.CallStatsStatusReady || !resp.Coverage.Complete {
			t.Fatalf("final overview %s not ready: status=%s complete=%v", p, resp.Coverage.Status, resp.Coverage.Complete)
		}
		assertF2OverviewMatchesDirectSQL(t, application.SQLStore, resp)
	}
	var sourceCallTotal, derivedHourTotal int64
	if err := application.SQLStore.DB().WithContext(ctx).
		Model(&storage.CallLogRow{}).
		Where("log_type = ?", "call").
		Count(&sourceCallTotal).Error; err != nil {
		t.Fatal(err)
	}
	if err := application.SQLStore.DB().WithContext(ctx).
		Model(&storage.CallStatRow{}).
		Where("generation = ? AND granularity = ?", finalState.Generation, storage.CallStatsGranularityHour).
		Select("COALESCE(SUM(total_count), 0)").
		Scan(&derivedHourTotal).Error; err != nil {
		t.Fatal(err)
	}
	if derivedHourTotal != sourceCallTotal {
		t.Fatalf("global hour-bucket total mismatch: derived=%d source_call_logs=%d", derivedHourTotal, sourceCallTotal)
	}

	monOK, _, monErr, _, monP95 := monitorStats.snapshot()
	coldOK, coldBusy, coldErr, _, coldP95 := coldStats.snapshot()
	warmOK, warmBusy, warmErr, _, warmP95 := warmStats.snapshot()

	if monErr > 0 || coldErr > 0 || warmErr > 0 || finalLag != 0 || peakLagRows.Load() >= f2CapMaxStatsLagRow {
		met = false
	}

	var status string
	switch {
	case limited:
		status = "limited"
	case mode != "full":
		status = "sample"
	case p7LogDegraded(samples, logStats):
		status = "log_degraded"
	case met:
		status = "met"
	default:
		status = "below"
	}

	if !sampled && !limited {
		t.Fatal("no verified sample in F2 concurrent requests")
	}

	var steadyRPM int64
	if totalWindowMs > 0 {
		steadyRPM = totalWindowOK * 60_000 / totalWindowMs
	}

	return f2PhaseSummary{
		status:         status,
		rpm:            steadyRPM,
		totalOK:        totalWindowOK,
		logsEnqueued:   logStats.Enqueued,
		logsFlushed:    logStats.Flushed,
		logsDropped:    logStats.DroppedFull + logStats.DroppedWriteFailed,
		logsUncertain:  logStats.UncertainCommits,
		peakLagRows:    peakLagRows.Load(),
		finalLagRows:   finalLag,
		peakLagAgeMs:   peakLagAgeMs.Load(),
		statsTicks:     statsTicks.Load(),
		monitorOK:      monOK,
		monitorErr:     monErr,
		monitorP95Us:   monP95,
		coldOK:         coldOK,
		coldBusy:       coldBusy,
		coldErr:        coldErr,
		coldP95Us:      coldP95,
		warmOK:         warmOK,
		warmBusy:       warmBusy,
		warmErr:        warmErr,
		warmP95Us:      warmP95,
		planUsesIndex:  planUsesIndex,
		bucketParityOK: true,
	}
}

func f2Percentiles(sorted []int64) (p50, p95, p99 int64) {
	if len(sorted) == 0 {
		return 0, 0, 0
	}
	at := func(pct int) int64 {
		idx := (len(sorted)*pct - 1) / 100
		if idx < 0 {
			idx = 0
		}
		if idx >= len(sorted) {
			idx = len(sorted) - 1
		}
		return sorted[idx]
	}
	return at(50), at(95), at(99)
}

func f2CheckCallStatsExplainPlan(ctx context.Context, t *testing.T, store *storage.SQLStore, generation uint64, fromMin, toExclMin int64) bool {
	t.Helper()
	db := store.DB().WithContext(ctx)
	sqlText := "SELECT bucket_start_min, total_count FROM " + storage.TableCallStats +
		" WHERE generation = ? AND granularity = ? AND bucket_start_min >= ? AND bucket_start_min < ?"
	args := []any{generation, storage.CallStatsGranularityHour, fromMin, toExclMin}
	var lines []string
	switch store.BackendName() {
	case storage.BackendSQLite:
		var rows []struct{ Detail string }
		if err := db.Raw("EXPLAIN QUERY PLAN "+sqlText, args...).Scan(&rows).Error; err != nil {
			t.Fatalf("sqlite explain jm_call_stats failed: %v", err)
		}
		for _, r := range rows {
			lines = append(lines, r.Detail)
		}
	case storage.BackendMySQL:
		var rawPlans []string
		if err := db.Raw("EXPLAIN FORMAT=JSON "+sqlText, args...).Scan(&rawPlans).Error; err != nil {
			t.Fatalf("mysql explain jm_call_stats failed: %v", err)
		}
		lines = append(lines, rawPlans...)
	case storage.BackendPostgres:
		var rawPlans []string
		if err := db.Raw("EXPLAIN "+sqlText, args...).Scan(&rawPlans).Error; err != nil {
			t.Fatalf("postgres explain jm_call_stats failed: %v", err)
		}
		lines = append(lines, rawPlans...)
	default:
		t.Fatalf("unsupported backend %q", store.BackendName())
	}
	joined := strings.ToLower(strings.Join(lines, " | "))
	if strings.Contains(joined, storage.TableCallLogs) {
		t.Fatalf("overview stats explain unexpectedly referenced %s", storage.TableCallLogs)
	}
	return strings.Contains(joined, "idx_jm_call_stats_read") || strings.Contains(joined, "uk_jm_call_stats_dim")
}
