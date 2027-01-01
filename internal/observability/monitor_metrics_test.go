package observability

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"sync"
	"testing"
	"time"
	"unsafe"
)

func TestMonitorMetricsStaticSizeUnder4MiB(t *testing.T) {
	t.Parallel()
	const maxResidentBytes = 4 * 1024 * 1024

	metricsBytes := unsafe.Sizeof(monitorMetrics{})
	histBytes := unsafe.Sizeof(Histogram256{})
	globalBucketBytes := unsafe.Sizeof(globalSecBucket{})
	routeBucketBytes := unsafe.Sizeof(routeSecBucket{})

	t.Logf("static sizes: monitorMetrics=%d B (%.2f MiB), globalSecBucket=%d B (x%d), routeSecBucket=%d B (x%d), Histogram256=%d B",
		metricsBytes, float64(metricsBytes)/(1024*1024),
		globalBucketBytes, globalBucketSlots,
		routeBucketBytes, RouteCount*routeBucketSlots,
		histBytes,
	)

	if metricsBytes >= maxResidentBytes {
		t.Fatalf("monitorMetrics static size %d bytes exceeds 4 MiB budget (%d bytes)", metricsBytes, maxResidentBytes)
	}
}

func TestRouteNormalizationAndControlledEnum(t *testing.T) {
	t.Parallel()
	cases := []struct {
		ch       string
		line     string
		wantIdx  int
		wantLine string
		wantKey  string
	}{
		{"chatgpt", "web", RouteChatGPTWeb, "web", "chatgpt:web"},
		{"  ChatGPT ", "  WEB ", RouteChatGPTWeb, "web", "chatgpt:web"},
		{"chatgpt", "codex", RouteChatGPTCodex, "codex", "chatgpt:codex"},
		{"CHATGPT", "CoDeX", RouteChatGPTCodex, "codex", "chatgpt:codex"},
		{"vivify", "vivify", RouteVivify, "vivify", "vivify:vivify"},
		{"igly", "igly", RouteIgly, "igly", "igly:igly"},
		// 严禁按模型名猜测或接受非法/历史渠道组合
		{"chatgpt", "", RouteUnassigned, "", "unassigned"},
		{"", "web", RouteUnassigned, "", "unassigned"},
		{"chatgpt", "vivify", RouteUnassigned, "", "unassigned"},
		{"vivify", "web", RouteUnassigned, "", "unassigned"},
		{"igly", "codex", RouteUnassigned, "", "unassigned"},
		{"firefly", "firefly", RouteUnassigned, "", "unassigned"},
		{"gptimage2", "web", RouteUnassigned, "", "unassigned"},
		{"elss", "elss", RouteUnassigned, "", "unassigned"},
		{"tokshub", "tokshub", RouteUnassigned, "", "unassigned"},
		{"gpt-image-2.6", "web", RouteUnassigned, "", "unassigned"},
	}

	for _, tc := range cases {
		gotIdx := ResolveRouteIndex(tc.ch, tc.line)
		if gotIdx != tc.wantIdx {
			t.Fatalf("ResolveRouteIndex(%q, %q) = %d, want %d", tc.ch, tc.line, gotIdx, tc.wantIdx)
		}
		gotLine := NormalizeLineID(tc.ch, tc.line)
		if gotLine != tc.wantLine {
			t.Fatalf("NormalizeLineID(%q, %q) = %q, want %q", tc.ch, tc.line, gotLine, tc.wantLine)
		}
		meta := RouteMetaByIndex(gotIdx)
		if meta.Key != tc.wantKey {
			t.Fatalf("RouteMetaByIndex(%d).Key = %q, want %q", gotIdx, meta.Key, tc.wantKey)
		}
	}

	if RouteMetaByIndex(-1).Index != RouteUnassigned || RouteMetaByIndex(99).Index != RouteUnassigned {
		t.Fatalf("out-of-range RouteMetaByIndex must fall back to RouteUnassigned")
	}
}

func TestHistogram256TableBinningMergeSubP95AndSaturation(t *testing.T) {
	t.Parallel()

	// 1. 验证离线预计算表与 ceil(2^(k/12)) 严格一致且单调递增。
	var expected [HistogramOverflowBucket]int64
	expected[0] = 0
	idx := 1
	for k := 0; idx < HistogramOverflowBucket; k++ {
		v := int64(math.Ceil(math.Exp2(float64(k) / 12.0)))
		if v > expected[idx-1] {
			expected[idx] = v
			idx++
		}
	}
	for i := 0; i < HistogramOverflowBucket; i++ {
		if histUpperBounds[i] != expected[i] {
			t.Fatalf("histUpperBounds[%d] = %d, want %d", i, histUpperBounds[i], expected[i])
		}
		if i > 0 && histUpperBounds[i] <= histUpperBounds[i-1] {
			t.Fatalf("histUpperBounds not strictly increasing at %d: %d <= %d", i, histUpperBounds[i], histUpperBounds[i-1])
		}
	}

	// 2. 空直方图与负值忽略。
	var h Histogram256
	h.Add(-1)
	h.Add(-999)
	if h.Count() != 0 {
		t.Fatalf("negative samples must be ignored, got count=%d", h.Count())
	}
	if _, _, _, _, ok := h.P95(); ok {
		t.Fatalf("empty histogram P95 must return ok=false")
	}

	// 3. 精确 0ms 桶。
	h.Add(0)
	p95, lower, overflow, degraded, ok := h.P95()
	if !ok || p95 != 0 || lower != 0 || overflow || degraded {
		t.Fatalf("0ms P95 mismatch: p95=%d lower=%d overflow=%v degraded=%v ok=%v", p95, lower, overflow, degraded, ok)
	}

	// 4. 边界桶 1ms、18ms、19ms、254 号最大正常桶与 255 号溢出桶。
	maxNormal := histUpperBounds[HistogramOverflowBucket-1]
	if histBucketIndex(0) != 0 || histBucketIndex(1) != 1 || histBucketIndex(18) != 18 || histBucketIndex(19) != 19 {
		t.Fatalf("low bucket indices unexpected: 0->%d 1->%d 18->%d 19->%d",
			histBucketIndex(0), histBucketIndex(1), histBucketIndex(18), histBucketIndex(19))
	}
	if histBucketIndex(maxNormal) != HistogramOverflowBucket-1 {
		t.Fatalf("maxNormal %d bucket = %d, want %d", maxNormal, histBucketIndex(maxNormal), HistogramOverflowBucket-1)
	}
	if histBucketIndex(maxNormal+1) != HistogramOverflowBucket {
		t.Fatalf("overflow %d bucket = %d, want %d", maxNormal+1, histBucketIndex(maxNormal+1), HistogramOverflowBucket)
	}

	var hOver Histogram256
	for i := 0; i < 19; i++ {
		hOver.Add(100)
	}
	hOver.Add(maxNormal + 12345) // 第 20/20 -> ceil(0.95*20)=19 仍在 100ms
	p95, lower, overflow, _, ok = hOver.P95()
	if !ok || overflow || lower > 100 || p95 < 100 {
		t.Fatalf("19/20 in 100ms bucket should not overflow: p95=%d lower=%d overflow=%v ok=%v", p95, lower, overflow, ok)
	}
	hOver.Add(maxNormal + 54321) // 第 21 样本，ceil(0.95*21)=20 -> 命中溢出桶
	p95, lower, overflow, _, ok = hOver.P95()
	wantOverLower := maxNormal + 1
	if !ok || !overflow || lower != wantOverLower || p95 != wantOverLower {
		t.Fatalf("overflow P95 mismatch: p95=%d lower=%d overflow=%v ok=%v want=%d", p95, lower, overflow, ok, wantOverLower)
	}

	// 5. Merge 与 Sub 互逆性。
	var a, b Histogram256
	for _, v := range []int64{0, 1, 15, 250, 1200, 15000, 120000} {
		a.Add(v)
	}
	for _, v := range []int64{5, 100, 800, 5000, 20000} {
		b.Add(v)
	}
	var merged Histogram256
	merged.Merge(&a)
	merged.Merge(&b)
	if merged.Count() != a.Count()+b.Count() {
		t.Fatalf("merged count = %d, want %d", merged.Count(), a.Count()+b.Count())
	}
	merged.Sub(&b)
	if merged != a {
		t.Fatalf("Merge followed by Sub did not restore original histogram")
	}

	// 6. uint32 饱和保护（绝不回绕）与下溢降级标记。
	var sat Histogram256
	b100 := histBucketIndex(100)
	sat.counts[b100] = math.MaxUint32
	sat.Add(100)
	if sat.counts[b100] != math.MaxUint32 || !sat.Degraded() {
		t.Fatalf("Add saturation failed: count=%d degraded=%v", sat.counts[b100], sat.Degraded())
	}
	var satMerge Histogram256
	satMerge.counts[b100] = math.MaxUint32 - 2
	var inc Histogram256
	inc.counts[b100] = 5
	satMerge.Merge(&inc)
	if satMerge.counts[b100] != math.MaxUint32 || !satMerge.Degraded() {
		t.Fatalf("Merge saturation failed: count=%d degraded=%v", satMerge.counts[b100], satMerge.Degraded())
	}
	_, _, _, deg, ok := satMerge.P95()
	if !ok || !deg {
		t.Fatalf("saturated P95 must report degraded=true, ok=%v degraded=%v", ok, deg)
	}

	var under Histogram256
	under.Add(100)
	under.Sub(&inc) // 1 - 5 -> 归零且 degraded=true
	if under.counts[b100] != 0 || !under.Degraded() {
		t.Fatalf("Sub underflow protection failed: count=%d degraded=%v", under.counts[b100], under.Degraded())
	}
}

