//go:build dbintegration && p7capacity

package app

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/logs"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/policy"
	"github.com/jiujiu532/jovemage/internal/storage"
)

// 固定计划，禁止从环境读取速率、请求数、并发或目标地址。全程只有本进程客户端与模拟服务。
const (
	p7Reserve   = 512 << 20
	p7Rate      = 167
	p7ProbeRate = 200
	p7Warm      = 4
)

var p7CPUMillis func() int64 // Linux CI 和 Windows 本地分别读取进程内核态 + 用户态 CPU 时间。

func TestP7ImageCapacity(t *testing.T) {
	backend := os.Getenv("JOVEMAGE_TEST_BACKEND")
	smoke := os.Getenv("JOVEMAGE_P7_SMOKE")
	if smoke != "" && (smoke != "1" || backend != storage.BackendSQLite) {
		t.Fatal("smoke requires 1 and sqlite")
	}
	if p7CPUMillis == nil {
		t.Fatal("process CPU measurement unavailable")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	f := newP7CapacityFixture(t, backend)
	mode, base, steady := "full", 2*time.Second, time.Minute
	if smoke == "1" {
		mode, base, steady = "smoke", 150*time.Millisecond, 150*time.Millisecond
	}
	t.Logf("P7_METRIC backend=%s phase=config mode=%s cpus=%d procs=%d accounts=%d concurrency=%d timeout_ms=%d image_width=%d image_height=%d png_bytes=%d delay_ms=%d n=1 storage=local format=url",
		backend, mode, runtime.NumCPU(), runtime.GOMAXPROCS(0), p7Limit, p7Limit, p7Timeout.Milliseconds(), p7Size, p7Size, len(f.png), p7Delay.Milliseconds())
	if media.MeasureDiskUsage(filepath.Dir(f.opts.DataDir)).Free < p7Reserve {
		t.Logf("P7_METRIC backend=%s phase=summary mode=%s capacity=limited reason=disk probe=skipped verified=0", backend, mode)
		return
	}
	status := f.measure(ctx, t, backend, "default", p7Rate, base, 1)
	if status != "limited" {
		status = f.measure(ctx, t, backend, "raised", p7Rate, steady, 2)
	}
	probe := "skipped"
	if status == "met" {
		probe = f.measure(ctx, t, backend, "probe", p7ProbeRate, 5*time.Second, 1)
	}
	t.Logf("P7_METRIC backend=%s phase=summary mode=%s capacity=%s probe=%s verified=%d", backend, mode, status, probe, len(f.images))
}

func p7Footprint(t *testing.T, root string) uint64 {
	t.Helper()
	var total uint64
	err := filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err == nil {
			total += uint64(info.Size())
		}
		return err
	})
	if err != nil {
		t.Fatal("temporary data measurement failed")
	}
	return total
}

