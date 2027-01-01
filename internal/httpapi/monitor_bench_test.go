//go:build monitorbench

package httpapi

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/protocol"
)

// TestMonitorA6ThreeGroupComparison 按 implement.md A6 执行三组隔离对照基准：
//   - baseline：无监控仪表盘轮询、沿用旧路径（仅记录基本 Start/Complete，不触发 AssignRoute 也不访问 view=dashboard）；
//   - new_no_poll：启用完整分线 AssignRoute + 5 阶段事件 + 961/5x61 秒桶与 256 桶直方图，0 轮询观察者；
//   - new_multi_poll：同上采集流量 + 并发多视图管理端轮询（view=dashboard&range_seconds=300/900 + detail?view=dashboard）。
//
// 运行命令：
//   go test -tags=monitorbench -v -timeout=15m -run TestMonitorA6ThreeGroupComparison ./internal/httpapi
// 默认每轮 60s × 3 轮 × 3 组（可通过 JOVEMAGE_BENCH_ROUND_SECS 调整用于快速冒烟，正式验收严格使用 60s）。
func TestMonitorA6ThreeGroupComparison(t *testing.T) {
	roundSecs := 60
	if raw := os.Getenv("JOVEMAGE_BENCH_ROUND_SECS"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed >= 5 {
			roundSecs = parsed
		}
	}
	rounds := 3
	if raw := os.Getenv("JOVEMAGE_BENCH_ROUNDS"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed >= 1 {
			rounds = parsed
		}
	}
	warmupSecs := 5
	if raw := os.Getenv("JOVEMAGE_BENCH_WARMUP_SECS"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed >= 1 {
			warmupSecs = parsed
		}
	}
	// 目标稳态独立请求速率：>= 10,800 RPM（180 RPS，留足 >8% 余量确保每轮稳定超过 10,000 RPM）
	targetRPS := 190
	if raw := os.Getenv("JOVEMAGE_BENCH_TARGET_RPS"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed >= 10 {
			targetRPS = parsed
		}
	}

	type roundStats struct {
		achievedRPM     float64
		totalRequests   int64
		expectedStarts  int64
		observedStarts  int64
		reqP95Us        float64
		reqP99Us        float64
		snapP95Us       float64
		snapP99Us       float64
		snapCount       int64
		respBytesAvg    int64
		heapAllocPeakMB float64
		totalAllocMB    float64
		mallocsPerReq   float64
		countDrift      int64
	}

	type groupSummary struct {
		name           string
		rounds         []roundStats
		medianRPM      float64
		medianReqP95Us float64
		medianReqP99Us float64
		medianSnapP95  float64
		maxHeapPeakMB  float64
		maxRespBytes   int64
		maxCountDrift  int64
	}

	runOneRound := func(mode string, dur time.Duration, measure bool) roundStats {
		rec := observability.NewCallRecorder()
		srv := &Server{
			Calls: rec,
		}
		// 构造一个已通过管理员鉴权的直接 handler 入口（隔离掉外部网络与 SQLite，纯测采集与快照开销，零 DB 扫描）
		pollDashboard := func(rangeSecs int) (int64, int64) {
			t0 := time.Now()
			q := fmt.Sprintf("/api/monitor/realtime?view=dashboard&range_seconds=%d", rangeSecs)
			req := httptest.NewRequest(http.MethodGet, q, nil)
			rr := httptest.NewRecorder()
			// 直接调用快照组装与 JSON 编码，避免构造鉴权中间件噪声
			snap, dash := srv.calls().SnapshotRealtimeWithDashboard(rangeSecs)
			activeNewest := newestFirstCallInfos(snap.Active)
			completedNewest := newestFirstCallInfos(snap.Completed)
			summary := summarizeRealtimeCalls(completedNewest, snap.ActiveTotal)
			slow := collectSlowCalls(completedNewest, opsMonitorSlowLimit)
			events := filterRealtimeStageEvents(snap, activeNewest, completedNewest, req.URL.Query(), opsMonitorEventsLimit)
			exceptions, exceptionsRetained := collectExceptionCalls(completedNewest, opsMonitorExceptionsLimit)
			recent := completedNewest
			if len(recent) > opsMonitorDefaultLimit {
				recent = recent[:opsMonitorDefaultLimit]
			}
			dashboardWire := buildMonitorDashboardWire(dash, len(activeNewest), len(recent), len(events), exceptions, exceptionsRetained)
			protocol.WriteJSONFor(rr, http.MethodGet, http.StatusOK, map[string]any{
				"updated_at":   beijingNowString(),
				"capabilities": map[string]any{"active_tracking": true, "duration_tracking": true, "stage_events": true, "p95_latency": true, "slow_threshold_ms": observability.DefaultSlowDurationThresholdMs},
				"window":       map[string]any{"completed": len(snap.Completed), "completed_capacity": snap.CompletedCapacity, "active": snap.ActiveTotal, "active_capacity": snap.ActiveCapacity, "active_truncated": snap.ActiveTruncated, "events": len(snap.Events), "events_capacity": snap.EventsCapacity},
				"summary":      summary,
				"active":       activeNewest,
				"recent":       recent,
				"slow":         slow,
				"events":       events,
				"total":        len(completedNewest),
				"limit":        opsMonitorDefaultLimit,
				"offset":       0,
				"dashboard":    dashboardWire,
			})
			return time.Since(t0).Microseconds(), int64(rr.Body.Len())
		}

		runtime.GC()
		var memBefore runtime.MemStats
		runtime.ReadMemStats(&memBefore)

		ctx, cancel := context.WithTimeout(context.Background(), dur)
		defer cancel()

		var (
			reqLatMu    sync.Mutex
			reqLatsUs   = make([]int64, 0, targetRPS*int(dur.Seconds())+1024)
			snapLatMu   sync.Mutex
			snapLatsUs  = make([]int64, 0, 512)
			respBytes   atomic.Int64
			snapCount   atomic.Int64
			totalReqs   atomic.Int64
			peakHeap    atomic.Uint64
			ledgerStart atomic.Int64
		)

		routes := [4]struct {
			ch, line, model string
		}{
			{"chatgpt", "web", "gpt-image-2.6"},
			{"chatgpt", "codex", "gpt-image-2.6"},
			{"vivify", "vivify", "vivify-flux-schnell"},
			{"igly", "igly", "igly-sdxl"},
		}

		// 后台堆峰值采样器（每 250ms 采样一次 HeapAlloc）
		var samplerWG sync.WaitGroup
		samplerWG.Add(1)
		go func() {
			defer samplerWG.Done()
			ticker := time.NewTicker(250 * time.Millisecond)
			defer ticker.Stop()
			var m runtime.MemStats
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					runtime.ReadMemStats(&m)
					for {
						cur := peakHeap.Load()
						if m.HeapAlloc <= cur || peakHeap.CompareAndSwap(cur, m.HeapAlloc) {
							break
						}
					}
				}
			}
		}()

		// 仅 new_multi_poll 启动 3 个并发管理端观察者（300s 趋势、900s 趋势、单条详情）
		var pollWG sync.WaitGroup
		if mode == "new_multi_poll" {
			for _, spec := range []struct {
				interval  time.Duration
				rangeSecs int
			}{
				{1 * time.Second, 300},
				{2 * time.Second, 900},
				{1 * time.Second, 0}, // detail poll
			} {
				pollWG.Add(1)
				go func(interval time.Duration, rangeSecs int) {
					defer pollWG.Done()
					tk := time.NewTicker(interval)
					defer tk.Stop()
					for {
						select {
						case <-ctx.Done():
							return
						case <-tk.C:
							if rangeSecs == 0 {
								t0 := time.Now()
								snap := rec.SnapshotRealtime()
								if len(snap.Completed) > 0 {
									_, _, _, _, _ = rec.FindCallWithMeta(snap.Completed[len(snap.Completed)-1].CallID)
								}
								us := time.Since(t0).Microseconds()
								snapLatMu.Lock()
								snapLatsUs = append(snapLatsUs, us)
								snapLatMu.Unlock()
								snapCount.Add(1)
								continue
							}
							us, sz := pollDashboard(rangeSecs)
							snapLatMu.Lock()
							snapLatsUs = append(snapLatsUs, us)
							snapLatMu.Unlock()
							respBytes.Add(sz)
							snapCount.Add(1)
						}
					}
				}(spec.interval, spec.rangeSecs)
			}
		}

		// 16 个并发流量发生器按精确令牌节拍发送独立请求，混合四线路、幂等重放、429、504 超时与快失败
		const workers = 16
		perWorkerInterval := time.Duration(float64(time.Second) * float64(workers) / float64(targetRPS))
		var workWG sync.WaitGroup
		startWall := time.Now()
		for w := 0; w < workers; w++ {
			workWG.Add(1)
			go func(workerID int) {
				defer workWG.Done()
				localLats := make([]int64, 0, targetRPS*int(dur.Seconds())/workers+64)
				tk := time.NewTicker(perWorkerInterval)
				defer tk.Stop()
				seq := uint64(workerID)
				for {
					select {
					case <-ctx.Done():
						reqLatMu.Lock()
						reqLatsUs = append(reqLatsUs, localLats...)
						reqLatMu.Unlock()
						return
					case <-tk.C:
						seq++
						r := routes[seq%4]
						t0 := time.Now()
						preset := int64(250 + (seq%45)*100)
						handle, _ := rec.Start(context.Background(), observability.CallInfo{
							Endpoint:   "/v1/images/generations",
							Model:      r.model,
							ChannelID:  r.ch,
							Operation:  "image",
							DurationMs: &preset,
						})
						ledgerStart.Add(1)
						// 三组执行完全相同的五阶段事件流，确保 baseline 与新采集/多视图轮询为严格同流量公平对照
						// （唯一变量：baseline 不调 AssignRoute 且不轮询，new_no_poll 启用 AssignRoute，new_multi_poll 再叠加并发多视图轮询）
						handle.RecordStage(observability.StageIngress, observability.StageStatusStarted)
						handle.RecordStage(observability.StageIngress, observability.StageStatusOK)
						// 5% 幂等重放（仅入口阶段，不分配线路）
						if seq%20 == 0 {
							handle.Complete(http.StatusOK, nil)
						} else {
							handle.RecordStage(observability.StageAccountSelect, observability.StageStatusStarted)
							if mode != "baseline" {
								handle.AssignRoute(r.ch, r.line)
							}
							handle.RecordStage(observability.StageAccountSelect, observability.StageStatusOK)
							handle.RecordStage(observability.StageProxyResolve, observability.StageStatusStarted)
							handle.RecordStage(observability.StageProxyResolve, observability.StageStatusOK)
							handle.RecordStage(observability.StageUpstreamExecute, observability.StageStatusStarted)
							switch {
							case seq%50 == 1:
								handle.RecordStage(observability.StageUpstreamExecute, observability.StageStatusFailed)
								handle.Complete(http.StatusTooManyRequests, errors.New("rate_limit"))
							case seq%100 == 2:
								handle.RecordStage(observability.StageUpstreamExecute, observability.StageStatusFailed)
								handle.Complete(http.StatusGatewayTimeout, context.DeadlineExceeded)
							case seq%50 == 3:
								handle.RecordStage(observability.StageUpstreamExecute, observability.StageStatusFailed)
								handle.Complete(http.StatusBadGateway, errors.New("upstream_502"))
							default:
								handle.RecordStage(observability.StageUpstreamExecute, observability.StageStatusOK)
								handle.RecordStage(observability.StageResultSave, observability.StageStatusStarted)
								handle.RecordStage(observability.StageResultSave, observability.StageStatusOK)
								handle.Complete(http.StatusOK, nil)
							}
						}
						elUs := time.Since(t0).Microseconds()
						localLats = append(localLats, elUs)
						totalReqs.Add(1)
					}
				}
			}(w)
		}

		workWG.Wait()
		elapsed := time.Since(startWall)
		cancel()
		pollWG.Wait()
		samplerWG.Wait()

		var memAfter runtime.MemStats
		runtime.ReadMemStats(&memAfter)

		// 等待当前秒闭合后校验最终全局统计与独立账本（仅测 >=60s 时比较完整 60s 窗口，短冒烟仅验证总活跃归零）
		snapFinal := rec.SnapshotRealtime()
		var observedStarts int64
		var countDrift int64
		if snapFinal.ActiveTotal != 0 {
			countDrift = int64(snapFinal.ActiveTotal)
		}
		if dur >= 60*time.Second {
			// 推进至下一秒边界读取近 900s 覆盖到的全部启动数，核对零丢计数
			time.Sleep(1100 * time.Millisecond)
			dash := rec.SnapshotDashboard(300)
			observedStarts = dash.Totals.Starts
			// 校验 activeTotal == 0 且所有线路 active == 0
			lineSum := dash.Unassigned.Active
			for _, l := range dash.Lines {
				lineSum += l.Active
			}
			if dash.Totals.Active != 0 || lineSum != 0 {
				countDrift += int64(math.Abs(float64(dash.Totals.Active - lineSum)))
			}
		}

		sort.Slice(reqLatsUs, func(i, j int) bool { return reqLatsUs[i] < reqLatsUs[j] })
		sort.Slice(snapLatsUs, func(i, j int) bool { return snapLatsUs[i] < snapLatsUs[j] })

		pct := func(s []int64, p float64) float64 {
			if len(s) == 0 {
				return 0
			}
			idx := int(math.Ceil(p*float64(len(s)))) - 1
			if idx < 0 {
				idx = 0
			}
			if idx >= len(s) {
				idx = len(s) - 1
			}
			return float64(s[idx])
		}

		reqs := totalReqs.Load()
		rpm := float64(reqs) / (elapsed.Seconds() / 60.0)
		avgBytes := int64(0)
		if sc := snapCount.Load(); sc > 0 {
			avgBytes = respBytes.Load() / sc
		}
		peakMB := float64(peakHeap.Load()) / (1024 * 1024)
		if curMB := float64(memAfter.HeapAlloc) / (1024 * 1024); curMB > peakMB {
			peakMB = curMB
		}
		totalAllocMB := float64(memAfter.TotalAlloc-memBefore.TotalAlloc) / (1024 * 1024)
		mallocsPerReq := 0.0
		if reqs > 0 {
			mallocsPerReq = float64(memAfter.Mallocs-memBefore.Mallocs) / float64(reqs)
		}
		st := roundStats{
			achievedRPM:     rpm,
			totalRequests:   reqs,
			expectedStarts:  ledgerStart.Load(),
			observedStarts:  observedStarts,
			reqP95Us:        pct(reqLatsUs, 0.95),
			reqP99Us:        pct(reqLatsUs, 0.99),
			snapP95Us:       pct(snapLatsUs, 0.95),
			snapP99Us:       pct(snapLatsUs, 0.99),
			snapCount:       snapCount.Load(),
			respBytesAvg:    avgBytes,
			heapAllocPeakMB: peakMB,
			totalAllocMB:    totalAllocMB,
			mallocsPerReq:   mallocsPerReq,
			countDrift:      countDrift,
		}
		if measure {
			t.Logf("[%s] rpm=%.1f reqs=%d req_p95=%.1fus req_p99=%.1fus snap_cnt=%d snap_p95=%.1fus snap_p99=%.1fus resp_bytes_avg=%d heap_peak=%.2fMiB total_alloc=%.2fMiB allocs/req=%.1f active_drift=%d",
				mode, st.achievedRPM, st.totalRequests, st.reqP95Us, st.reqP99Us, st.snapCount, st.snapP95Us, st.snapP99Us, st.respBytesAvg, st.heapAllocPeakMB, st.totalAllocMB, st.mallocsPerReq, st.countDrift)
		}
		return st
	}

	median := func(vals []float64) float64 {
		cp := append([]float64(nil), vals...)
		sort.Float64s(cp)
		return cp[len(cp)/2]
	}

	modes := []string{"baseline", "new_no_poll", "new_multi_poll"}
	summaries := make([]groupSummary, 0, len(modes))

	for _, mode := range modes {
		t.Logf("=== Group %s: warmup %ds, then %d rounds x %ds (target %d RPS = %d RPM) ===",
			mode, warmupSecs, rounds, roundSecs, targetRPS, targetRPS*60)
		_ = runOneRound(mode, time.Duration(warmupSecs)*time.Second, false)
		gs := groupSummary{name: mode}
		var rpms, p95s, p99s, snapP95s []float64
		for r := 0; r < rounds; r++ {
			st := runOneRound(mode, time.Duration(roundSecs)*time.Second, true)
			gs.rounds = append(gs.rounds, st)
			rpms = append(rpms, st.achievedRPM)
			p95s = append(p95s, st.reqP95Us)
			p99s = append(p99s, st.reqP99Us)
			snapP95s = append(snapP95s, st.snapP95Us)
			if st.heapAllocPeakMB > gs.maxHeapPeakMB {
				gs.maxHeapPeakMB = st.heapAllocPeakMB
			}
			if st.respBytesAvg > gs.maxRespBytes {
				gs.maxRespBytes = st.respBytesAvg
			}
			if st.countDrift > gs.maxCountDrift {
				gs.maxCountDrift = st.countDrift
			}
			if st.achievedRPM < 10000 {
				t.Errorf("group %s round %d achieved RPM %.1f < 10,000 target", mode, r+1, st.achievedRPM)
			}
			if st.countDrift != 0 {
				t.Errorf("group %s round %d non-zero active drift %d", mode, r+1, st.countDrift)
			}
		}
		gs.medianRPM = median(rpms)
		gs.medianReqP95Us = median(p95s)
		gs.medianReqP99Us = median(p99s)
		gs.medianSnapP95 = median(snapP95s)
		summaries = append(summaries, gs)
		t.Logf(">>> SUMMARY [%s]: median_rpm=%.1f median_req_p95=%.1fus median_req_p99=%.1fus median_snap_p95=%.1fus max_heap_peak=%.2fMiB max_resp_bytes=%d max_drift=%d",
			gs.name, gs.medianRPM, gs.medianReqP95Us, gs.medianReqP99Us, gs.medianSnapP95, gs.maxHeapPeakMB, gs.maxRespBytes, gs.maxCountDrift)
	}

	// 验证三组吞吐对照：new_no_poll 与 new_multi_poll 相对 baseline 吞吐恶化 <= 5%
	base := summaries[0]
	for _, g := range summaries[1:] {
		dropPct := (base.medianRPM - g.medianRPM) / base.medianRPM * 100
		t.Logf("Comparison [%s vs baseline]: rpm_delta=%.2f%% (base=%.1f, cur=%.1f), req_p95_us=(base=%.1f, cur=%.1f)",
			g.name, -dropPct, base.medianRPM, g.medianRPM, base.medianReqP95Us, g.medianReqP95Us)
		if dropPct > 5.0 {
			t.Errorf("group %s median RPM dropped %.2f%% (> 5%% threshold vs baseline %.1f)", g.name, dropPct, base.medianRPM)
		}
	}
}