func TestDashboardCoverageNoExtrapolationAndIdle(t *testing.T) {
	t.Parallel()
	recorder := NewCallRecorder()
	base := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	now := base
	recorder.SetClock(func() time.Time { return now })

	// T0+0s：刚启动，覆盖 0 秒，不外推 RPM/RPS。
	s0 := recorder.SnapshotDashboard(300)
	if s0.CoverageSeconds != 0 || s0.Complete || s0.Totals.RPM != nil || s0.Totals.RPS != nil {
		t.Fatalf("t=0 snapshot should be incomplete with nil RPM/RPS: %+v", s0)
	}
	if len(s0.Series) != 61 {
		t.Fatalf("300s series len = %d, want 61", len(s0.Series))
	}
	for i := 0; i < 60; i++ {
		if s0.Series[i].Covered || s0.Series[i].Active != nil || s0.Series[i].RPM != nil || s0.Series[i].P95DurationMs != nil {
			t.Fatalf("series[%d] before origin must have nil active/rpm/p95: %+v", i, s0.Series[i])
		}
	}
	if s0.Series[60].Covered || s0.Series[60].Active == nil || *s0.Series[60].Active != 0 || s0.Series[60].RPM != nil {
		t.Fatalf("series[60] at origin mismatch: %+v", s0.Series[60])
	}

	// 在 [T0, T0+30s) 内写入 10 次调用并全部分线到 chatgpt:web 完成。
	for i := 0; i < 10; i++ {
		now = base.Add(time.Duration(i*3) * time.Second)
		h, _ := recorder.Start(context.Background(), CallInfo{CallID: fmt.Sprintf("warm-%d", i), Endpoint: "/v1/images/generations"})
		h.AssignRoute("chatgpt", "web")
		now = now.Add(200 * time.Millisecond)
		h.Complete(http.StatusOK, nil)
	}

	// T0+30s：覆盖 30 秒 < 60，Totals.Starts=10，绝不能外推成 20 RPM！
	now = base.Add(30 * time.Second)
	s30 := recorder.SnapshotDashboard(300)
	if s30.CoverageSeconds != 30 || s30.Complete {
		t.Fatalf("t=30 coverage=%d complete=%v, want 30/false", s30.CoverageSeconds, s30.Complete)
	}
	if s30.Totals.Starts != 10 || s30.Totals.RPM != nil || s30.Totals.RPS != nil {
		t.Fatalf("t=30 must report starts=10 with nil RPM/RPS: %+v", s30.Totals)
	}
	if s30.Lines[0].Assigned != 10 || s30.Lines[0].AssignedRPM != nil {
		t.Fatalf("t=30 line assigned=10 must keep nil AssignedRPM: %+v", s30.Lines[0])
	}

	// T0+59s：仍不足 60 秒。
	now = base.Add(59 * time.Second)
	s59 := recorder.SnapshotDashboard(300)
	if s59.CoverageSeconds != 59 || s59.Complete || s59.Totals.RPM != nil {
		t.Fatalf("t=59 must still be incomplete: cov=%d complete=%v rpm=%v", s59.CoverageSeconds, s59.Complete, s59.Totals.RPM)
	}

	// T0+60s：满 60 秒，首次闭合。
	now = base.Add(60 * time.Second)
	s60 := recorder.SnapshotDashboard(300)
	if s60.CoverageSeconds != 60 || !s60.Complete {
		t.Fatalf("t=60 must be complete: cov=%d complete=%v", s60.CoverageSeconds, s60.Complete)
	}
	if s60.Totals.RPM == nil || *s60.Totals.RPM != 10 || s60.Totals.RPS == nil || *s60.Totals.RPS != 0.17 {
		t.Fatalf("t=60 RPM/RPS mismatch: %+v", s60.Totals)
	}
	if s60.Lines[0].AssignedRPM == nil || *s60.Lines[0].AssignedRPM != 10 {
		t.Fatalf("t=60 chatgpt:web AssignedRPM mismatch: %+v", s60.Lines[0])
	}
	if s60.Series[59].Covered || !s60.Series[60].Covered || s60.Series[60].RPM == nil || *s60.Series[60].RPM != 10 {
		t.Fatalf("t=60 series boundary coverage mismatch: p59=%+v p60=%+v", s60.Series[59], s60.Series[60])
	}

	// T0+120s：完全空闲 60 秒，应报 0 吞吐、0 并发、nil 成功率与 nil 耗时，且保留 4 条规范线路。
	now = base.Add(120 * time.Second)
	sIdle := recorder.SnapshotDashboard(300)
	if !sIdle.Complete || sIdle.Totals.RPM == nil || *sIdle.Totals.RPM != 0 || sIdle.Totals.Active != 0 {
		t.Fatalf("idle totals mismatch: %+v", sIdle.Totals)
	}
	if sIdle.Totals.SuccessRate != nil || sIdle.Totals.AvgDurationMs != nil || sIdle.Totals.P95DurationMs != nil {
		t.Fatalf("idle empty-sample rates/latency must be nil: %+v", sIdle.Totals)
	}
	if len(sIdle.Lines) != 4 {
		t.Fatalf("idle lines len = %d, want 4", len(sIdle.Lines))
	}
}