func (f *p7CapacityFixture) measure(ctx context.Context, t *testing.T, backend, phase string, rate int, duration time.Duration, windows int) string {
	t.Helper()
	// App.Close 会关闭预算器，短探测必须与提高预算阶段各用一个新实例。
	opts := f.opts
	budget := int(policy.DefaultRatePerSec)
	if phase != "default" {
		budget = 220
		opts.Budget = policy.NewRateBudget(policy.RateBudgetConfig{PerSec: float64(budget), Capacity: float64(budget)})
	}
	app, err := New(opts)
	if err != nil {
		t.Fatal("cannot open isolated capacity app")
	}
	defer func() {
		if app.Close() != nil {
			t.Error("capacity shutdown failed")
		}
	}()
	if app.SQLStore == nil || app.SQLStore.BackendName() != backend || app.sqlLogs == nil {
		t.Fatal("unexpected storage wiring")
	}
	if phase == "default" {
		f.seed(t, app)
	}
	if len(app.Accounts.AllSnapshots()) != p7Limit {
		t.Fatal("missing test accounts")
	}
	srv := httptest.NewServer(app.Handler())
	defer srv.Close()
	srv.Client().Timeout = p7Timeout
	srv.Client().CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	before := p7Footprint(t, f.opts.DataDir)
	for i := range p7Warm {
		id := fmt.Sprintf("warm-%s-%d", phase, i)
		kind, rel := f.generate(ctx, srv, id)
		if kind != "ok" {
			t.Fatalf("warmup failed: kind=%s proxy=%d upstream=%d blocked=%d", kind, f.proxy.Load(), f.upstream.Load(), f.blocked.Load())
		}
		f.images[id] = rel
		if i == 0 {
			f.readBack(t, srv, rel)
		}
	}
	if app.sqlLogs.Flush(ctx) != nil {
		t.Fatal("warmup log flush failed")
	}
	after := p7Footprint(t, f.opts.DataDir)
	// 计入实际图片、SQLite 文件与日志增量；外库数据在其他目录，另保留每条至少 64 KiB 余量。
	perImage := max(uint64(64<<10), (max(after, before)-before)/p7Warm)
	plan := int(duration * time.Duration(rate) / time.Second)
	free := media.MeasureDiskUsage(f.opts.DataDir).Free
	need := p7Reserve + 2*uint64(plan*windows)*perImage
	t.Logf("P7_METRIC backend=%s phase=%s stage=preflight budget=%d pool_max=%d warm=%d growth_bytes=%d estimate_each=%d free_bytes=%d need_bytes=%d", backend, phase, budget, app.SQLStore.PoolStats().MaxOpenConnections, p7Warm, max(after, before)-before, perImage, free, need)
	if free < need {
		srv.Close()
		f.reconcile(ctx, t, app, phase)
		return "limited"
	}
	results, samples, reason := f.schedule(ctx, srv, app, phase, rate, duration, plan, windows)
	limited := reason != "none"
	// 客户端超时不能视为服务端已停止。先等待处理器全部返回，再核对提交与结算。
	sampled := false
	for _, r := range results {
		if r.kind == "ok" {
			f.images[r.id] = r.rel
			if !sampled {
				f.readBack(t, srv, r.rel)
				sampled = true
			}
		}
	}
	srv.Close()
	met := phase == "raised" && duration == time.Minute && windows == 2 && !limited
	for i := 1; i < len(samples); i++ {
		w := p7Summarize(results, samples[i-1], samples[i])
		w.report(t, backend, phase, i, plan, rate, samples[i-1], samples[i])
		if w.counts["ok"] < 10000 || (i > 1 && w.end > w.start) {
			met = false
		}
	}
	var drain, drainOK, invalid int
	for _, r := range results {
		if r.kind == "invalid" {
			invalid++
		}
		if !r.end.Before(samples[len(samples)-1].at) {
			drain++
			if r.kind == "ok" {
				drainOK++
			}
		}
	}
	t.Logf("P7_METRIC backend=%s phase=%s stage=drain completed=%d ok=%d invalid_total=%d stop=%s", backend, phase, drain, drainOK, invalid, reason)
	f.reconcile(ctx, t, app, phase)
	if invalid > 0 {
		t.Fatal("invalid generation response")
	}
	if limited {
		return "limited"
	}
	if !sampled {
		t.Fatal("no verified sample in measured requests")
	}
	if met {
		if p7LogDegraded(samples, app.sqlLogs.Stats()) {
			return "log_degraded"
		}
		return "met"
	}
	if duration == time.Minute {
		return "below"
	}
	return "sample"
}

// 入队与刷盘差额包含已从队列取走但仍待提交的批次。允许单个窗口的周期性波动。
func p7LogDegraded(samples []p7Sample, final logs.AsyncLogStats) bool {
	if final.DroppedFull != 0 || final.DroppedWriteFailed != 0 || final.UncertainCommits != 0 || final.Enqueued != final.Flushed || len(samples) != 3 {
		return true
	}
	backlog := func(i int) int64 { return samples[i].logs.Enqueued - samples[i].logs.Flushed }
	return backlog(2) > backlog(1) && backlog(1) > backlog(0)
}

func TestP7LogDegradation(t *testing.T) {
	var windows [3]p7Sample
	windows[1].logs.Enqueued = 100
	windows[2].logs.Enqueued = 200
	clean := logs.AsyncLogStats{Enqueued: 200, Flushed: 200}
	if !p7LogDegraded(windows[:], clean) {
		t.Fatal("subsequent drain cannot hide two growing backlog windows")
	}
	windows[2].logs.Flushed = 200
	if p7LogDegraded(windows[:], clean) {
		t.Fatal("transient queue was drained in next window")
	}
	clean.DroppedFull = 1
	if !p7LogDegraded(windows[:], clean) {
		t.Fatal("lost log events cannot certify steady throughput")
	}
}

type p7Result struct {
	id, kind, rel string
	start, end    time.Time
}

type p7Sample struct {
	at                    time.Time
	pool                  storage.PoolStats
	logs                  logs.AsyncLogStats
	cpu                   int64
	peakHeap, free        uint64
	peakActive, peakQueue int
}