func TestDashboardSeries300sAnd900sConcurrencyReverseAnd5sBuckets(t *testing.T) {
	t.Parallel()
	recorder := NewCallRecorder()
	base := time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
	now := base
	recorder.SetClock(func() time.Time { return now })

	// 推进 970 秒（跨越 961 槽回绕），并维护独立逐秒账本。
	const totalSec = 970
	type secTruth struct {
		starts      int64
		failed      int64
		rateLimited int64
		activeDelta int64
		durations   []int64
	}
	truth := make([]secTruth, totalSec+1)
	type pendingCall struct {
		completeSec int
		status      int
		h           *StartedCall
	}
	var pending []pendingCall

	for s := 0; s <= totalSec; s++ {
		now = base.Add(time.Duration(s) * time.Second)

		// 先完成到期调用
		nextPending := pending[:0]
		for _, p := range pending {
			if p.completeSec == s {
				durMs := int64(s)*1000 - p.h.startedMono.Sub(base).Milliseconds()
				p.h.Complete(p.status, nil)
				truth[s].activeDelta--
				truth[s].durations = append(truth[s].durations, durMs)
				switch {
				case p.status == http.StatusTooManyRequests:
					truth[s].rateLimited++
				case p.status >= 400:
					truth[s].failed++
				}
			} else {
				nextPending = append(nextPending, p)
			}
		}
		pending = nextPending

		// 每秒启动 2~4 个调用，包含跨秒执行（0s/2s/6s 后完成）以及在当前未闭合秒 T=970 的新调用！
		nStarts := 2 + (s % 3)
		for k := 0; k < nStarts; k++ {
			h, _ := recorder.Start(context.Background(), CallInfo{
				CallID:   fmt.Sprintf("s%d-k%d", s, k),
				Endpoint: "/v1/images/generations",
			})
			truth[s].starts++
			truth[s].activeDelta++

			if k == 0 {
				h.AssignRoute("chatgpt", "web")
			} else if k == 1 {
				h.AssignRoute("vivify", "vivify")
			}

			span := 0
			if k == 1 {
				span = 2
			} else if k == 2 {
				span = 6
			}
			status := http.StatusOK
			if (s+k)%11 == 0 {
				status = http.StatusTooManyRequests
			} else if (s+k)%13 == 0 {
				status = http.StatusBadGateway
			}

			if span == 0 {
				now = base.Add(time.Duration(s)*time.Second + time.Duration(100+k*50)*time.Millisecond)
				h.Complete(status, nil)
				truth[s].activeDelta--
				truth[s].durations = append(truth[s].durations, int64(100+k*50))
				if status == http.StatusTooManyRequests {
					truth[s].rateLimited++
				} else if status >= 400 {
					truth[s].failed++
				}
			} else {
				pending = append(pending, pendingCall{completeSec: s + span, status: status, h: h})
			}
		}
	}

	// 计算每个边界时刻 t ∈ [0..totalSec] 的真实并发 activeBeforeSec[t]（[0, t) 净增量之和）。
	activeAtSec := make([]int64, totalSec+1)
	var running int64
	for s := 0; s <= totalSec; s++ {
		activeAtSec[s] = running
		running += truth[s].activeDelta
	}

	// 验证默认参数回落为 300s，以及 300s(61点) 与 900s(181点) 全点精确对账。
	if fallback := recorder.SnapshotDashboard(123); fallback.RangeSeconds != 300 || len(fallback.Series) != 61 {
		t.Fatalf("invalid rangeSeconds fallback mismatch: range=%d len=%d", fallback.RangeSeconds, len(fallback.Series))
	}

	for _, rSec := range []int{300, 900} {
		snap := recorder.SnapshotDashboard(rSec)
		wantPoints := rSec/5 + 1
		if len(snap.Series) != wantPoints {
			t.Fatalf("range=%d points=%d, want %d", rSec, len(snap.Series), wantPoints)
		}
		if snap.Totals.Active != int64(len(pending)) {
			t.Fatalf("range=%d live active=%d, want %d", rSec, snap.Totals.Active, len(pending))
		}

		for p, pt := range snap.Series {
			relSec := int(pt.TimestampSec - base.UTC().Unix())
			wantRel := totalSec - rSec + p*5
			if relSec != wantRel {
				t.Fatalf("range=%d point[%d] relSec=%d, want %d", rSec, p, relSec, wantRel)
			}
			if !pt.Covered {
				t.Fatalf("range=%d point[%d] relSec=%d expected covered=true", rSec, p, relSec)
			}
			if pt.Active == nil || *pt.Active != activeAtSec[relSec] {
				t.Fatalf("range=%d point[%d] relSec=%d active=%v, want %d", rSec, p, relSec, pt.Active, activeAtSec[relSec])
			}

			var wantRPM, wantFailed5s, wantRL5s int64
			var winDurs []int64
			for s := relSec - 60; s < relSec; s++ {
				wantRPM += truth[s].starts
				winDurs = append(winDurs, truth[s].durations...)
			}
			for s := relSec - 5; s < relSec; s++ {
				wantFailed5s += truth[s].failed
				wantRL5s += truth[s].rateLimited
			}
			if pt.RPM == nil || *pt.RPM != wantRPM {
				t.Fatalf("range=%d point[%d] relSec=%d rpm=%v, want %d", rSec, p, relSec, pt.RPM, wantRPM)
			}
			if pt.Failed5s != wantFailed5s || pt.RateLimited5s != wantRL5s {
				t.Fatalf("range=%d point[%d] relSec=%d failed5s=%d/%d rl5s=%d/%d",
					rSec, p, relSec, pt.Failed5s, wantFailed5s, pt.RateLimited5s, wantRL5s)
			}
			exactP95 := exactSortedP95(winDurs)
			if pt.P95DurationMs == nil || pt.P95LowerMs == nil {
				t.Fatalf("range=%d point[%d] expected non-nil P95", rSec, p)
			}
			if exactP95 < *pt.P95LowerMs || exactP95 > *pt.P95DurationMs {
				t.Fatalf("range=%d point[%d] exactP95=%d not bracketed by [%d, %d]",
					rSec, p, exactP95, *pt.P95LowerMs, *pt.P95DurationMs)
			}
		}
	}
}

func TestDashboardLongGapNoStaleAliasing(t *testing.T) {
	t.Parallel()
	recorder := NewCallRecorder()
	base := time.Date(2026, 12, 31, 1, 0, 0, 0, time.UTC)
	now := base
	recorder.SetClock(func() time.Time { return now })

	// 写入 120 秒流量并保留 2 个长期在途调用。
	for s := 0; s < 120; s++ {
		now = base.Add(time.Duration(s) * time.Second)
		h, _ := recorder.Start(context.Background(), CallInfo{CallID: fmt.Sprintf("pre-%d", s), Endpoint: "/v1/images/generations"})
		h.AssignRoute("chatgpt", "codex")
		now = now.Add(250 * time.Millisecond)
		h.Complete(http.StatusInternalServerError, errors.New("err"))
	}
	inFlight1, _ := recorder.Start(context.Background(), CallInfo{CallID: "long-inflight-1", Endpoint: "/v1/images/generations"})
	inFlight1.AssignRoute("chatgpt", "web")
	_, _ = recorder.Start(context.Background(), CallInfo{CallID: "long-inflight-2", Endpoint: "/v1/images/generations"})

	// 向前跨越 2 小时（7200 秒，远超 961 槽与 61 槽回绕周期）。
	now = base.Add(2 * time.Hour)
	snap := recorder.SnapshotDashboard(900)
	if !snap.Complete || snap.CoverageSeconds != 60 || snap.ClockReset {
		t.Fatalf("long gap should stay complete without clock reset: cov=%d complete=%v reset=%v",
			snap.CoverageSeconds, snap.Complete, snap.ClockReset)
	}
	if snap.Totals.Starts != 0 || snap.Totals.Completed != 0 || snap.Totals.Active != 2 {
		t.Fatalf("long gap totals mismatch: %+v", snap.Totals)
	}
	if snap.Lines[0].Active != 1 || snap.Unassigned.Active != 1 {
		t.Fatalf("long gap active split mismatch: web=%d unassigned=%d", snap.Lines[0].Active, snap.Unassigned.Active)
	}
	for i, pt := range snap.Series {
		if !pt.Covered || pt.RPM == nil || *pt.RPM != 0 || pt.P95DurationMs != nil || pt.Failed5s != 0 || pt.RateLimited5s != 0 {
			t.Fatalf("long gap stale data leaked at point %d: %+v", i, pt)
		}
		if pt.Active == nil || *pt.Active != 2 {
			t.Fatalf("long gap point %d active=%v, want 2", i, pt.Active)
		}
	}
}