// 固定到达时间，不追赶已经错过的时隙；只在有空位时创建请求协程。两个窗口连续，期间不排空。
func (f *p7CapacityFixture) schedule(ctx context.Context, srv *httptest.Server, app *App, phase string, rate int, duration time.Duration, plan, windows int) ([]p7Result, []p7Sample, string) {
	var wg sync.WaitGroup
	var disconnected atomic.Bool
	slots := make(chan struct{}, p7Limit)
	results := make([]p7Result, plan*windows)
	var samples []p7Sample
	var mem runtime.MemStats
	capture := func(at time.Time) p7Sample {
		return p7Sample{at: at, logs: app.sqlLogs.Stats(), pool: app.SQLStore.PoolStats(), cpu: p7CPUMillis(), free: media.MeasureDiskUsage(f.opts.DataDir).Free}
	}
	initial := capture(time.Time{})
	initial.at = time.Now()
	samples = append(samples, initial)
	timer := time.NewTimer(0)
	defer timer.Stop()
	wait := func(at time.Time) {
		if delay := time.Until(at); delay > 0 {
			timer.Reset(delay)
			select {
			case <-timer.C:
			case <-ctx.Done():
			}
		}
	}
	reason := "none"
	for window := range windows {
		start := samples[window].at
		end := start.Add(duration)
		var peakHeap uint64
		peakActive, peakQueue := 0, 0
		nextCheck := start
		for slot := 0; slot < plan; slot++ {
			due := start.Add(time.Duration(slot) * time.Second / time.Duration(rate))
			wait(due)
			now := time.Now()
			if !now.Before(nextCheck) {
				runtime.ReadMemStats(&mem)
				peakHeap = max(peakHeap, mem.HeapAlloc)
				peakQueue = max(peakQueue, app.sqlLogs.Stats().QueueDepth)
				switch {
				case media.MeasureDiskUsage(f.opts.DataDir).Free < p7Reserve:
					reason = "disk"
				case mem.HeapAlloc > 1<<30:
					reason = "heap"
				}
				nextCheck = now.Add(time.Second)
			}
			// 连接中断后原处理器可能仍在结算，不用新的请求填补它释放的客户端槽。
			switch {
			case ctx.Err() != nil:
				reason = "deadline"
			case disconnected.Load():
				reason = "disconnect"
			case f.blocked.Load() != 0:
				reason = "egress"
			}
			if reason != "none" {
				end = time.Now()
				break
			}
			if time.Since(due) >= time.Second/time.Duration(rate) {
				continue
			}
			select {
			case slots <- struct{}{}:
			default:
				continue
			}
			peakActive = max(peakActive, len(slots))
			i := window*plan + slot
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { <-slots }()
				id := fmt.Sprintf("p7-%s-%d", phase, i)
				start := time.Now()
				if start.Sub(due) >= time.Second/time.Duration(rate) {
					return
				}
				kind, rel := f.generate(ctx, srv, id)
				results[i] = p7Result{id, kind, rel, start, time.Now()}
				if kind == "timeout" || kind == "transport" {
					disconnected.Store(true)
				}
			}()
		}
		wait(end)
		s := capture(end)
		runtime.ReadMemStats(&mem)
		s.peakHeap, s.peakActive, s.peakQueue = max(peakHeap, mem.HeapAlloc), peakActive, max(peakQueue, app.sqlLogs.Stats().QueueDepth)
		samples = append(samples, s)
		if reason != "none" {
			break
		}
	}
	wg.Wait()
	if disconnected.Load() {
		reason = "disconnect"
	}
	return results, samples, reason
}

type p7Window struct {
	counts              map[string]int
	arrived, start, end int
	latency             []int64
}

func p7Summarize(results []p7Result, a, b p7Sample) p7Window {
	w := p7Window{counts: make(map[string]int)}
	for _, r := range results {
		if r.kind == "" || !r.start.Before(b.at) {
			continue
		}
		if !r.start.Before(a.at) {
			w.arrived++
		} else if !r.end.Before(a.at) {
			w.start++
		}
		if !r.end.Before(b.at) {
			w.end++
			continue
		}
		if r.end.Before(a.at) {
			continue
		}
		w.counts[r.kind]++
		w.latency = append(w.latency, r.end.Sub(r.start).Microseconds())
	}
	slices.Sort(w.latency)
	return w
}

func (w p7Window) report(t *testing.T, backend, phase string, i, plan, rate int, a, b p7Sample) {
	t.Helper()
	if a.cpu < 0 || b.cpu < a.cpu {
		t.Fatal("cannot measure process CPU")
	}
	p := func(n int) int64 {
		if len(w.latency) == 0 {
			return 0
		}
		return w.latency[(len(w.latency)*n-1)/100]
	}
	c := w.counts
	t.Logf("P7_METRIC backend=%s phase=%s window=%d duration_ms=%d rate=%d planned=%d arrived=%d unsent=%d completed=%d ok=%d policy=%d resource=%d timeout=%d upstream=%d server=%d transport=%d invalid=%d start_active=%d end_active=%d peak_active=%d peak_log_queue=%d start_queue=%d end_queue=%d pending_logs=%d dropped_logs=%d uncertain_logs=%d p50_us=%d p95_us=%d p99_us=%d cpu_ms=%d peak_heap_bytes=%d pool_waits=%d pool_wait_ms=%d free_start=%d free_end=%d",
		backend, phase, i, b.at.Sub(a.at).Milliseconds(), rate, plan, w.arrived, plan-w.arrived, len(w.latency), c["ok"], c["policy"], c["resource"], c["timeout"], c["upstream"], c["server"], c["transport"], c["invalid"], w.start, w.end, b.peakActive, b.peakQueue, a.logs.QueueDepth, b.logs.QueueDepth, b.logs.Enqueued-b.logs.Flushed, b.logs.DroppedFull-a.logs.DroppedFull+b.logs.DroppedWriteFailed-a.logs.DroppedWriteFailed, b.logs.UncertainCommits-a.logs.UncertainCommits, p(50), p(95), p(99), b.cpu-a.cpu, b.peakHeap, b.pool.WaitCount-a.pool.WaitCount, b.pool.WaitDurationMs-a.pool.WaitDurationMs, a.free, b.free)
}