func TestDashboardClockRollbackPreservesInFlightAndRealClockDrift(t *testing.T) {
	t.Parallel()
	recorder := NewCallRecorder()
	base := time.Date(2026, 12, 31, 4, 0, 0, 0, time.UTC)
	now := base
	recorder.SetClock(func() time.Time { return now })

	for s := 0; s < 100; s++ {
		now = base.Add(time.Duration(s) * time.Second)
		h, _ := recorder.Start(context.Background(), CallInfo{CallID: fmt.Sprintf("rb-%d", s), Endpoint: "/v1/images/generations"})
		h.AssignRoute("igly", "igly")
		h.Complete(http.StatusOK, nil)
	}
	// 启动 3 个在途调用（未分线、chatgpt:web、vivify）。
	now = base.Add(100 * time.Second)
	hUnassigned, _ := recorder.Start(context.Background(), CallInfo{CallID: "keep-unassigned", Endpoint: "/v1/images/generations"})
	hWeb, _ := recorder.Start(context.Background(), CallInfo{CallID: "keep-web", Endpoint: "/v1/images/generations"})
	hWeb.AssignRoute("chatgpt", "web")
	hViv, _ := recorder.Start(context.Background(), CallInfo{CallID: "keep-viv", Endpoint: "/v1/images/generations"})
	hViv.AssignRoute("vivify", "vivify")
	_ = hUnassigned
	_ = hViv

	// 时钟回拨 30 秒至 T0+70s：必须清空时间桶、标记 clockReset、重置 origin，但完整保留 3 个在途调用！
	now = base.Add(70 * time.Second)
	afterRollback := recorder.SnapshotDashboard(300)
	if !afterRollback.ClockReset || afterRollback.CoverageSeconds != 0 || afterRollback.Complete {
		t.Fatalf("rollback metadata mismatch: reset=%v cov=%d complete=%v",
			afterRollback.ClockReset, afterRollback.CoverageSeconds, afterRollback.Complete)
	}
	if afterRollback.Totals.Starts != 0 || afterRollback.Totals.Completed != 0 {
		t.Fatalf("rollback must clear time buckets: %+v", afterRollback.Totals)
	}
	if afterRollback.Totals.Active != 3 || afterRollback.Unassigned.Active != 1 ||
		afterRollback.Lines[0].Active != 1 || afterRollback.Lines[2].Active != 1 {
		t.Fatalf("rollback must preserve active counts: totals=%d unassigned=%d web=%d viv=%d",
			afterRollback.Totals.Active, afterRollback.Unassigned.Active, afterRollback.Lines[0].Active, afterRollback.Lines[2].Active)
	}
	if afterRollback.Series[60].Active == nil || *afterRollback.Series[60].Active != 3 || afterRollback.Series[59].Active != nil {
		t.Fatalf("rollback series active boundary mismatch: p59=%+v p60=%+v", afterRollback.Series[59], afterRollback.Series[60])
	}

	// 回拨后在 T0+72s 完成 hWeb，于 T0+75s 核对并发逆推：t=70 应为 3，t=75 应为 2。
	now = base.Add(72 * time.Second)
	hWeb.Complete(http.StatusOK, nil)
	now = base.Add(75 * time.Second)
	afterDone := recorder.SnapshotDashboard(300)
	if afterDone.Totals.Active != 2 || afterDone.Lines[0].Active != 0 {
		t.Fatalf("post-rollback completion active mismatch: total=%d web=%d", afterDone.Totals.Active, afterDone.Lines[0].Active)
	}
	if afterDone.Series[59].Active == nil || *afterDone.Series[59].Active != 3 {
		t.Fatalf("post-rollback reverse active at t=70 = %v, want 3", afterDone.Series[59].Active)
	}
	if afterDone.Series[60].Active == nil || *afterDone.Series[60].Active != 2 {
		t.Fatalf("post-rollback reverse active at t=75 = %v, want 2", afterDone.Series[60].Active)
	}

	// 推进越过 300s + 60s（T_jump + 359s 仍为 true，T_jump + 360s 自动归 false；900s 视图仍为 true 直到 T_jump + 960s）。
	jumpOrigin := base.Add(70 * time.Second)
	now = jumpOrigin.Add(359 * time.Second)
	before300Heal := recorder.SnapshotDashboard(300)
	if !before300Heal.ClockReset || before300Heal.Series[0].Covered {
		t.Fatalf("at jump+359s 300s view must still report clock_reset=true and series[0].covered=false: reset=%v s0=%+v",
			before300Heal.ClockReset, before300Heal.Series[0])
	}

	now = jumpOrigin.Add(360 * time.Second)
	after300Heal := recorder.SnapshotDashboard(300)
	if after300Heal.ClockReset || !after300Heal.Series[0].Covered {
		t.Fatalf("at jump+360s 300s view must auto-clear clock_reset=false and cover series[0]: reset=%v s0=%+v",
			after300Heal.ClockReset, after300Heal.Series[0])
	}
	still900Reset := recorder.SnapshotDashboard(900)
	if !still900Reset.ClockReset || still900Reset.Series[0].Covered {
		t.Fatalf("at jump+360s 900s view still spans jump origin and must keep clock_reset=true: reset=%v s0=%+v",
			still900Reset.ClockReset, still900Reset.Series[0])
	}

	now = jumpOrigin.Add(959 * time.Second)
	before900Heal := recorder.SnapshotDashboard(900)
	if !before900Heal.ClockReset || before900Heal.Series[0].Covered {
		t.Fatalf("at jump+959s 900s view must still report clock_reset=true: reset=%v s0=%+v",
			before900Heal.ClockReset, before900Heal.Series[0])
	}

	now = jumpOrigin.Add(960 * time.Second)
	after900Heal := recorder.SnapshotDashboard(900)
	if after900Heal.ClockReset || !after900Heal.Series[0].Covered {
		t.Fatalf("at jump+960s 900s view must auto-clear clock_reset=false and cover series[0]: reset=%v s0=%+v",
			after900Heal.ClockReset, after900Heal.Series[0])
	}

	// 验证真实时钟路径（fakeClock=false）：多天平滑小频差（每 60s 重锚间隔内偏移 <=2s）绝不误清桶。
	driftStart := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	mPos := newMonitorMetrics(driftStart)
	posWall := driftStart
	// 连续模拟 3 天（8640 步 × 30s = 72 小时），每 30s 单调步长墙钟额外快 +1s（每 60s 重锚间隔累计 +2s，总漂移 +8640s）。
	for step := 1; step <= 8640; step++ {
		prevSec := posWall.UTC().Unix()
		mPos.globalBucket(prevSec).starts = 7
		posWall = posWall.Add(31 * time.Second)
		// 将 lastCheckMono 前移 +1s，模拟本次 30s 单调间隔内墙钟前进 31s（deltaWall-deltaMono 累积 +1s）。
		mPos.lastCheckMono = mPos.lastCheckMono.Add(1 * time.Second)
		mPos.checkClockLocked(posWall, false)
		if mPos.clockReset {
			t.Fatalf("smooth positive crystal drift falsely triggered clockReset at step=%d", step)
		}
		if mPos.originWallSec != driftStart.UTC().Unix() {
			t.Fatalf("smooth positive drift altered originWallSec at step=%d: got=%d want=%d", step, mPos.originWallSec, driftStart.UTC().Unix())
		}
		if got := mPos.globalBucket(prevSec).starts; got != 7 {
			t.Fatalf("smooth positive drift cleared bucket at step=%d: starts=%d want=7", step, got)
		}
	}
	if mPos.lastCheckWallSec == driftStart.UTC().Unix() {
		t.Fatalf("expected checkpoint to re-anchor during multi-day positive drift")
	}

	// 负向小频差：连续 2 天（2880 步 × 60s = 48 小时），每 60s 单调步长墙钟走 59s（-1s/min，总漂移 -2880s）同样绝不误清桶。
	mNeg := newMonitorMetrics(driftStart)
	negWall := driftStart
	for step := 1; step <= 2880; step++ {
		prevSec := negWall.UTC().Unix()
		mNeg.globalBucket(prevSec).starts = 9
		negWall = negWall.Add(59 * time.Second)
		// 将 lastCheckMono 回退 1s，模拟 60s 单调间隔内墙钟前进 59s（deltaWall=59, deltaMono=60, diff=-1）。
		mNeg.lastCheckMono = mNeg.lastCheckMono.Add(-1 * time.Second)
		mNeg.checkClockLocked(negWall, false)
		if mNeg.clockReset {
			t.Fatalf("smooth negative crystal drift falsely triggered clockReset at step=%d", step)
		}
		if got := mNeg.globalBucket(prevSec).starts; got != 9 {
			t.Fatalf("smooth negative drift cleared bucket at step=%d: starts=%d want=9", step, got)
		}
	}

	// 直接验证真实时钟路径（fakeClock=false）大跳变（正向 +10s 与负向 -10s 偏离）仍触发 clockReset 并清桶。
	realAnchor := time.Date(2026, 12, 31, 6, 0, 0, 0, time.UTC)
	mJumpPos := newMonitorMetrics(realAnchor)
	mJumpPos.globalBucket(realAnchor.UTC().Unix()).starts = 42
	// 构造 deltaWall=+10s 而 deltaMono=0s 的正向墙钟突跳。
	mJumpPos.lastCheckWallSec = realAnchor.UTC().Unix() - 10
	mJumpPos.lastCheckMono = realAnchor
	mJumpPos.checkClockLocked(realAnchor, false)
	if !mJumpPos.clockReset || mJumpPos.globalBucket(realAnchor.UTC().Unix()).starts != 0 {
		t.Fatalf("real-clock +10s jump must trigger clockReset and clear buckets")
	}

	mJumpNeg := newMonitorMetrics(realAnchor)
	mJumpNeg.globalBucket(realAnchor.UTC().Unix()).starts = 33
	// 构造墙钟停滞（deltaWall=0s）而单调时钟推进 +10s（diff=-10s < -5s）。
	mJumpNeg.lastCheckWallSec = realAnchor.UTC().Unix()
	mJumpNeg.lastCheckMono = realAnchor.Add(-10 * time.Second)
	mJumpNeg.checkClockLocked(realAnchor, false)
	if !mJumpNeg.clockReset || mJumpNeg.globalBucket(realAnchor.UTC().Unix()).starts != 0 {
		t.Fatalf("real-clock -10s delta must trigger clockReset and clear buckets")
	}
}

func TestDashboardResetEpochIsolationAndStaleHandles(t *testing.T) {
	t.Parallel()
	r1 := NewCallRecorder()
	r2 := NewCallRecorder()
	if r1.EpochString() == "" || r1.EpochString() == r2.EpochString() {
		t.Fatalf("separate recorder instances (restart) must have distinct opaque epochs: %q vs %q", r1.EpochString(), r2.EpochString())
	}

	base := time.Date(2026, 12, 31, 8, 0, 0, 0, time.UTC)
	now := base
	r1.SetClock(func() time.Time { return now })

	staleUnassigned, _ := r1.Start(context.Background(), CallInfo{CallID: "stale-u", Endpoint: "/v1/images/generations"})
	staleAssigned, _ := r1.Start(context.Background(), CallInfo{CallID: "stale-a", Endpoint: "/v1/images/generations"})
	staleAssigned.AssignRoute("chatgpt", "web")

	oldEpoch := r1.EpochString()
	now = base.Add(65 * time.Second)
	r1.Reset()
	newEpoch := r1.EpochString()
	if newEpoch == oldEpoch {
		t.Fatalf("Reset must change EpochString: old=%q new=%q", oldEpoch, newEpoch)
	}

	// Reset 后旧代句柄迟到分线、阶段与完成，必须全部被静默丢弃。
	staleUnassigned.AssignRoute("vivify", "vivify")
	staleUnassigned.RecordStage(StageUpstreamExecute, StageStatusFailed)
	staleUnassigned.CompleteWithReason(http.StatusGatewayTimeout, context.DeadlineExceeded, ReasonCodeTimeout)
	staleAssigned.Complete(http.StatusTooManyRequests, errors.New("429"))

	now = base.Add(130 * time.Second)
	snap := r1.SnapshotDashboard(300)
	if snap.Epoch != newEpoch || snap.ClockReset {
		t.Fatalf("post-reset epoch/clockReset mismatch: epoch=%q want=%q clockReset=%v", snap.Epoch, newEpoch, snap.ClockReset)
	}
	if snap.Totals.Active != 0 || snap.Totals.Starts != 0 || snap.Totals.Completed != 0 ||
		snap.Totals.Failed != 0 || snap.Totals.RateLimited != 0 || snap.Totals.Timeout != 0 {
		t.Fatalf("stale handles polluted post-reset totals: %+v", snap.Totals)
	}
	for _, ln := range snap.Lines {
		if ln.Active != 0 || ln.Assigned != 0 || ln.Completed != 0 {
			t.Fatalf("stale handles polluted line %s: %+v", ln.Key, ln)
		}
	}
	if snap.Unassigned.Active != 0 || snap.Unassigned.Completed != 0 {
		t.Fatalf("stale handles polluted unassigned: %+v", snap.Unassigned)
	}
	if snap.DetailScope.CompletedRetained != 0 || snap.DetailScope.EventsRetained != 0 {
		t.Fatalf("stale handles polluted retained rings: %+v", snap.DetailScope)
	}
}

func TestDashboardReconciliation10000PlusMixedWorkload(t *testing.T) {
	t.Parallel()
	recorder := NewCallRecorder()
	base := time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
	now := base
	recorder.SetClock(func() time.Time { return now })

	type routeTruth struct {
		assigned      int64
		completed     int64
		success       int64
		failed        int64
		rateLimited   int64
		unknown       int64
		timeout       int64
		durationSum   int64
		slowCount     int64
		verySlowCount int64
		durations     []int64
	}
	var (
		globalStarts int64
		globalTruth  routeTruth
		perRoute     [RouteCount]routeTruth
	)
	recordTruth := func(rIdx int, status int, isTimeout bool, dur *int64) {
		addOne := func(rt *routeTruth) {
			rt.completed++
			switch {
			case status >= 200 && status < 300:
				rt.success++
			case status == http.StatusTooManyRequests:
				rt.rateLimited++
			case status >= 400:
				rt.failed++
			default:
				rt.unknown++
			}
			if isTimeout {
				rt.timeout++
			}
			if dur != nil && *dur >= 0 {
				d := *dur
				rt.durationSum += d
				rt.durations = append(rt.durations, d)
				if d >= DefaultSlowDurationThresholdMs {
					rt.slowCount++
				}
				if d >= DefaultVerySlowDurationThresholdMs {
					rt.verySlowCount++
				}
			}
		}
		addOne(&globalTruth)
		addOne(&perRoute[rIdx])
	}

	// 60 秒内执行 10,800 次独立请求（180 RPS = 10,800 RPM），覆盖所有状态/分线/耗时组合：
	// - 重放（200 未分线）、预检拒绝（400 未分线）、429、超时（504 / DeadlineExceeded / 显式 timeout）、
	// - 普通 502 快失败（非超时、非慢）、未知状态（0/302）、慢成功（>=15s）、极慢成功（>=120s）、
	// - 精确 0ms、溢出耗时（>14,946,801ms），外加未计量 RecordCompleted（不虚增 starts）。
	overflowDur := HistogramOverflowLowerBound() + 5000
	const totalReqs = 10800
	for i := 0; i < totalReqs; i++ {
		sec := i / (totalReqs / 60) // 0..59
		now = base.Add(time.Duration(sec) * time.Second)

		var (
			rIdx      = RouteUnassigned
			status    = http.StatusOK
			errVal    error
			reason    string
			isTimeout bool
			durMs     int64
		)

		switch i % 15 {
		case 0, 1, 2, 3: // ChatGPT Web 正常成功
			rIdx = RouteChatGPTWeb
			durMs = int64(200 + (i%50)*30)
		case 4, 5: // ChatGPT Codex 正常/慢成功
			rIdx = RouteChatGPTCodex
			if i%30 == 4 {
				durMs = 18500 // 慢成功：不是失败
			} else {
				durMs = int64(500 + (i%40)*40)
			}
		case 6: // Vivify 正常与极慢成功
			rIdx = RouteVivify
			if i%90 == 6 {
				durMs = 135000 // 极慢成功
			} else {
				durMs = int64(900 + (i%20)*60)
			}
		case 7: // igly 含溢出样本
			rIdx = RouteIgly
			if i%45 == 7 {
				durMs = overflowDur // 溢出桶样本（约 33% 占比确保 igly 线路 P95 命中溢出桶）
			} else {
				durMs = 650
			}
		case 8: // 幂等重放（200，未分线，精确 0ms）
			rIdx = RouteUnassigned
			durMs = 0
		case 9: // 服务内预检拒绝（400，未分线，快失败）
			rIdx = RouteUnassigned
			status = http.StatusBadRequest
			errVal = errors.New("preflight rejected")
			durMs = 3
		case 10: // 429 限流（chatgpt:web，不重复计入 failed）
			rIdx = RouteChatGPTWeb
			status = http.StatusTooManyRequests
			errVal = errors.New("rate limited")
			durMs = 120
		case 11: // 504 自动超时（chatgpt:codex）
			rIdx = RouteChatGPTCodex
			status = http.StatusGatewayTimeout
			errVal = errors.New("gateway timeout")
			isTimeout = true
			durMs = 60000
		case 12: // 502 + DeadlineExceeded 自动超时 vs 显式 timeout（vivify）
			rIdx = RouteVivify
			status = http.StatusBadGateway
			if i%2 == 0 {
				errVal = fmt.Errorf("upstream: %w", context.DeadlineExceeded)
			} else {
				errVal = errors.New("stalled")
				reason = ReasonCodeTimeout
			}
			isTimeout = true
			durMs = 30000
		case 13: // 普通 502 快失败（igly，绝不能算 timeout 或 slow）
			rIdx = RouteIgly
			status = http.StatusBadGateway
			errVal = errors.New("bad gateway")
			durMs = 45
		case 14: // 未知状态（status=0，未分线）
			rIdx = RouteUnassigned
			status = 0
			durMs = 12
		}

		preset := durMs
		h, _ := recorder.Start(context.Background(), CallInfo{
			CallID:     fmt.Sprintf("mix-%05d", i),
			Endpoint:   "/v1/images/generations",
			DurationMs: &preset,
		})
		globalStarts++

		if rIdx != RouteUnassigned {
			meta := RouteMetaByIndex(rIdx)
			h.AssignRoute(meta.ChannelID, meta.LineID)
			// 重复分线必须被忽略
			h.AssignRoute("vivify", "vivify")
			perRoute[rIdx].assigned++
		}
		h.CompleteWithReason(status, errVal, reason)
		// 重复完成必须被忽略
		h.Complete(http.StatusInternalServerError, errors.New("dup complete"))
		recordTruth(rIdx, status, isTimeout, &preset)
	}

	// 额外直接写入 12 条无时长 RecordCompleted（不虚增 starts，不破坏 active，计入 completed 与状态计数），
	// 保持墙钟停在 t=59s 并以显式历史 CompletedAt 落回 [0, 60) 窗口内对应秒桶。
	now = base.Add(59 * time.Second)
	for i := 0; i < 12; i++ {
		completedAt := base.Add(time.Duration(i*4) * time.Second).In(beijing).Format("2006-01-02 15:04:05")
		recorder.RecordCompleted(CallInfo{
			CallID:      fmt.Sprintf("unmeasured-%d", i),
			Endpoint:    "/v1/images/generations",
			ChannelID:   "chatgpt",
			LineID:      "web",
			Status:      http.StatusOK,
			CompletedAt: completedAt,
		})
		recordTruth(RouteChatGPTWeb, http.StatusOK, false, nil)
	}

	// 推进到第 60 秒闭合全部 [0, 60)。
	now = base.Add(60 * time.Second)
	snap := recorder.SnapshotDashboard(300)

	if !snap.Complete || snap.CoverageSeconds != 60 {
		t.Fatalf("expected complete 60s window: cov=%d complete=%v", snap.CoverageSeconds, snap.Complete)
	}
	// 验证与明细环解耦：已完成环仅保留 1000 条，但聚合 RPM 精确统计全部 10,800 次。
	if snap.DetailScope.CompletedRetained != DefaultCallCompletedCapacity {
		t.Fatalf("completed ring retained = %d, want %d", snap.DetailScope.CompletedRetained, DefaultCallCompletedCapacity)
	}
	if snap.Totals.Starts != globalStarts || snap.Totals.RPM == nil || *snap.Totals.RPM != globalStarts {
		t.Fatalf("global starts/rpm mismatch: starts=%d rpm=%v want=%d", snap.Totals.Starts, snap.Totals.RPM, globalStarts)
	}
	if snap.Totals.Active != 0 {
		t.Fatalf("global active = %d, want 0", snap.Totals.Active)
	}

	assertTotals := func(name string, gotCompleted, gotSucc, gotFail, gotRL, gotUnk, gotExc, gotTO, gotDurCnt, gotSlow, gotVSlow int64,
		gotSR, gotAvg *float64, gotP95, gotLower *int64, gotApprox, gotOver bool, want routeTruth) {
		t.Helper()
		if gotCompleted != want.completed || gotSucc != want.success || gotFail != want.failed ||
			gotRL != want.rateLimited || gotUnk != want.unknown || gotExc != want.failed+want.rateLimited ||
			gotTO != want.timeout || gotDurCnt != int64(len(want.durations)) ||
			gotSlow != want.slowCount || gotVSlow != want.verySlowCount {
			t.Fatalf("%s counts mismatch: got(comp=%d succ=%d fail=%d rl=%d unk=%d exc=%d to=%d dcnt=%d slow=%d vslow=%d) want(comp=%d succ=%d fail=%d rl=%d unk=%d exc=%d to=%d dcnt=%d slow=%d vslow=%d)",
				name, gotCompleted, gotSucc, gotFail, gotRL, gotUnk, gotExc, gotTO, gotDurCnt, gotSlow, gotVSlow,
				want.completed, want.success, want.failed, want.rateLimited, want.unknown, want.failed+want.rateLimited, want.timeout, len(want.durations), want.slowCount, want.verySlowCount)
		}
		if gotSucc+gotFail+gotRL+gotUnk != gotCompleted {
			t.Fatalf("%s 4-way partition broken", name)
		}
		wantSR := math.Round((float64(want.success)/float64(want.completed))*1000) / 10
		if gotSR == nil || *gotSR != wantSR {
			t.Fatalf("%s success_rate = %v, want %.1f", name, gotSR, wantSR)
		}
		wantAvg := math.Round((float64(want.durationSum)/float64(len(want.durations)))*10) / 10
		if gotAvg == nil || *gotAvg != wantAvg {
			t.Fatalf("%s avg_duration_ms = %v, want %.1f", name, gotAvg, wantAvg)
		}
		exactP95 := exactSortedP95(want.durations)
		if !gotApprox || gotP95 == nil || gotLower == nil {
			t.Fatalf("%s expected histogram P95 metadata: approx=%v p95=%v lower=%v", name, gotApprox, gotP95, gotLower)
		}
		if exactP95 > histUpperBounds[HistogramOverflowBucket-1] {
			if !gotOver || *gotLower != HistogramOverflowLowerBound() || *gotP95 != HistogramOverflowLowerBound() {
				t.Fatalf("%s overflow P95 mismatch: exact=%d got(p95=%d lower=%d over=%v)", name, exactP95, *gotP95, *gotLower, gotOver)
			}
		} else {
			if gotOver || exactP95 < *gotLower || exactP95 > *gotP95 {
				t.Fatalf("%s exactP95=%d not bracketed by [%d, %d] (overflow=%v)", name, exactP95, *gotLower, *gotP95, gotOver)
			}
		}
	}

	assertTotals("global",
		snap.Totals.Completed, snap.Totals.Success, snap.Totals.Failed, snap.Totals.RateLimited, snap.Totals.Unknown,
		snap.Totals.Exceptions, snap.Totals.Timeout, snap.Totals.DurationSampleCount, snap.Totals.SlowCount, snap.Totals.VerySlowCount,
		snap.Totals.SuccessRate, snap.Totals.AvgDurationMs, snap.Totals.P95DurationMs, snap.Totals.P95LowerMs,
		snap.Totals.P95Approximate, snap.Totals.P95Overflow, globalTruth)

	for i, ln := range snap.Lines {
		rIdx := i + 1
		if ln.Assigned != perRoute[rIdx].assigned || ln.AssignedRPM == nil || *ln.AssignedRPM != perRoute[rIdx].assigned {
			t.Fatalf("line %s assigned=%d rpm=%v want=%d", ln.Key, ln.Assigned, ln.AssignedRPM, perRoute[rIdx].assigned)
		}
		assertTotals(ln.Key,
			ln.Completed, ln.Success, ln.Failed, ln.RateLimited, ln.Unknown,
			ln.Exceptions, ln.Timeout, ln.DurationSampleCount, ln.SlowCount, ln.VerySlowCount,
			ln.SuccessRate, ln.AvgDurationMs, ln.P95DurationMs, ln.P95LowerMs,
			ln.P95Approximate, ln.P95Overflow, perRoute[rIdx])
	}
	assertTotals("unassigned",
		snap.Unassigned.Completed, snap.Unassigned.Success, snap.Unassigned.Failed, snap.Unassigned.RateLimited, snap.Unassigned.Unknown,
		snap.Unassigned.Exceptions, snap.Unassigned.Timeout, snap.Unassigned.DurationSampleCount, snap.Unassigned.SlowCount, snap.Unassigned.VerySlowCount,
		snap.Unassigned.SuccessRate, snap.Unassigned.AvgDurationMs, snap.Unassigned.P95DurationMs, snap.Unassigned.P95LowerMs,
		snap.Unassigned.P95Approximate, snap.Unassigned.P95Overflow, perRoute[RouteUnassigned])
}