// 排空后核对累计集合（含预热、此前窗口和排空期），不把这些额外结果折算为窗口吞吐。
func (f *p7CapacityFixture) reconcile(ctx context.Context, t *testing.T, app *App, phase string) {
	t.Helper()
	if app.sqlLogs.Flush(ctx) != nil {
		t.Fatal("log drain failed")
	}
	logs := app.sqlLogs.Stats()
	db := app.SQLStore.DB().WithContext(ctx)
	var gallery, usage, settled, succeeded int64
	if db.Model(&storage.GalleryItemRow{}).Count(&gallery).Error != nil || db.Model(&storage.ChannelUsageRow{}).Count(&usage).Error != nil ||
		db.Model(&storage.DedupFactRow{}).Where("usage_settled = ?", true).Count(&settled).Error != nil ||
		db.Model(&storage.ImageTaskRow{}).Where("status = ?", "succeeded").Count(&succeeded).Error != nil {
		t.Fatal("cannot count capacity facts")
	}
	n := int64(len(f.images))
	t.Logf("P7_METRIC backend=%s phase=%s stage=reconcile cumulative_ok=%d proxy=%d submissions=%d blocked=%d tasks=%d gallery=%d settled=%d usage=%d logs_enqueued=%d logs_flushed=%d logs_dropped_full=%d logs_dropped_write=%d logs_uncertain=%d", app.SQLStore.BackendName(), phase, n, f.proxy.Load(), f.upstream.Load(), f.blocked.Load(), succeeded, gallery, settled, usage, logs.Enqueued, logs.Flushed, logs.DroppedFull, logs.DroppedWriteFailed, logs.UncertainCommits)
	if f.blocked.Load() != 0 || f.proxy.Load() != n || f.upstream.Load() != n || gallery != n || usage != n || settled != n || succeeded != n {
		t.Fatal("capacity submission or settlement mismatch")
	}
	var rows []struct{ IdempotencyKey, TaskID, Rel, SettleKey string }
	err := db.Table(storage.TableImageTasks+" AS t").Select("t.idempotency_key, t.task_id, g.rel, d.settle_key").
		Joins("JOIN "+storage.TableGalleryItems+" AS g ON g.task_id = t.task_id").
		Joins("JOIN "+storage.TableDedupFacts+" AS d ON d.task_id = t.task_id AND d.scope_hash = t.scope_hash").
		Where("t.status = ? AND t.usage_recorded = ? AND t.caller_id = ? AND t.line_id = ? AND t.outbound_count = 1 AND t.succeeded_count = 1", "succeeded", true, f.owner, "codex").
		Where("g.owner_key_id = ? AND g.storage_mode = ? AND g.local_available = ? AND d.usage_settled = ?", f.owner, "local", true, true).
		Scan(&rows).Error
	if err != nil || len(rows) != len(f.images) {
		t.Fatalf("task/gallery/dedup mismatch: matched=%d", len(rows))
	}
	var entries []string
	if db.Model(&storage.ChannelUsageRow{}).Where("api_key_id = ? AND result = ? AND quota_cost = 1", f.owner, "success").Pluck("entry_id", &entries).Error != nil {
		t.Fatal("usage read failed")
	}
	billed := make(map[string]bool, len(entries))
	for _, id := range entries {
		billed[id] = true
	}
	for _, row := range rows {
		if row.Rel == "" || f.images[row.IdempotencyKey] != row.Rel || row.SettleKey != "img-"+row.TaskID || !billed[row.SettleKey] {
			t.Fatal("missing image linkage or non-unique settlement")
		}
		delete(billed, row.SettleKey)
		data, err := os.ReadFile(filepath.Join(f.opts.DataDir, "images", row.Rel))
		if err != nil || !bytes.Equal(data, f.png) {
			t.Fatal("persisted image mismatch")
		}
	}
}