func TestDashboard5000ConcurrentHandlesExceedingDetailCap(t *testing.T) {
	t.Parallel()
	recorder := NewCallRecorder()
	base := time.Date(2026, 12, 31, 14, 0, 0, 0, time.UTC)
	now := base
	recorder.SetClock(func() time.Time { return now })

	const totalActive = 5000
	handles := make([]*StartedCall, totalActive)
	var wantByRoute [RouteCount]int64

	for i := 0; i < totalActive; i++ {
		h, _ := recorder.Start(context.Background(), CallInfo{
			CallID:   fmt.Sprintf("conc-%04d", i),
			Endpoint: "/v1/images/generations",
		})
		handles[i] = h
		rIdx := i % RouteCount // 均匀分布到 0..4（各 1000）
		if rIdx != RouteUnassigned {
			meta := RouteMetaByIndex(rIdx)
			h.AssignRoute(meta.ChannelID, meta.LineID)
		}
		wantByRoute[rIdx]++
	}

	snap := recorder.SnapshotDashboard(300)
	if snap.DetailScope.ActiveRetained != DefaultCallActiveCapacity || !snap.DetailScope.ActiveTruncated || snap.DetailScope.ActiveTotal != totalActive {
		t.Fatalf("detail scope mismatch: %+v", snap.DetailScope)
	}
	if snap.Totals.Active != totalActive {
		t.Fatalf("Totals.Active = %d, want %d", snap.Totals.Active, totalActive)
	}
	sumRoutes := snap.Unassigned.Active
	if snap.Unassigned.Active != wantByRoute[RouteUnassigned] {
		t.Fatalf("unassigned active = %d, want %d", snap.Unassigned.Active, wantByRoute[RouteUnassigned])
	}
	for i, ln := range snap.Lines {
		sumRoutes += ln.Active
		if ln.Active != wantByRoute[i+1] {
			t.Fatalf("line %s active = %d, want %d", ln.Key, ln.Active, wantByRoute[i+1])
		}
		if ln.ActiveShare == nil || *ln.ActiveShare != 20.0 {
			t.Fatalf("line %s active_share = %v, want 20.0", ln.Key, ln.ActiveShare)
		}
	}
	if sumRoutes != snap.Totals.Active {
		t.Fatalf("sum(routes active)=%d != Totals.Active=%d", sumRoutes, snap.Totals.Active)
	}

	// 完成超出明细上限的后半批（索引 2500..4999），验证账目依然完全一致。
	now = base.Add(2 * time.Second)
	for i := totalActive / 2; i < totalActive; i++ {
		handles[i].Complete(http.StatusOK, nil)
		wantByRoute[i%RouteCount]--
	}
	mid := recorder.SnapshotDashboard(300)
	if mid.Totals.Active != totalActive/2 {
		t.Fatalf("mid Totals.Active = %d, want %d", mid.Totals.Active, totalActive/2)
	}
	midSum := mid.Unassigned.Active
	for _, ln := range mid.Lines {
		midSum += ln.Active
	}
	if midSum != mid.Totals.Active {
		t.Fatalf("mid sum(routes)=%d != total=%d", midSum, mid.Totals.Active)
	}

	// 完成剩余前半批，全部归零。
	now = base.Add(4 * time.Second)
	for i := 0; i < totalActive/2; i++ {
		handles[i].Complete(http.StatusOK, nil)
	}
	end := recorder.SnapshotDashboard(300)
	if end.Totals.Active != 0 || end.Unassigned.Active != 0 || end.DetailScope.ActiveRetained != 0 || end.DetailScope.ActiveTruncated {
		t.Fatalf("end active must return to zero: totals=%d unassigned=%d scope=%+v",
			end.Totals.Active, end.Unassigned.Active, end.DetailScope)
	}
	for _, ln := range end.Lines {
		if ln.Active != 0 || ln.ActiveShare != nil {
			t.Fatalf("end line %s must have 0 active and nil share: %+v", ln.Key, ln)
		}
	}
}

func TestDashboard16MinutesContinuousProgressionNoLeak(t *testing.T) {
	t.Parallel()
	recorder := NewCallRecorder()
	base := time.Date(2026, 12, 31, 16, 0, 0, 0, time.UTC)
	now := base
	recorder.SetClock(func() time.Time { return now })

	// 连续推进 16 分钟以上（1,000 秒 > 961 槽），每秒 20 次请求（共 20,000 请求），验证有界零泄漏。
	const (
		totalSeconds = 1000
		perSecond    = 20
	)
	for s := 0; s < totalSeconds; s++ {
		now = base.Add(time.Duration(s) * time.Second)
		for k := 0; k < perSecond; k++ {
			h, _ := recorder.Start(context.Background(), CallInfo{
				CallID:   fmt.Sprintf("m16-%d-%d", s, k),
				Endpoint: "/v1/images/generations",
			})
			meta := RouteMetaByIndex(1 + (k % 4))
			h.AssignRoute(meta.ChannelID, meta.LineID)
			h.RecordStage(StageIngress, StageStatusOK)
			now = base.Add(time.Duration(s)*time.Second + 150*time.Millisecond)
			h.Complete(http.StatusOK, nil)
		}
		if s == 300 || s == 600 || s == 960 || s == totalSeconds-1 {
			snap := recorder.SnapshotDashboard(900)
			if snap.DetailScope.CompletedRetained > DefaultCallCompletedCapacity ||
				snap.DetailScope.EventsRetained > DefaultStageEventCapacity ||
				snap.DetailScope.ActiveRetained != 0 {
				t.Fatalf("leak detected at s=%d: scope=%+v", s, snap.DetailScope)
			}
		}
	}

	now = base.Add(totalSeconds * time.Second)
	final900 := recorder.SnapshotDashboard(900)
	wantRPM := int64(perSecond * 60)
	if !final900.Complete || final900.Totals.RPM == nil || *final900.Totals.RPM != wantRPM {
		t.Fatalf("16m final RPM mismatch: complete=%v rpm=%v want=%d", final900.Complete, final900.Totals.RPM, wantRPM)
	}
	if len(final900.Series) != 181 {
		t.Fatalf("16m 900s series len = %d, want 181", len(final900.Series))
	}
	for i, pt := range final900.Series {
		if !pt.Covered || pt.RPM == nil || *pt.RPM != wantRPM {
			t.Fatalf("16m series[%d] mismatch: covered=%v rpm=%v want=%d", i, pt.Covered, pt.RPM, wantRPM)
		}
		if pt.Active == nil || *pt.Active != 0 {
			t.Fatalf("16m series[%d] active=%v, want 0", i, pt.Active)
		}
	}

	// 检查内部结构严格有界无泄漏。
	recorder.mu.Lock()
	activeMapLen := len(recorder.activeByID)
	activeOrderLen := len(recorder.activeOrder)
	completedBufLen := len(recorder.completedBuf)
	eventsBufLen := len(recorder.eventsBuf)
	recorder.mu.Unlock()
	if activeMapLen != 0 || activeOrderLen != 0 || completedBufLen != DefaultCallCompletedCapacity || eventsBufLen != DefaultStageEventCapacity {
		t.Fatalf("internal container bounds unexpected: activeMap=%d activeOrder=%d completedBuf=%d eventsBuf=%d",
			activeMapLen, activeOrderLen, completedBufLen, eventsBufLen)
	}
}

func TestFindCallWithMetaAndBuildStageSpans(t *testing.T) {
	t.Parallel()
	recorder := NewCallRecorder()
	base := time.Date(2026, 12, 31, 18, 0, 0, 0, time.UTC)
	now := base
	recorder.SetClock(func() time.Time { return now })

	// 1. 在途请求：已完成 ingress + account_select，尾部未闭合 upstream_execute -> InProgress=true 且填充 ElapsedMs。
	hActive, _ := recorder.Start(context.Background(), CallInfo{CallID: "span-active", Endpoint: "/v1/images/generations"})
	hActive.RecordStage(StageIngress, StageStatusStarted)
	now = base.Add(25 * time.Millisecond)
	hActive.RecordStage(StageIngress, StageStatusOK)
	hActive.AssignRoute("chatgpt", "web")
	now = base.Add(40 * time.Millisecond)
	hActive.RecordStage(StageAccountSelect, StageStatusStarted)
	now = base.Add(90 * time.Millisecond)
	hActive.RecordStage(StageAccountSelect, StageStatusOK)
	now = base.Add(100 * time.Millisecond)
	hActive.RecordStage(StageUpstreamExecute, StageStatusStarted)

	now = base.Add(450 * time.Millisecond)
	detail, epoch, asOf, spans, ok := recorder.FindCallWithMeta("span-active")
	if !ok || epoch != recorder.EpochString() || asOf == "" {
		t.Fatalf("FindCallWithMeta active failed: ok=%v epoch=%q asOf=%q", ok, epoch, asOf)
	}
	if detail.ElapsedMs == nil || *detail.ElapsedMs != 450 {
		t.Fatalf("active ElapsedMs = %v, want 450", detail.ElapsedMs)
	}
	if len(spans) != 3 {
		t.Fatalf("active spans len = %d, want 3: %+v", len(spans), spans)
	}
	if spans[0].Stage != StageIngress || spans[0].DurationMs == nil || *spans[0].DurationMs != 25 || spans[0].LineID != "" {
		t.Fatalf("span[0] mismatch: %+v", spans[0])
	}
	if spans[1].Stage != StageAccountSelect || spans[1].DurationMs == nil || *spans[1].DurationMs != 50 || spans[1].LineID != "web" {
		t.Fatalf("span[1] mismatch: %+v", spans[1])
	}
	if spans[2].Stage != StageUpstreamExecute || !spans[2].InProgress || spans[2].DurationMs == nil || *spans[2].DurationMs != 350 {
		t.Fatalf("span[2] in-progress mismatch: %+v", spans[2])
	}

	// 2. 重复阶段（upstream_execute 失败后重试成功）与完成后未闭合阶段。
	now = base.Add(700 * time.Millisecond)
	hActive.RecordStage(StageUpstreamExecute, StageStatusFailed)
	now = base.Add(800 * time.Millisecond)
	hActive.RecordStage(StageUpstreamExecute, StageStatusStarted)
	now = base.Add(1300 * time.Millisecond)
	hActive.RecordStage(StageUpstreamExecute, StageStatusOK)
	now = base.Add(1400 * time.Millisecond)
	hActive.RecordStage(StageResultSave, StageStatusStarted) // 故意不发 ok 直接 Complete
	now = base.Add(1500 * time.Millisecond)
	hActive.Complete(http.StatusInternalServerError, errors.New("save crashed"))

	doneDetail, _, _, doneSpans, ok := recorder.FindCallWithMeta("span-active")
	if !ok || doneDetail.Active || doneDetail.ElapsedMs != nil {
		t.Fatalf("completed detail mismatch: ok=%v detail=%+v", ok, doneDetail)
	}
	if len(doneSpans) != 5 {
		t.Fatalf("completed spans len = %d, want 5: %+v", len(doneSpans), doneSpans)
	}
	if doneSpans[2].Status != StageStatusFailed || doneSpans[2].DurationMs == nil || *doneSpans[2].DurationMs != 600 {
		t.Fatalf("first upstream_execute span mismatch: %+v", doneSpans[2])
	}
	if doneSpans[3].Status != StageStatusOK || doneSpans[3].DurationMs == nil || *doneSpans[3].DurationMs != 500 {
		t.Fatalf("second upstream_execute span mismatch: %+v", doneSpans[3])
	}
	// 已完成调用的尾部未闭合 started 绝不伪造 DurationMs！
	if doneSpans[4].Stage != StageResultSave || doneSpans[4].InProgress || doneSpans[4].DurationMs != nil || !doneSpans[4].Incomplete {
		t.Fatalf("unclosed completed tail span must have nil DurationMs and Incomplete=true: %+v", doneSpans[4])
	}

	// 3. 缺失 started（截断/孤立 ok）与错序时间（含 ok 与 skipped 的 end < start）如实标记 DurationMs=nil 且 Incomplete=true。
	ms := func(v int64) *int64 { return &v }
	edgeSpans := BuildStageSpans(CallInfo{
		Active: false,
		Stages: []StageEvent{
			{Stage: StageAccountSelect, Status: StageStatusOK, ElapsedMs: ms(100)},      // 孤立 ok
			{Stage: StageProxyResolve, Status: StageStatusStarted, ElapsedMs: ms(300)},  // 错序：结束早于开始
			{Stage: StageProxyResolve, Status: StageStatusOK, ElapsedMs: ms(200)},       // ok 错序
			{Stage: StageUpstreamExecute, Status: StageStatusStarted, ElapsedMs: ms(50)},
			{Stage: StageUpstreamExecute, Status: StageStatusSkipped, ElapsedMs: ms(95)}, // skipped 正常配对
			{Stage: StageIngress, Status: StageStatusStarted, ElapsedMs: ms(400)},        // skipped 错序
			{Stage: StageIngress, Status: StageStatusSkipped, ElapsedMs: ms(250)},
			{Stage: StageResultSave, Status: StageStatusSkipped, ElapsedMs: ms(350)},     // 独立 skipped
		},
	})
	if len(edgeSpans) != 5 {
		t.Fatalf("edge spans len = %d, want 5: %+v", len(edgeSpans), edgeSpans)
	}
	if edgeSpans[0].DurationMs != nil || !edgeSpans[0].Incomplete {
		t.Fatalf("orphan ok span must not forge duration: %+v", edgeSpans[0])
	}
	if edgeSpans[1].DurationMs != nil || !edgeSpans[1].Incomplete {
		t.Fatalf("out-of-order ok span must not forge duration: %+v", edgeSpans[1])
	}
	if edgeSpans[2].Status != StageStatusSkipped || edgeSpans[2].DurationMs == nil || *edgeSpans[2].DurationMs != 45 || edgeSpans[2].Incomplete {
		t.Fatalf("normal paired skipped span mismatch: %+v", edgeSpans[2])
	}
	if edgeSpans[3].Status != StageStatusSkipped || edgeSpans[3].DurationMs != nil || !edgeSpans[3].Incomplete {
		t.Fatalf("out-of-order skipped span must set DurationMs=nil and Incomplete=true: %+v", edgeSpans[3])
	}
	if edgeSpans[4].Status != StageStatusSkipped || edgeSpans[4].DurationMs != nil || edgeSpans[4].Incomplete {
		t.Fatalf("standalone skipped span mismatch: %+v", edgeSpans[4])
	}

	// 4. 离窗/不存在 ID 返回 ok=false 但携带合法 epoch 与 asOf。
	_, missEpoch, missAsOf, missSpans, found := recorder.FindCallWithMeta("nonexistent-call")
	if found || missSpans != nil || missEpoch != recorder.EpochString() || missAsOf == "" {
		t.Fatalf("missing call meta mismatch: found=%v epoch=%q asOf=%q spans=%+v", found, missEpoch, missAsOf, missSpans)
	}
}

func TestSnapshotRealtimeWithDashboardAtomicConsistency(t *testing.T) {
	t.Parallel()
	recorder := NewCallRecorder()
	var wg sync.WaitGroup

	for w := 0; w < 6; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 80; i++ {
				h, _ := recorder.Start(context.Background(), CallInfo{
					CallID:   fmt.Sprintf("atomic-w%d-%d", worker, i),
					Endpoint: "/v1/images/generations",
				})
				meta := RouteMetaByIndex(1 + (i % 4))
				h.AssignRoute(meta.ChannelID, meta.LineID)
				h.RecordStage(StageIngress, StageStatusStarted)
				h.RecordStage(StageIngress, StageStatusOK)
				h.Complete(http.StatusOK, nil)
			}
		}(w)
	}

	for r := 0; r < 3; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 60; i++ {
				rt, dash := recorder.SnapshotRealtimeWithDashboard(300)
				if int64(rt.ActiveTotal) != dash.Totals.Active {
					t.Errorf("atomic snapshot mismatch: rt.ActiveTotal=%d != dash.Totals.Active=%d", rt.ActiveTotal, dash.Totals.Active)
					return
				}
				sumRoutes := dash.Unassigned.Active
				for _, ln := range dash.Lines {
					sumRoutes += ln.Active
				}
				if sumRoutes != dash.Totals.Active {
					t.Errorf("route active sum %d != Totals.Active %d", sumRoutes, dash.Totals.Active)
					return
				}
			}
		}()
	}

	wg.Wait()
}

func TestCallRecorderStartHotPathOverflowAndOwnershipIsolation(t *testing.T) {
	t.Parallel()
	recorder := NewCallRecorder()
	base := time.Date(2026, 12, 31, 15, 0, 0, 0, time.UTC)
	now := base
	recorder.SetClock(func() time.Time { return now })

	// 1. 填满 200 个活跃槽并验证初始 Stages 切片所有权隔离（调用方外部篡改不影响句柄与活跃表）。
	callerStages := []StageEvent{{Stage: StageIngress, Status: StageStatusStarted}}
	handles := make([]*StartedCall, 0, DefaultCallActiveCapacity+20)
	h0, _ := recorder.Start(context.Background(), CallInfo{
		CallID:   "cap-000",
		Endpoint: "/v1/images/generations",
		Stages:   callerStages,
	})
	callerStages[0].Stage = StageResultSave
	handles = append(handles, h0)
	if h0Info := h0.Info(); len(h0Info.Stages) != 1 || h0Info.Stages[0].Stage != StageIngress || h0Info.Time != "2026-12-31 23:00:00" || h0Info.StartedAt != "2026-12-31 23:00:00" {
		t.Fatalf("h0 info isolation/wallTime mismatch: %+v", h0Info)
	}
	if found0, ok := recorder.FindCall("cap-000"); !ok || len(found0.Stages) != 1 || found0.Stages[0].Stage != StageIngress {
		t.Fatalf("activeByID entry isolation mismatch: ok=%v found=%+v", ok, found0)
	}

	// 重复 CallID 在未满表时不覆盖原 entry，但新句柄仍完整填充时间戳。
	dupHandle, _ := recorder.Start(context.Background(), CallInfo{
		CallID:   "cap-000",
		Endpoint: "/v1/images/generations",
	})
	handles = append(handles, dupHandle)
	if dupInfo := dupHandle.Info(); dupInfo.Time != "2026-12-31 23:00:00" || dupInfo.StartedAt != "2026-12-31 23:00:00" {
		t.Fatalf("duplicate active CallID handle missing timestamps: %+v", dupInfo)
	}

	for i := 1; i < DefaultCallActiveCapacity; i++ {
		h, _ := recorder.Start(context.Background(), CallInfo{
			CallID:   fmt.Sprintf("cap-%03d", i),
			Endpoint: "/v1/images/generations",
		})
		handles = append(handles, h)
	}

	// 2. 超过 200 并发（同秒缓存命中 + 跨秒缓存失效分支），以及预填 Time/StartedAt 组合。
	hOverSameSec, _ := recorder.Start(context.Background(), CallInfo{
		CallID:   "over-same-sec",
		Endpoint: "/v1/images/generations",
	})
	handles = append(handles, hOverSameSec)
	if info := hOverSameSec.Info(); info.Time != "2026-12-31 23:00:00" || info.StartedAt != "2026-12-31 23:00:00" {
		t.Fatalf("overflow same-sec timestamps mismatch: %+v", info)
	}

	now = base.Add(2 * time.Second)
	hOverNextSec, _ := recorder.Start(context.Background(), CallInfo{
		CallID:   "over-next-sec",
		Endpoint: "/v1/images/generations",
	})
	handles = append(handles, hOverNextSec)
	if info := hOverNextSec.Info(); info.Time != "2026-12-31 23:00:02" || info.StartedAt != "2026-12-31 23:00:02" {
		t.Fatalf("overflow next-sec timestamps mismatch: %+v", info)
	}

	hPresetStarted, _ := recorder.Start(context.Background(), CallInfo{
		CallID:    "over-preset-started",
		Endpoint:  "/v1/images/generations",
		StartedAt: "2026-12-31 22:59:59",
	})
	handles = append(handles, hPresetStarted)
	if info := hPresetStarted.Info(); info.Time != "2026-12-31 22:59:59" || info.StartedAt != "2026-12-31 22:59:59" {
		t.Fatalf("preset StartedAt mismatch: %+v", info)
	}

	// 校验活跃计数准确且全部终结后归零。
	snap := recorder.SnapshotDashboard(300)
	if snap.Totals.Active != int64(len(handles)) || snap.DetailScope.ActiveRetained != DefaultCallActiveCapacity || !snap.DetailScope.ActiveTruncated {
		t.Fatalf("overflow active counts mismatch: active=%d want=%d scope=%+v", snap.Totals.Active, len(handles), snap.DetailScope)
	}
	for _, h := range handles {
		h.Complete(http.StatusOK, nil)
	}
	endSnap := recorder.SnapshotDashboard(300)
	if endSnap.Totals.Active != 0 || endSnap.DetailScope.ActiveRetained != 0 || endSnap.DetailScope.ActiveTruncated {
		t.Fatalf("post-complete active must be 0: totals=%d scope=%+v", endSnap.Totals.Active, endSnap.DetailScope)
	}
}

func exactSortedP95(samples []int64) int64 {
	cp := make([]int64, len(samples))
	copy(cp, samples)
	sort.Slice(cp, func(i, j int) bool { return cp[i] < cp[j] })
	n := len(cp)
	idx := (95*n+99)/100 - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= n {
		idx = n - 1
	}
	return cp[idx]
}
