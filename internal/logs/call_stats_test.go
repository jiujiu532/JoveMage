package logs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/jiujiu532/jovemage/internal/storage"
)

func shanghaiTime(year int, month time.Month, day, hour, min, sec int) time.Time {
	return time.Date(year, month, day, hour, min, sec, 0, asiaShanghaiZone)
}

func insertDirectCallLog(
	t *testing.T,
	store *storage.SQLStore,
	id string,
	logType string,
	ts time.Time,
	statusBucket string,
	channelID string,
	model string,
	detail map[string]any,
) storage.CallLogRow {
	t.Helper()
	if logType == "" {
		logType = "call"
	}
	rawDetail := "{}"
	if detail != nil {
		b, err := json.Marshal(detail)
		if err != nil {
			t.Fatalf("marshal detail: %v", err)
		}
		rawDetail = string(b)
	}
	tsCN := ts.In(asiaShanghaiZone)
	row := storage.CallLogRow{
		LogID:        id,
		LogIDHash:    storage.HashKeySHA256(id),
		LogType:      logType,
		TimeStr:      tsCN.Format("2006-01-02 15:04:05"),
		DateStr:      tsCN.Format("2006-01-02"),
		CreatedAtMs:  ts.UTC().UnixMilli(),
		StatusBucket: statusBucket,
		ChannelID:    channelID,
		Model:        model,
		DetailJSON:   storage.JSONText(rawDetail),
	}
	if err := store.DB().Create(&row).Error; err != nil {
		t.Fatalf("insert call log %s: %v", id, err)
	}
	return row
}

// directAggregateCallLogs 直接从 jm_call_logs 全表扫描并按指定时间桶做参考基准聚合（仅测试对账使用）。
type directBucketRef struct {
	Total               int64
	Success             int64
	Failed              int64
	Limited             int64
	Unknown             int64
	DurationSumMs       int64
	DurationSampleCount int64
}

type directRefResult struct {
	Total             directBucketRef
	Buckets           []directBucketRef
	Channels          map[string]directBucketRef
	Models            map[string]directBucketRef
	ActiveModelCount  int
	NamedModelCalls   int64
	UnnamedModelCalls int64
	NamedChanCalls    int64
	UnnamedChanCalls  int64
}

func directAggregateCallLogs(t *testing.T, store *storage.SQLStore, resp OverviewStatsResponse) directRefResult {
	t.Helper()
	var rows []callLogStatsSourceRow
	if err := store.DB().Table(storage.TableCallLogs).Select(callLogStatsSelectCols).Order("seq_id ASC").Scan(&rows).Error; err != nil {
		t.Fatalf("scan jm_call_logs for direct ref: %v", err)
	}

	fromT, err := time.Parse(time.RFC3339, resp.From)
	if err != nil {
		t.Fatalf("parse resp.From: %v", err)
	}
	toExclT, err := time.Parse(time.RFC3339, resp.ToExclusive)
	if err != nil {
		t.Fatalf("parse resp.ToExclusive: %v", err)
	}
	fromMs := fromT.UTC().UnixMilli()
	toExclMs := toExclT.UTC().UnixMilli()

	type slotBounds struct {
		startMs int64
		endMs   int64
	}
	bounds := make([]slotBounds, len(resp.Buckets))
	for i, b := range resp.Buckets {
		st, err := time.Parse(time.RFC3339, b.Start)
		if err != nil {
			t.Fatalf("parse bucket[%d].Start: %v", i, err)
		}
		et, err := time.Parse(time.RFC3339, b.EndExclusive)
		if err != nil {
			t.Fatalf("parse bucket[%d].EndExclusive: %v", i, err)
		}
		bounds[i] = slotBounds{startMs: st.UTC().UnixMilli(), endMs: et.UTC().UnixMilli()}
	}

	res := directRefResult{
		Buckets:  make([]directBucketRef, len(resp.Buckets)),
		Channels: make(map[string]directBucketRef),
		Models:   make(map[string]directBucketRef),
	}
	namedModelSet := make(map[string]struct{})

	addTo := func(dst *directBucketRef, status string, dur int64, hasDur bool) {
		dst.Total++
		switch status {
		case "success":
			dst.Success++
		case "failed":
			dst.Failed++
		case "limited":
			dst.Limited++
		default:
			dst.Unknown++
		}
		if hasDur {
			dst.DurationSumMs += dur
			dst.DurationSampleCount++
		}
	}

	for _, row := range rows {
		if strings.TrimSpace(row.LogType) != "call" {
			continue
		}
		tsMs, ok := resolveCallLogTimestampMs(row.CreatedAtMs, row.TimeStr)
		if !ok || tsMs < fromMs || tsMs >= toExclMs {
			continue
		}
		bucketIdx := -1
		for i, bd := range bounds {
			if tsMs >= bd.startMs && tsMs < bd.endMs {
				bucketIdx = i
				break
			}
		}
		if bucketIdx < 0 {
			t.Fatalf("log seq=%d ts=%d fell in [from,to) but matched no bucket", row.SeqID, tsMs)
		}

		ch, chPresent := normalizeStatsChannel(row.ChannelID)
		model, modelPresent := normalizeStatsModel(row.Model)
		status := normalizeStatsStatusBucket(row.StatusBucket)
		dur, hasDur := extractValidDurationMs(string(row.DetailJSON))

		addTo(&res.Total, status, dur, hasDur)
		addTo(&res.Buckets[bucketIdx], status, dur, hasDur)

		ck := fmt.Sprintf("%t:%s", chPresent, ch)
		cv := res.Channels[ck]
		addTo(&cv, status, dur, hasDur)
		res.Channels[ck] = cv
		if chPresent {
			res.NamedChanCalls++
		} else {
			res.UnnamedChanCalls++
		}

		mk := fmt.Sprintf("%t:%s", modelPresent, model)
		mv := res.Models[mk]
		addTo(&mv, status, dur, hasDur)
		res.Models[mk] = mv
		if modelPresent {
			res.NamedModelCalls++
			namedModelSet[model] = struct{}{}
		} else {
			res.UnnamedModelCalls++
		}
	}
	res.ActiveModelCount = len(namedModelSet)
	return res
}

func assertResponseMatchesDirectRef(t *testing.T, resp OverviewStatsResponse, ref directRefResult) {
	t.Helper()
	if resp.Scope != OverviewStatsScopeDerived {
		t.Fatalf("scope = %q, want %q", resp.Scope, OverviewStatsScopeDerived)
	}
	if resp.Timezone != OverviewStatsTimezone {
		t.Fatalf("timezone = %q, want %q", resp.Timezone, OverviewStatsTimezone)
	}
	if resp.Totals.Total != ref.Total.Total ||
		resp.Totals.Success != ref.Total.Success ||
		resp.Totals.Failed != ref.Total.Failed ||
		resp.Totals.Limited != ref.Total.Limited ||
		resp.Totals.Unknown != ref.Total.Unknown ||
		resp.Totals.DurationSampleCount != ref.Total.DurationSampleCount ||
		resp.Totals.ActiveModelCount != ref.ActiveModelCount ||
		resp.Totals.NamedModelCallsTotal != ref.NamedModelCalls ||
		resp.Totals.UnnamedModelCallsTotal != ref.UnnamedModelCalls ||
		resp.Totals.NamedChannelCallsTotal != ref.NamedChanCalls ||
		resp.Totals.UnnamedChannelCallsTotal != ref.UnnamedChanCalls {
		t.Fatalf("totals mismatch:\ngot  %+v\nwant total=%+v activeModels=%d namedM=%d unnamedM=%d namedC=%d unnamedC=%d",
			resp.Totals, ref.Total, ref.ActiveModelCount, ref.NamedModelCalls, ref.UnnamedModelCalls, ref.NamedChanCalls, ref.UnnamedChanCalls)
	}

	assertFloatPtrEqual(t, "totals.success_rate", resp.Totals.SuccessRate, calcRatePercent(ref.Total.Success, ref.Total.Total))
	assertFloatPtrEqual(t, "totals.avg_duration_ms", resp.Totals.AvgDurationMs, calcWeightedAvgMs(ref.Total.DurationSumMs, ref.Total.DurationSampleCount))

	// 逐桶核对与内部和校验
	var sumBucketTotal int64
	for i, b := range resp.Buckets {
		rb := ref.Buckets[i]
		sumBucketTotal += b.Total
		if b.Total != rb.Total || b.Success != rb.Success || b.Failed != rb.Failed || b.Limited != rb.Limited || b.Unknown != rb.Unknown || b.DurationSampleCount != rb.DurationSampleCount {
			t.Fatalf("bucket[%d] (%s..%s) mismatch:\ngot  %+v\nwant %+v", i, b.Start, b.EndExclusive, b, rb)
		}
		assertFloatPtrEqual(t, fmt.Sprintf("bucket[%d].success_rate", i), b.SuccessRate, calcRatePercent(rb.Success, rb.Total))
		assertFloatPtrEqual(t, fmt.Sprintf("bucket[%d].avg_duration_ms", i), b.AvgDurationMs, calcWeightedAvgMs(rb.DurationSumMs, rb.DurationSampleCount))

		var chSum int64
		for _, ch := range b.ByChannel {
			chSum += ch.Total
			if ch.Success+ch.Failed+ch.Limited+ch.Unknown != ch.Total {
				t.Fatalf("bucket[%d] channel %q status sum != total", i, ch.ChannelID)
			}
		}
		if chSum != b.Total {
			t.Fatalf("bucket[%d] sum(by_channel)=%d != bucket.total=%d", i, chSum, b.Total)
		}
	}
	if sumBucketTotal != resp.Totals.Total {
		t.Fatalf("sum(buckets.total)=%d != totals.total=%d", sumBucketTotal, resp.Totals.Total)
	}

	// 渠道汇总对账
	var sumCh int64
	for _, ch := range resp.Channels {
		sumCh += ch.Total
		ck := fmt.Sprintf("%t:%s", ch.Present, ch.ChannelID)
		rc, ok := ref.Channels[ck]
		if !ok {
			t.Fatalf("unexpected channel item %+v", ch)
		}
		if ch.Total != rc.Total || ch.Success != rc.Success || ch.Failed != rc.Failed || ch.Limited != rc.Limited || ch.Unknown != rc.Unknown || ch.DurationSampleCount != rc.DurationSampleCount {
			t.Fatalf("channel %s mismatch: got %+v want %+v", ck, ch, rc)
		}
		assertFloatPtrEqual(t, "channel.avg_duration_ms", ch.AvgDurationMs, calcWeightedAvgMs(rc.DurationSumMs, rc.DurationSampleCount))
	}
	if sumCh != resp.Totals.Total {
		t.Fatalf("sum(channels.total)=%d != totals.total=%d", sumCh, resp.Totals.Total)
	}

	// 模型汇总对账
	var sumModels int64
	for _, m := range resp.Models {
		sumModels += m.Total
		if m.Success+m.Failed+m.Limited+m.Unknown != m.Total {
			t.Fatalf("model %q status sum != total", m.Model)
		}
	}
	if sumModels != resp.Totals.Total {
		t.Fatalf("sum(models.total)=%d != totals.total=%d", sumModels, resp.Totals.Total)
	}

	// model_series 逐桶对账
	for i := range resp.Buckets {
		var sSum int64
		for _, s := range resp.ModelSeries {
			if len(s.Points) != len(resp.Buckets) {
				t.Fatalf("model_series %q points len=%d != buckets len=%d", s.Model, len(s.Points), len(resp.Buckets))
			}
			sSum += s.Points[i]
		}
		if sSum != resp.Buckets[i].Total {
			t.Fatalf("bucket[%d] sum(model_series)=%d != bucket.total=%d", i, sSum, resp.Buckets[i].Total)
		}
	}
}

func assertFloatPtrEqual(t *testing.T, name string, got, want *float64) {
	t.Helper()
	if got == nil && want == nil {
		return
	}
	if got == nil || want == nil {
		t.Fatalf("%s = %v, want %v", name, got, want)
	}
	if math.Abs(*got-*want) > 1e-6 {
		t.Fatalf("%s = %.4f, want %.4f", name, *got, *want)
	}
}

func TestCallStats_EmptyFreshDBBecomesReadyImmediately(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := newTestSQLLogsStore(t)

	fixedNow := shanghaiTime(2026, 3, 10, 14, 25, 30)
	engine, err := NewCallStatsEngine(store, nil, CallStatsConfig{
		Now: func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("NewCallStatsEngine: %v", err)
	}

	if err := engine.RunOnce(ctx); err != nil {
		t.Fatalf("RunOnce on empty db: %v", err)
	}

	var st storage.CallStatsStateRow
	if err := store.DB().Where("id = ?", storage.CallStatsStateRowID).First(&st).Error; err != nil {
		t.Fatalf("read state: %v", err)
	}
	if st.Status != storage.CallStatsStatusReady || !st.BackfillDone || st.BoundarySeqID != 0 || st.LiveCursor != 0 {
		t.Fatalf("unexpected empty db state: %+v", st)
	}
	wantWm := shanghaiTime(2026, 3, 10, 14, 25, 0).UTC().UnixMilli()
	if st.WatermarkMs != wantWm {
		t.Fatalf("watermark_ms = %d, want %d", st.WatermarkMs, wantWm)
	}

	resp, err := engine.QueryOverviewStats(ctx, OverviewStatsRequest{RangeMode: OverviewRangeMode24h})
	if err != nil {
		t.Fatalf("QueryOverviewStats: %v", err)
	}
	if !resp.Coverage.Complete || resp.Coverage.Status != storage.CallStatsStatusReady || !resp.Coverage.BackfillDone {
		t.Fatalf("unexpected coverage: %+v", resp.Coverage)
	}
	if resp.Totals.Total != 0 || resp.Totals.SuccessRate != nil || resp.Totals.AvgDurationMs != nil {
		t.Fatalf("unexpected empty totals: %+v", resp.Totals)
	}
	if len(resp.Buckets) != 25 { // 非整点：首残 + 23 整点 + 尾残
		t.Fatalf("len(buckets) = %d, want 25 for non-hour-aligned 24h", len(resp.Buckets))
	}
	for i, b := range resp.Buckets {
		if !b.Covered || b.Total != 0 || b.SuccessRate != nil || b.AvgDurationMs != nil || b.ByChannel == nil {
			t.Fatalf("unexpected empty bucket[%d]: %+v", i, b)
		}
	}
	if resp.Channels == nil || len(resp.Channels) != 0 || resp.Models == nil || len(resp.Models) != 0 || resp.ModelSeries == nil || len(resp.ModelSeries) != 0 {
		t.Fatalf("expected non-nil empty slices, got channels=%#v models=%#v series=%#v", resp.Channels, resp.Models, resp.ModelSeries)
	}
}

func TestCallStats_ExactBucketParityAgainstDirectSQL_Rolling24hAndDates(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := newTestSQLLogsStore(t)

	// 固定基准时钟：2026-03-01 12:35:20 +08:00（跨平年 2 月底 -> 3 月 1 日，且非整点）
	nowRef := shanghaiTime(2026, 3, 1, 12, 35, 20)

	// 1. 超过 24h 窗口（仅出现在多日 / 2026-02-28 单日）
	insertDirectCallLog(t, store, "log-feb27", "call", shanghaiTime(2026, 2, 27, 23, 59, 59), "success", "chatgpt", "gpt-image-2.6", map[string]any{"duration_ms": 1200})
	// 2. 紧贴 24h 窗口左边界之前 1 秒（12:34:59）：必须不进入 24h 滚动窗口
	insertDirectCallLog(t, store, "log-before-24h", "call", shanghaiTime(2026, 2, 28, 12, 34, 59), "success", "chatgpt", "gpt-image-2.6", map[string]any{"duration_ms": 900})
	// 3. 24h 窗口首部残缺小时 [12:35, 13:00)：只通过 minute 桶读入
	insertDirectCallLog(t, store, "log-head-1", "call", shanghaiTime(2026, 2, 28, 12, 35, 0), "success", "chatgpt", "GPT-Image", map[string]any{"duration_ms": 1000})
	insertDirectCallLog(t, store, "log-head-2", "call", shanghaiTime(2026, 2, 28, 12, 59, 59), "failed", "chatgpt", "gpt-image", map[string]any{"elapsed_ms": 3000})
	// 4. 中间整小时 + 跨 UTC+8 午夜 + 空维度 vs 字面 "unknown" + 耗时异常/缺失/优先级 + 非 call 日志忽略
	insertDirectCallLog(t, store, "log-noncall", "system", shanghaiTime(2026, 2, 28, 15, 10, 0), "success", "chatgpt", "gpt-image-2.6", map[string]any{"duration_ms": 500})
	insertDirectCallLog(t, store, "log-midnight-prev", "call", shanghaiTime(2026, 2, 28, 23, 50, 0), "limited", "vivify", "vivify-pro", map[string]any{"duration_ms": 4000, "elapsed_ms": 9999}) // duration_ms 优先
	insertDirectCallLog(t, store, "log-midnight-next", "call", shanghaiTime(2026, 3, 1, 0, 5, 0), "success", "igly", "igly-v1", map[string]any{"duration_ms": 0, "elapsed_ms": -5})              // 非正耗时不计入样本
	insertDirectCallLog(t, store, "log-empty-dims", "call", shanghaiTime(2026, 3, 1, 0, 20, 0), "unknown", "", "", map[string]any{"duration_ms": "invalid"})                                       // 空渠道/空模型
	insertDirectCallLog(t, store, "log-literal-unknown", "call", shanghaiTime(2026, 3, 1, 0, 25, 0), "", "unknown", "unknown", map[string]any{"duration_ms": 86400001})                            // 字面 "unknown" + 超上界耗时忽略
	// 加权平均测试：桶 A 1 条 100ms，桶 B 3 条 500ms -> 加权均值为 (100+1500)/4=400ms，而简单桶均值为 (100+500)/2=300ms
	insertDirectCallLog(t, store, "log-weight-a", "call", shanghaiTime(2026, 3, 1, 9, 10, 0), "success", "vivify", "vivify-fast", map[string]any{"duration_ms": 100})
	insertDirectCallLog(t, store, "log-weight-b1", "call", shanghaiTime(2026, 3, 1, 10, 10, 0), "success", "vivify", "vivify-fast", map[string]any{"duration_ms": 500})
	insertDirectCallLog(t, store, "log-weight-b2", "call", shanghaiTime(2026, 3, 1, 10, 20, 0), "success", "vivify", "vivify-fast", map[string]any{"duration_ms": 500})
	insertDirectCallLog(t, store, "log-weight-b3", "call", shanghaiTime(2026, 3, 1, 10, 30, 0), "success", "vivify", "vivify-fast", map[string]any{"duration_ms": 500})
	// 5. 尾部残缺小时 [12:00, 12:35)：只读完整分钟，12:35:10 正在进行的分钟必须被排除！
	insertDirectCallLog(t, store, "log-tail-in", "call", shanghaiTime(2026, 3, 1, 12, 34, 59), "success", "chatgpt", "gpt-image-2.6", map[string]any{"duration_ms": 2000})
	insertDirectCallLog(t, store, "log-tail-current-min", "call", shanghaiTime(2026, 3, 1, 12, 35, 10), "success", "chatgpt", "gpt-image-2.6", map[string]any{"duration_ms": 7777})

	currentNow := nowRef
	engine, err := NewCallStatsEngine(store, nil, CallStatsConfig{
		Now: func() time.Time { return currentNow },
	})
	if err != nil {
		t.Fatalf("NewCallStatsEngine: %v", err)
	}
	if err := engine.RunOnce(ctx); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}

	// 验证非整点 24h 滚动窗口
	resp24h, err := engine.QueryOverviewStats(ctx, OverviewStatsRequest{RangeMode: OverviewRangeMode24h})
	if err != nil {
		t.Fatalf("QueryOverviewStats(24h): %v", err)
	}
	if !resp24h.Coverage.Complete || resp24h.RangeMode != "24h" || resp24h.Granularity != "hour" {
		t.Fatalf("unexpected 24h metadata: mode=%s gran=%s cov=%+v", resp24h.RangeMode, resp24h.Granularity, resp24h.Coverage)
	}
	if resp24h.From != "2026-02-28T12:35:00+08:00" || resp24h.ToExclusive != "2026-03-01T12:35:00+08:00" {
		t.Fatalf("unexpected 24h bounds: from=%s to=%s", resp24h.From, resp24h.ToExclusive)
	}
	assertResponseMatchesDirectRef(t, resp24h, directAggregateCallLogs(t, store, resp24h))

	// 验证大小写不同模型（GPT-Image vs gpt-image）及空模型 vs 字面 "unknown" 均独立存在
	modelFound := map[string]OverviewStatsModelItem{}
	for _, m := range resp24h.Models {
		key := fmt.Sprintf("%t:%s", m.Present, m.Model)
		modelFound[key] = m
	}
	for _, wantKey := range []string{"true:GPT-Image", "true:gpt-image", "true:unknown", "false:"} {
		if _, ok := modelFound[wantKey]; !ok {
			t.Fatalf("missing distinct model entry %q in %+v", wantKey, resp24h.Models)
		}
	}
	// 验证空渠道 vs 字面 "unknown" 渠道均独立存在
	chFound := map[string]OverviewStatsChannelItem{}
	for _, ch := range resp24h.Channels {
		chFound[fmt.Sprintf("%t:%s", ch.Present, ch.ChannelID)] = ch
	}
	for _, wantKey := range []string{"true:unknown", "false:"} {
		if _, ok := chFound[wantKey]; !ok {
			t.Fatalf("missing distinct channel entry %q in %+v", wantKey, resp24h.Channels)
		}
	}
	// 验证加权均值（vivify-fast 应为 400.0ms 而非 300.0ms）
	vf := modelFound["true:vivify-fast"]
	wantVF := 400.0
	assertFloatPtrEqual(t, "vivify-fast weighted avg_duration_ms", vf.AvgDurationMs, &wantVF)

	// 验证过去完整单日（2026-02-28）
	respPastDay, err := engine.QueryOverviewStats(ctx, OverviewStatsRequest{
		RangeMode: OverviewRangeModeDates,
		StartDate: "2026-02-28",
		EndDate:   "2026-02-28",
	})
	if err != nil {
		t.Fatalf("QueryOverviewStats(2026-02-28): %v", err)
	}
	if respPastDay.RangeMode != "day" || respPastDay.Granularity != "hour" || len(respPastDay.Buckets) != 24 || !respPastDay.Coverage.Complete {
		t.Fatalf("unexpected past day metadata: mode=%s gran=%s buckets=%d cov=%+v", respPastDay.RangeMode, respPastDay.Granularity, len(respPastDay.Buckets), respPastDay.Coverage)
	}
	for i, b := range respPastDay.Buckets {
		if !b.Covered {
			t.Fatalf("past day bucket[%d] should be covered", i)
		}
	}
	assertResponseMatchesDirectRef(t, respPastDay, directAggregateCallLogs(t, store, respPastDay))

	// 验证进行中今日（2026-03-01）：00..12 已覆盖，13..23 未覆盖，且不含 12:35:10
	respToday, err := engine.QueryOverviewStats(ctx, OverviewStatsRequest{
		RangeMode: OverviewRangeModeDates,
		StartDate: "2026-03-01",
		EndDate:   "2026-03-01",
	})
	if err != nil {
		t.Fatalf("QueryOverviewStats(today): %v", err)
	}
	if respToday.ToExclusive != "2026-03-01T12:35:00+08:00" || !respToday.Coverage.Complete {
		t.Fatalf("unexpected today bounds/coverage: to=%s cov=%+v", respToday.ToExclusive, respToday.Coverage)
	}
	for i := 0; i <= 12; i++ {
		if !respToday.Buckets[i].Covered {
			t.Fatalf("today bucket[%d] should be covered", i)
		}
	}
	for i := 13; i < 24; i++ {
		if respToday.Buckets[i].Covered {
			t.Fatalf("today future bucket[%d] must NOT be covered", i)
		}
	}
	assertResponseMatchesDirectRef(t, respToday, directAggregateCallLogs(t, store, respToday))

	// 验证跨月多日（2026-02-27 .. 2026-03-01）
	respMulti, err := engine.QueryOverviewStats(ctx, OverviewStatsRequest{
		RangeMode: OverviewRangeModeDates,
		StartDate: "2026-02-27",
		EndDate:   "2026-03-01",
	})
	if err != nil {
		t.Fatalf("QueryOverviewStats(multi_day): %v", err)
	}
	if respMulti.RangeMode != "multi_day" || respMulti.Granularity != "day" || len(respMulti.Buckets) != 3 || !respMulti.Coverage.Complete {
		t.Fatalf("unexpected multi_day metadata: %+v", respMulti)
	}
	if respMulti.Buckets[0].Label != "2026-02-27" || respMulti.Buckets[1].Label != "2026-02-28" || respMulti.Buckets[2].Label != "2026-03-01" {
		t.Fatalf("unexpected day labels: %s, %s, %s", respMulti.Buckets[0].Label, respMulti.Buckets[1].Label, respMulti.Buckets[2].Label)
	}
	assertResponseMatchesDirectRef(t, respMulti, directAggregateCallLogs(t, store, respMulti))

	// 推进时钟至整点 13:00:40+08:00：验证整点 24h 恰好 24 桶且零重复（包含 12:35:10 这条日志）
	currentNow = shanghaiTime(2026, 3, 1, 13, 0, 40)
	if err := engine.RunOnce(ctx); err != nil {
		t.Fatalf("RunOnce at hour boundary: %v", err)
	}
	respAligned, err := engine.QueryOverviewStats(ctx, OverviewStatsRequest{RangeMode: OverviewRangeMode24h})
	if err != nil {
		t.Fatalf("QueryOverviewStats(aligned 24h): %v", err)
	}
	if len(respAligned.Buckets) != 24 || respAligned.From != "2026-02-28T13:00:00+08:00" || respAligned.ToExclusive != "2026-03-01T13:00:00+08:00" {
		t.Fatalf("unexpected aligned 24h: buckets=%d from=%s to=%s", len(respAligned.Buckets), respAligned.From, respAligned.ToExclusive)
	}
	assertResponseMatchesDirectRef(t, respAligned, directAggregateCallLogs(t, store, respAligned))
}

// 不使用 t.Parallel()，因为本测试切换进程全局 time.Local 验证字节级时区无关性。
func TestCallStats_TimezoneIndependenceAcrossTimeLocal(t *testing.T) {
	ctx := context.Background()
	store := newTestSQLLogsStore(t)

	fixedNow := shanghaiTime(2026, 3, 10, 12, 30, 0)
	insertDirectCallLog(t, store, "tz-1", "call", shanghaiTime(2026, 3, 9, 23, 55, 0), "success", "chatgpt", "gpt-image-2.6", map[string]any{"duration_ms": 1200})
	insertDirectCallLog(t, store, "tz-2", "call", shanghaiTime(2026, 3, 10, 0, 5, 0), "failed", "vivify", "vivify-pro", map[string]any{"duration_ms": 800})
	insertDirectCallLog(t, store, "tz-3", "call", shanghaiTime(2026, 3, 10, 12, 15, 0), "success", "igly", "igly-v1", map[string]any{"duration_ms": 400})

	engine, err := NewCallStatsEngine(store, nil, CallStatsConfig{
		Now: func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("NewCallStatsEngine: %v", err)
	}
	if err := engine.RunOnce(ctx); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}

	origLocal := time.Local
	defer func() { time.Local = origLocal }()

	zones := []*time.Location{
		time.UTC,
		time.FixedZone("EST", -5*3600),
		time.FixedZone("JST", 9*3600),
		asiaShanghaiZone,
	}
	queries := []OverviewStatsRequest{
		{RangeMode: OverviewRangeMode24h},
		{RangeMode: OverviewRangeModeDates, StartDate: "2026-03-10", EndDate: "2026-03-10"},
		{RangeMode: OverviewRangeModeDates, StartDate: "2026-03-09", EndDate: "2026-03-10"},
	}

	for _, q := range queries {
		var baseline []byte
		for _, loc := range zones {
			time.Local = loc
			resp, err := engine.QueryOverviewStats(ctx, q)
			if err != nil {
				t.Fatalf("query %+v in zone %s failed: %v", q, loc, err)
			}
			raw, err := json.Marshal(resp)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			if baseline == nil {
				baseline = raw
			} else if string(raw) != string(baseline) {
				t.Fatalf("timezone drift for %+v in %s:\ngot:  %s\nwant: %s", q, loc, string(raw), string(baseline))
			}
		}
	}
}

func TestCallStats_Top20ModelsAndTop8SeriesTruncationAndActiveCount(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := newTestSQLLogsStore(t)

	fixedNow := shanghaiTime(2026, 3, 10, 15, 0, 0)
	// 25 个命名模型，调用数依次递减（25..1），另加 3 条未标模型调用
	for m := 1; m <= 25; m++ {
		count := 26 - m
		for k := 0; k < count; k++ {
			insertDirectCallLog(t, store, fmt.Sprintf("m%02d-%02d", m, k), "call",
				shanghaiTime(2026, 3, 10, 10+(k%4), 15, 0),
				"success", "chatgpt", fmt.Sprintf("model-%02d", m),
				map[string]any{"duration_ms": 100 * m})
		}
	}
	for k := 0; k < 3; k++ {
		insertDirectCallLog(t, store, fmt.Sprintf("unnamed-%d", k), "call",
			shanghaiTime(2026, 3, 10, 11, 20, 0), "failed", "", "", nil)
	}

	engine, err := NewCallStatsEngine(store, nil, CallStatsConfig{
		Now: func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("NewCallStatsEngine: %v", err)
	}
	if err := engine.RunOnce(ctx); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}

	resp, err := engine.QueryOverviewStats(ctx, OverviewStatsRequest{
		RangeMode: OverviewRangeModeDates,
		StartDate: "2026-03-10",
		EndDate:   "2026-03-10",
	})
	if err != nil {
		t.Fatalf("QueryOverviewStats: %v", err)
	}
	if resp.Totals.ActiveModelCount != 25 {
		t.Fatalf("active_model_count = %d, want 25 (counted before Top 20 truncation)", resp.Totals.ActiveModelCount)
	}
	if len(resp.Models) != 22 { // Top 20 + __other__ + unnamed
		t.Fatalf("len(models) = %d, want 22", len(resp.Models))
	}
	if !resp.Models[20].IsOther || resp.Models[20].Model != OverviewOtherModelKey || !resp.Models[20].Present {
		t.Fatalf("models[20] should be __other__, got %+v", resp.Models[20])
	}
	if resp.Models[20].Total != 15 { // 5+4+3+2+1 = 15
		t.Fatalf("models[20].total = %d, want 15", resp.Models[20].Total)
	}
	if resp.Models[21].Present || resp.Models[21].IsOther || resp.Models[21].Total != 3 {
		t.Fatalf("models[21] should be unnamed model with total=3, got %+v", resp.Models[21])
	}
	if len(resp.ModelSeries) != 10 { // Top 8 + __other__ + unnamed
		t.Fatalf("len(model_series) = %d, want 10", len(resp.ModelSeries))
	}
	if !resp.ModelSeries[8].IsOther || resp.ModelSeries[8].Model != OverviewOtherModelKey {
		t.Fatalf("model_series[8] should be __other__, got %+v", resp.ModelSeries[8])
	}
	if resp.ModelSeries[9].Present || resp.ModelSeries[9].Total != 3 {
		t.Fatalf("model_series[9] should be unnamed with total=3, got %+v", resp.ModelSeries[9])
	}
	assertResponseMatchesDirectRef(t, resp, directAggregateCallLogs(t, store, resp))
}

func TestCallStats_BackfillLiveMutualExclusionAndRestartResume(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), storage.DefaultSQLiteFileName)
	store := openTestLogsSQLStore(t, dbPath, "jm_stats_restart_01", storage.OpenModeInitializeFresh)
	defer func() { _ = store.Close() }()

	fixedNow := shanghaiTime(2026, 3, 10, 12, 30, 0)
	// 预置 12 条历史调用日志
	for i := 1; i <= 12; i++ {
		insertDirectCallLog(t, store, fmt.Sprintf("hist-%02d", i), "call",
			shanghaiTime(2026, 3, 10, i%12, 10, 0), "success", "chatgpt", "gpt-image-2.6", map[string]any{"duration_ms": 1000})
	}

	logsDom, err := NewSQLLogsDomain(ctx, store, SQLLogsConfig{
		Clock: func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("NewSQLLogsDomain: %v", err)
	}
	defer func() { _ = logsDom.Close(context.Background()) }()

	// BatchSize=4, BackfillBudgetPerTick=1：需要 3 轮才能补完 12 条历史日志
	eng1, err := NewCallStatsEngine(store, logsDom, CallStatsConfig{
		BatchSize:             4,
		BackfillBudgetPerTick: 1,
		Now:                   func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("NewCallStatsEngine(1): %v", err)
	}

	// 第 1 轮：确立边界 H=12 并补 1..4
	if err := eng1.RunOnce(ctx); err != nil {
		t.Fatalf("eng1.RunOnce(1): %v", err)
	}
	var st1 storage.CallStatsStateRow
	if err := store.DB().Where("id = ?", storage.CallStatsStateRowID).First(&st1).Error; err != nil {
		t.Fatal(err)
	}
	if st1.BoundarySeqID != 12 || st1.BackfillCursor != 4 || st1.BackfillDone || st1.LiveCursor != 12 || st1.Status != storage.CallStatsStatusBuilding {
		t.Fatalf("unexpected state after tick 1: %+v", st1)
	}
	gen1 := st1.Generation

	// 回填未完成期间查询：不可声称完整，且所有桶 covered=false
	midResp, err := eng1.QueryOverviewStats(ctx, OverviewStatsRequest{
		RangeMode: OverviewRangeModeDates,
		StartDate: "2026-03-10",
		EndDate:   "2026-03-10",
	})
	if err != nil {
		t.Fatalf("mid QueryOverviewStats: %v", err)
	}
	if midResp.Coverage.Status != storage.CallStatsStatusBuilding || midResp.Coverage.Complete || midResp.Coverage.BackfillDone {
		t.Fatalf("mid-backfill must report building & incomplete: %+v", midResp.Coverage)
	}
	if midResp.Totals.Total != 4 {
		t.Fatalf("mid-backfill partial total = %d, want 4", midResp.Totals.Total)
	}
	for i, b := range midResp.Buckets {
		if b.Covered {
			t.Fatalf("mid-backfill bucket[%d] must not claim covered", i)
		}
	}

	// 追加 3 条实时日志（seq_id 13..15）
	for i := 1; i <= 3; i++ {
		if err := logsDom.AppendCall(ctx, map[string]any{
			"id":   fmt.Sprintf("live-%02d", i),
			"time": shanghaiTime(2026, 3, 10, 12, 10+i, 0).Format("2006-01-02 15:04:05"),
			"detail": map[string]any{
				"channel":     "vivify",
				"model":       "vivify-pro",
				"status":      "success",
				"duration_ms": 2000,
			},
		}); err != nil {
			t.Fatalf("AppendCall live-%d: %v", i, err)
		}
	}
	if err := logsDom.Flush(ctx); err != nil {
		t.Fatalf("Flush live logs: %v", err)
	}

	// 模拟进程重启：构造全新引擎实例继续同一有效代次
	eng2, err := NewCallStatsEngine(store, logsDom, CallStatsConfig{
		BatchSize:             4,
		BackfillBudgetPerTick: 1,
		Now:                   func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("NewCallStatsEngine(2): %v", err)
	}

	// 第 2 轮：优先追新（13..15）+ 再补 1 批历史（5..8），绝不重扫 1..4
	if err := eng2.RunOnce(ctx); err != nil {
		t.Fatalf("eng2.RunOnce(2): %v", err)
	}
	var st2 storage.CallStatsStateRow
	if err := store.DB().Where("id = ?", storage.CallStatsStateRowID).First(&st2).Error; err != nil {
		t.Fatal(err)
	}
	if st2.Generation != gen1 || st2.LiveCursor != 15 || st2.BackfillCursor != 8 || st2.BackfillDone {
		t.Fatalf("unexpected state after restart tick 2: %+v", st2)
	}

	// 第 3 轮：补完 9..12，进入 ready
	if err := eng2.RunOnce(ctx); err != nil {
		t.Fatalf("eng2.RunOnce(3): %v", err)
	}
	var st3 storage.CallStatsStateRow
	if err := store.DB().Where("id = ?", storage.CallStatsStateRowID).First(&st3).Error; err != nil {
		t.Fatal(err)
	}
	if st3.Generation != gen1 || !st3.BackfillDone || st3.Status != storage.CallStatsStatusReady || st3.BackfillCursor != 12 || st3.LiveCursor != 15 {
		t.Fatalf("unexpected final state: %+v", st3)
	}

	finalResp, err := eng2.QueryOverviewStats(ctx, OverviewStatsRequest{
		RangeMode: OverviewRangeModeDates,
		StartDate: "2026-03-10",
		EndDate:   "2026-03-10",
	})
	if err != nil {
		t.Fatalf("final QueryOverviewStats: %v", err)
	}
	if !finalResp.Coverage.Complete || finalResp.Totals.Total != 15 {
		t.Fatalf("expected complete total=15, got cov=%+v total=%d", finalResp.Coverage, finalResp.Totals.Total)
	}
	assertResponseMatchesDirectRef(t, finalResp, directAggregateCallLogs(t, store, finalResp))
}

func TestCallStats_DeleteReconciliation_AppliedUnappliedMissingAndBulk(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := newTestSQLLogsStore(t)
	fixedNow := shanghaiTime(2026, 3, 10, 14, 25, 0)

	logsDom, err := NewSQLLogsDomain(ctx, store, SQLLogsConfig{
		Clock: func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("NewSQLLogsDomain: %v", err)
	}
	defer func() { _ = logsDom.Close(context.Background()) }()

	// 子用例 A：已统计应用的日志删除 -> 同事务精准扣减且 generation 不变
	insertDirectCallLog(t, store, "del-a1", "call", shanghaiTime(2026, 3, 10, 13, 10, 0), "success", "chatgpt", "gpt-image-2.6", map[string]any{"duration_ms": 1000})
	insertDirectCallLog(t, store, "del-a2", "call", shanghaiTime(2026, 3, 10, 13, 10, 0), "failed", "chatgpt", "gpt-image-2.6", map[string]any{"duration_ms": 3000})
	insertDirectCallLog(t, store, "del-a3", "call", shanghaiTime(2026, 3, 10, 14, 10, 0), "success", "vivify", "vivify-only", map[string]any{"duration_ms": 500})

	engine, err := NewCallStatsEngine(store, logsDom, CallStatsConfig{
		BatchSize:             2,
		BackfillBudgetPerTick: 1,
		Now:                   func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatal(err)
	}
	// 两轮补完 3 条
	if err := engine.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if err := engine.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}

	var stBefore storage.CallStatsStateRow
	if err := store.DB().Where("id = ?", storage.CallStatsStateRowID).First(&stBefore).Error; err != nil {
		t.Fatal(err)
	}
	if !stBefore.BackfillDone {
		t.Fatalf("expected backfill done, got %+v", stBefore)
	}

	// 删除 del-a2（部分扣减）与 del-a3（整桶归零移除）
	delRes, err := logsDom.Delete(ctx, []string{"del-a2", "del-a3"}, WriteMeta{}, Actor{ID: "admin"})
	if err != nil || delRes.Removed != 2 {
		t.Fatalf("Delete applied logs: res=%+v err=%v", delRes, err)
	}

	var stAfter storage.CallStatsStateRow
	if err := store.DB().Where("id = ?", storage.CallStatsStateRowID).First(&stAfter).Error; err != nil {
		t.Fatal(err)
	}
	if stAfter.Generation != stBefore.Generation || stAfter.Revision <= stBefore.Revision || stAfter.Status != storage.CallStatsStatusReady {
		t.Fatalf("expected in-place decrement keeping generation: before=%+v after=%+v", stBefore, stAfter)
	}

	respA, err := engine.QueryOverviewStats(ctx, OverviewStatsRequest{RangeMode: OverviewRangeMode24h})
	if err != nil {
		t.Fatal(err)
	}
	if respA.Totals.Total != 1 || len(respA.Channels) != 1 || respA.Channels[0].ChannelID != "chatgpt" {
		t.Fatalf("unexpected stats after applied delete: totals=%+v channels=%+v", respA.Totals, respA.Channels)
	}
	assertResponseMatchesDirectRef(t, respA, directAggregateCallLogs(t, store, respA))

	// 子用例 B：删尚未被统计应用的行（未追新行）不误扣
	insertDirectCallLog(t, store, "del-unapplied", "call", shanghaiTime(2026, 3, 10, 14, 20, 0), "success", "igly", "igly-v1", map[string]any{"duration_ms": 600})
	if _, err := logsDom.Delete(ctx, []string{"del-unapplied"}, WriteMeta{}, Actor{ID: "admin"}); err != nil {
		t.Fatalf("Delete unapplied log: %v", err)
	}
	if err := engine.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	respB, err := engine.QueryOverviewStats(ctx, OverviewStatsRequest{RangeMode: OverviewRangeMode24h})
	if err != nil {
		t.Fatal(err)
	}
	if respB.Totals.Total != 1 {
		t.Fatalf("unapplied delete corrupted total=%d, want 1", respB.Totals.Total)
	}
	assertResponseMatchesDirectRef(t, respB, directAggregateCallLogs(t, store, respB))

	// 子用例 C：目标桶意外缺失 -> 删日志同事务回退切换失效代次重建
	if err := store.DB().Where("granularity = ?", storage.CallStatsGranularityHour).Delete(&storage.CallStatRow{}).Error; err != nil {
		t.Fatal(err)
	}
	prevGenC := stAfter.Generation
	if _, err := logsDom.Delete(ctx, []string{"del-a1"}, WriteMeta{}, Actor{ID: "admin"}); err != nil {
		t.Fatalf("Delete with missing bucket: %v", err)
	}
	var stC storage.CallStatsStateRow
	if err := store.DB().Where("id = ?", storage.CallStatsStateRowID).First(&stC).Error; err != nil {
		t.Fatal(err)
	}
	if stC.Status != storage.CallStatsStatusInvalidated || stC.Generation <= prevGenC {
		t.Fatalf("expected invalidation fallback on missing bucket: prevGen=%d st=%+v", prevGenC, stC)
	}

	// 子用例 D：批量 >200 条调用日志删除直接走失效重建
	idsToDelete := make([]string, 0, 205)
	for i := 0; i < 210; i++ {
		id := fmt.Sprintf("bulk-%03d", i)
		insertDirectCallLog(t, store, id, "call", shanghaiTime(2026, 3, 10, 11, i%60, 0), "success", "chatgpt", "gpt-image-2.6", map[string]any{"duration_ms": 200})
		if i < 205 {
			idsToDelete = append(idsToDelete, id)
		}
	}
	engineBulk, err := NewCallStatsEngine(store, logsDom, CallStatsConfig{
		BatchSize:             500,
		BackfillBudgetPerTick: 2,
		Now:                   func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := engineBulk.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	var stBeforeBulk storage.CallStatsStateRow
	if err := store.DB().Where("id = ?", storage.CallStatsStateRowID).First(&stBeforeBulk).Error; err != nil {
		t.Fatal(err)
	}

	delBulk, err := logsDom.Delete(ctx, idsToDelete, WriteMeta{}, Actor{ID: "admin"})
	if err != nil || delBulk.Removed != 205 {
		t.Fatalf("bulk delete failed: res=%+v err=%v", delBulk, err)
	}
	var stAfterBulk storage.CallStatsStateRow
	if err := store.DB().Where("id = ?", storage.CallStatsStateRowID).First(&stAfterBulk).Error; err != nil {
		t.Fatal(err)
	}
	if stAfterBulk.Status != storage.CallStatsStatusInvalidated || stAfterBulk.Generation <= stBeforeBulk.Generation {
		t.Fatalf("bulk delete (>200) must invalidate generation: before=%+v after=%+v", stBeforeBulk, stAfterBulk)
	}
	// 重建后精确匹配剩余 5 条
	if err := engineBulk.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	respD, err := engineBulk.QueryOverviewStats(ctx, OverviewStatsRequest{RangeMode: OverviewRangeMode24h})
	if err != nil {
		t.Fatal(err)
	}
	if respD.Totals.Total != 5 || !respD.Coverage.Complete {
		t.Fatalf("rebuilt bulk stats mismatch: total=%d cov=%+v", respD.Totals.Total, respD.Coverage)
	}
	assertResponseMatchesDirectRef(t, respD, directAggregateCallLogs(t, store, respD))
}

func TestCallStats_InvalidateOnRestoreHidesOldGenerationAndRebuilds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := newTestSQLLogsStore(t)
	fixedNow := shanghaiTime(2026, 3, 10, 10, 0, 0)

	insertDirectCallLog(t, store, "old-1", "call", shanghaiTime(2026, 3, 10, 8, 10, 0), "success", "chatgpt", "old-model", map[string]any{"duration_ms": 1000})
	engine, err := NewCallStatsEngine(store, nil, CallStatsConfig{
		Now: func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}

	// 模拟恢复事务：调用 InvalidateCallStatsTx 并替换源日志表
	if err := store.WithTx(ctx, func(tx *gorm.DB) error {
		if _, err := storage.InvalidateCallStatsTx(tx, fixedNow.UTC().UnixMilli()); err != nil {
			return err
		}
		return tx.Exec("DELETE FROM " + storage.TableCallLogs).Error
	}); err != nil {
		t.Fatalf("simulate restore invalidation: %v", err)
	}
	insertDirectCallLog(t, store, "new-1", "call", shanghaiTime(2026, 3, 10, 9, 10, 0), "failed", "igly", "new-model", map[string]any{"duration_ms": 500})

	// 失效后、重建前查询：绝不可暴露任何旧代数据！
	invResp, err := engine.QueryOverviewStats(ctx, OverviewStatsRequest{RangeMode: OverviewRangeMode24h})
	if err != nil {
		t.Fatalf("QueryOverviewStats during invalidated: %v", err)
	}
	if invResp.Coverage.Status != storage.CallStatsStatusInvalidated || invResp.Coverage.Complete || invResp.Totals.Total != 0 || len(invResp.Models) != 0 {
		t.Fatalf("invalidated state leaked stale data: cov=%+v totals=%+v models=%+v", invResp.Coverage, invResp.Totals, invResp.Models)
	}

	// 重建后精确展示新库数据
	if err := engine.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	rebuilt, err := engine.QueryOverviewStats(ctx, OverviewStatsRequest{RangeMode: OverviewRangeMode24h})
	if err != nil {
		t.Fatal(err)
	}
	if !rebuilt.Coverage.Complete || rebuilt.Totals.Total != 1 || len(rebuilt.Models) != 1 || rebuilt.Models[0].Model != "new-model" {
		t.Fatalf("rebuilt response mismatch: %+v", rebuilt)
	}
	assertResponseMatchesDirectRef(t, rebuilt, directAggregateCallLogs(t, store, rebuilt))
}

func TestCallStats_MinuteRetentionCleanupPreservesSourceLogsAndMarksBoundaryGap(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := newTestSQLLogsStore(t)

	t0 := shanghaiTime(2026, 3, 10, 12, 35, 0)
	currentNow := t0
	// 插入 3 条日志：1 条位于 t0 - 1h，随后把时钟推前 30 小时让其分钟桶过期
	insertDirectCallLog(t, store, "old-min-1", "call", t0.Add(-1*time.Hour), "success", "chatgpt", "gpt-image-2.6", map[string]any{"duration_ms": 500})

	engine, err := NewCallStatsEngine(store, nil, CallStatsConfig{
		MinuteRetentionHours: 25,
		Now:                  func() time.Time { return currentNow },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}

	var minCntBefore int64
	if err := store.DB().Model(&storage.CallStatRow{}).Where("granularity = ?", storage.CallStatsGranularityMinute).Count(&minCntBefore).Error; err != nil {
		t.Fatal(err)
	}
	if minCntBefore != 1 {
		t.Fatalf("minute rows before expiry = %d, want 1", minCntBefore)
	}

	// 时钟前进 30 小时：该分钟桶过期并应被小批清理，但源日志与小时桶完好保留
	currentNow = t0.Add(30 * time.Hour)
	if err := engine.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	var minCntAfter, hourCntAfter, srcCntAfter int64
	_ = store.DB().Model(&storage.CallStatRow{}).Where("granularity = ?", storage.CallStatsGranularityMinute).Count(&minCntAfter).Error
	_ = store.DB().Model(&storage.CallStatRow{}).Where("granularity = ?", storage.CallStatsGranularityHour).Count(&hourCntAfter).Error
	_ = store.DB().Model(&storage.CallLogRow{}).Count(&srcCntAfter).Error
	if minCntAfter != 0 || hourCntAfter != 1 || srcCntAfter != 1 {
		t.Fatalf("after minute cleanup: min=%d hour=%d src=%d, want 0/1/1", minCntAfter, hourCntAfter, srcCntAfter)
	}

	// 模拟 minute_retention_min 大于 24h 非整点起点的场景：首桶必须标记 covered=false 且 complete=false
	wmMin := floorDivInt64(currentNow.UTC().UnixMilli(), 60_000)
	fromMin := wmMin - 1440
	if err := store.DB().Model(&storage.CallStatsStateRow{}).
		Where("id = ?", storage.CallStatsStateRowID).
		Update("minute_retention_min", fromMin+10).Error; err != nil {
		t.Fatal(err)
	}
	gapResp, err := engine.QueryOverviewStats(ctx, OverviewStatsRequest{RangeMode: OverviewRangeMode24h})
	if err != nil {
		t.Fatal(err)
	}
	if gapResp.Coverage.Complete {
		t.Fatalf("expected complete=false when minute_retention_min > fromMin: %+v", gapResp.Coverage)
	}
	if gapResp.Buckets[0].Covered {
		t.Fatalf("expected head partial bucket covered=false, got true")
	}
	if !gapResp.Buckets[1].Covered {
		t.Fatalf("expected middle full-hour bucket covered=true, got false")
	}
	if gapResp.Coverage.Notice == "" {
		t.Fatal("expected non-empty coverage notice on minute retention gap")
	}
}

func TestCallStats_LogQueueDroppedAlertSurfacedAndQueryNeverScansCallLogs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := newTestSQLLogsStore(t)
	fixedNow := shanghaiTime(2026, 3, 10, 12, 0, 0)

	// 构造极小队列 + 模拟写库超时以稳定触发 dropped 与 uncertain 计数
	var blockWrite atomic.Bool
	blockWrite.Store(true)
	logsDom, err := NewSQLLogsDomain(ctx, store, SQLLogsConfig{
		QueueCapacity:    2,
		BatchSize:        2,
		FlushInterval:    10 * time.Millisecond,
		WriteTimeout:     30 * time.Millisecond,
		MaxRetries:       -1,
		BaseRetryBackoff: -1,
		Clock:            func() time.Time { return fixedNow },
		BatchWriter: func(wctx context.Context, rows []storage.CallLogRow) error {
			if blockWrite.Load() {
				return context.DeadlineExceeded
			}
			return store.WithTx(wctx, func(tx *gorm.DB) error {
				return tx.Create(&rows).Error
			})
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = logsDom.Close(context.Background()) }()

	for i := 0; i < 6; i++ {
		_ = logsDom.AppendCall(ctx, map[string]any{
			"id":   fmt.Sprintf("drop-%d", i),
			"time": shanghaiTime(2026, 3, 10, 11, 10, 0).Format("2006-01-02 15:04:05"),
			"detail": map[string]any{
				"channel": "chatgpt",
				"model":   "gpt-image-2.6",
				"status":  "success",
			},
		})
	}
	waitUntil(t, 10*time.Second, "dropped & uncertain counters recorded", func() bool {
		d, u := logsDom.StatsDiagnostics()
		return d > 0 && u > 0
	})

	engine, err := NewCallStatsEngine(store, logsDom, CallStatsConfig{
		Now: func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}

	// 绕过统计推进直接往 jm_call_logs 插一条未消费日志：验证 QueryOverviewStats 绝不扫描 jm_call_logs 做冷回退
	insertDirectCallLog(t, store, "unprocessed-secret-row", "call", shanghaiTime(2026, 3, 10, 11, 30, 0), "success", "igly", "never-scanned", map[string]any{"duration_ms": 100})

	resp, err := engine.QueryOverviewStats(ctx, OverviewStatsRequest{RangeMode: OverviewRangeMode24h})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Totals.Total != 0 {
		t.Fatalf("query scanned jm_call_logs directly! got total=%d, want 0", resp.Totals.Total)
	}
	dropped, uncertain := logsDom.StatsDiagnostics()
	if resp.Coverage.LogDroppedCount != dropped || resp.Coverage.LogUncertainCount != uncertain {
		t.Fatalf("coverage diagnostics = (%d,%d), want (%d,%d)", resp.Coverage.LogDroppedCount, resp.Coverage.LogUncertainCount, dropped, uncertain)
	}
	if !strings.Contains(resp.Coverage.Notice, "丢弃") {
		t.Fatalf("expected drop warning notice, got %q", resp.Coverage.Notice)
	}
}

func TestCallStats_SingleflightConcurrencyPauseAndNonBlockingAppend(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := newTestSQLLogsStore(t)
	fixedNow := shanghaiTime(2026, 3, 10, 12, 30, 0)

	logsDom, err := NewSQLLogsDomain(ctx, store, SQLLogsConfig{
		QueueCapacity: 2048,
		BatchSize:     64,
		FlushInterval: 20 * time.Millisecond,
		Clock:         func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = logsDom.Close(context.Background()) }()

	engine, err := NewCallStatsEngine(store, logsDom, CallStatsConfig{
		BatchSize:             100,
		TickInterval:          20 * time.Millisecond,
		BackfillBudgetPerTick: 2,
		MaxReadConcurrency:    4,
		Now:                   func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatal(err)
	}
	logsDom.SetOnBatchFlushed(engine.NotifyNewLogs)
	engine.Start(ctx)
	defer func() { _ = engine.Stop(context.Background()) }()

	// 快速非阻塞入队 300 条日志：先验证统计引擎暂停态下 AppendCall 仍可完整非阻塞入队，
	// 再恢复统计引擎并附带 30s 死锁保护上限（避免 4-vCPU -race 26 包并行抢核导致 2s 墙钟误报）
	if err := engine.PauseAndDrain(ctx); err != nil {
		t.Fatalf("PauseAndDrain before non-blocking append check: %v", err)
	}
	startAppend := time.Now()
	for i := 0; i < 300; i++ {
		if err := logsDom.AppendCall(ctx, map[string]any{
			"id":   fmt.Sprintf("conc-%04d", i),
			"time": shanghaiTime(2026, 3, 10, i%12, i%60, 0).Format("2006-01-02 15:04:05"),
			"detail": map[string]any{
				"channel":     []string{"chatgpt", "vivify", "igly"}[i%3],
				"model":       fmt.Sprintf("m-%d", i%5),
				"status":      []string{"success", "failed", "limited"}[i%3],
				"duration_ms": 200 + i,
			},
		}); err != nil {
			t.Fatalf("AppendCall(%d): %v", i, err)
		}
	}
	if elapsed := time.Since(startAppend); elapsed > 30*time.Second {
		t.Fatalf("AppendCall deadlocked or blocked too long: %v", elapsed)
	}
	engine.Resume()

	// 并发 24 路单飞查询叠加后台统计追新，不允许返回数据竞争或异常错误
	var wg sync.WaitGroup
	errCh := make(chan error, 24)
	for g := 0; g < 24; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			req := OverviewStatsRequest{RangeMode: OverviewRangeMode24h}
			if id%2 == 1 {
				req = OverviewStatsRequest{RangeMode: OverviewRangeModeDates, StartDate: "2026-03-10", EndDate: "2026-03-10"}
			}
			_, qErr := engine.QueryOverviewStats(ctx, req)
			if qErr != nil && !errors.Is(qErr, ErrCallStatsBusy) {
				errCh <- qErr
			}
		}(g)
	}
	wg.Wait()
	close(errCh)
	for qErr := range errCh {
		t.Fatalf("concurrent QueryOverviewStats failed: %v", qErr)
	}

	if err := logsDom.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 15*time.Second, "engine catches up all 300 logs", func() bool {
		resp, err := engine.QueryOverviewStats(ctx, OverviewStatsRequest{RangeMode: OverviewRangeMode24h})
		return err == nil && resp.Coverage.Complete && resp.Totals.Total == 300
	})

	finalResp, err := engine.QueryOverviewStats(ctx, OverviewStatsRequest{RangeMode: OverviewRangeMode24h})
	if err != nil {
		t.Fatal(err)
	}
	assertResponseMatchesDirectRef(t, finalResp, directAggregateCallLogs(t, store, finalResp))

	// PauseAndDrain 后查询和 RunOnce 必须拒绝；Resume 后立即恢复可用
	if err := engine.PauseAndDrain(ctx); err != nil {
		t.Fatalf("PauseAndDrain: %v", err)
	}
	if _, err := engine.QueryOverviewStats(ctx, OverviewStatsRequest{RangeMode: OverviewRangeMode24h}); !errors.Is(err, ErrCallStatsPaused) {
		t.Fatalf("QueryOverviewStats while paused = %v, want ErrCallStatsPaused", err)
	}
	if err := engine.RunOnce(ctx); !errors.Is(err, ErrCallStatsPaused) {
		t.Fatalf("RunOnce while paused = %v, want ErrCallStatsPaused", err)
	}
	engine.Resume()
	afterResume, err := engine.QueryOverviewStats(ctx, OverviewStatsRequest{RangeMode: OverviewRangeMode24h})
	if err != nil || afterResume.Totals.Total != 300 {
		t.Fatalf("after Resume query failed: total=%d err=%v", afterResume.Totals.Total, err)
	}
}

func TestCallStats_LaggingLateArrivalAndZeroLeakage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := newTestSQLLogsStore(t)

	t0 := shanghaiTime(2026, 3, 10, 14, 0, 0)
	// 先建立已就绪的空库基线
	engine, err := NewCallStatsEngine(store, nil, CallStatsConfig{
		BatchSize:       5,
		LagRowThreshold: 10,
		Now:             func() time.Time { return t0 },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}

	// 突发写入 22 条日志（含敏感字段，校验输出零泄漏）
	for i := 0; i < 22; i++ {
		insertDirectCallLog(t, store, fmt.Sprintf("burst-%02d", i), "call",
			shanghaiTime(2026, 3, 10, 12, i%60, 0),
			"success", "chatgpt", "gpt-image-2.6",
			map[string]any{
				"duration_ms":   500 + i*10,
				"account_email": "secret-owner@example.com",
				"prompt":        "secret prompt text do not leak",
				"access_token":  "eyJhbGciOiJSUzI1NiIsInR5cCI6IkpXVCJ9.secretpayload.sig",
			})
	}

	// 仅执行 1 轮：消费 5 条，剩余 17 >= LagRowThreshold(10)，必须进入 lagging 且 complete=false
	if err := engine.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	lagResp, err := engine.QueryOverviewStats(ctx, OverviewStatsRequest{RangeMode: OverviewRangeMode24h})
	if err != nil {
		t.Fatal(err)
	}
	if lagResp.Coverage.Status != storage.CallStatsStatusLagging || lagResp.Coverage.Complete {
		t.Fatalf("expected lagging & incomplete, got %+v", lagResp.Coverage)
	}
	if lagResp.Coverage.Notice == "" {
		t.Fatal("expected lagging notice")
	}

	// 继续追平剩余批次 -> 恢复 ready 且完整
	for i := 0; i < 6; i++ {
		if err := engine.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	readyResp, err := engine.QueryOverviewStats(ctx, OverviewStatsRequest{RangeMode: OverviewRangeMode24h})
	if err != nil {
		t.Fatal(err)
	}
	if readyResp.Coverage.Status != storage.CallStatsStatusReady || !readyResp.Coverage.Complete || readyResp.Totals.Total != 22 {
		t.Fatalf("expected ready total=22, got cov=%+v total=%d", readyResp.Coverage, readyResp.Totals.Total)
	}

	// 验证响应 JSON 零凭据、零账号、零提示词泄漏
	rawJSON, err := json.Marshal(readyResp)
	if err != nil {
		t.Fatal(err)
	}
	rawStr := string(rawJSON)
	for _, forbidden := range []string{"secret-owner@example.com", "secret prompt", "eyJhbGciOi", "secretpayload"} {
		if strings.Contains(rawStr, forbidden) {
			t.Fatalf("overview stats response leaked forbidden substring %q", forbidden)
		}
	}

	// 迟到日志：新 seq_id 携带较早日期（2026-03-08）仍能通过 live 写回原小时桶
	insertDirectCallLog(t, store, "late-arrival-1", "call",
		shanghaiTime(2026, 3, 8, 10, 15, 0),
		"limited", "vivify", "vivify-pro", map[string]any{"elapsed_ms": 1800})
	if err := engine.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	lateResp, err := engine.QueryOverviewStats(ctx, OverviewStatsRequest{
		RangeMode: OverviewRangeModeDates,
		StartDate: "2026-03-08",
		EndDate:   "2026-03-08",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !lateResp.Coverage.Complete || lateResp.Totals.Total != 1 || lateResp.Totals.Limited != 1 {
		t.Fatalf("late arrival not reflected in 2026-03-08: cov=%+v totals=%+v", lateResp.Coverage, lateResp.Totals)
	}
	assertResponseMatchesDirectRef(t, lateResp, directAggregateCallLogs(t, store, lateResp))
}

func TestCallStats_DurationParsingOverflowAndThroughput(t *testing.T) {
	t.Parallel()

	// 1. 耗时提取与边界
	cases := []struct {
		json string
		want int64
		ok   bool
	}{
		{`{"duration_ms":1234,"elapsed_ms":9999}`, 1234, true},
		{`{"duration_ms":0,"elapsed_ms":456}`, 456, true},
		{`{"duration_ms":-10,"elapsed_ms":0}`, 0, false},
		{`{"duration_ms":0.4}`, 1, true},
		{`{"duration_ms":123.6}`, 124, true},
		{`{"duration_ms":"789"}`, 789, true},
		{`{"duration_ms":86400000}`, 86400000, true},
		{`{"duration_ms":86400001}`, 0, false},
		{`{"duration_ms":true}`, 0, false},
		{`{"duration_ms":"NaN"}`, 0, false},
		{`{}`, 0, false},
		{`not-json`, 0, false},
	}
	for _, tc := range cases {
		got, ok := extractValidDurationMs(tc.json)
		if ok != tc.ok || got != tc.want {
			t.Fatalf("extractValidDurationMs(%s) = (%d,%v), want (%d,%v)", tc.json, got, ok, tc.want, tc.ok)
		}
	}

	// 2. int64 溢出保护
	if _, err := safeAddInt64(math.MaxInt64, 1); err == nil {
		t.Fatal("expected overflow error on MaxInt64 + 1")
	}
	if _, err := safeAddInt64(math.MinInt64, -1); err == nil {
		t.Fatal("expected underflow error on MinInt64 - 1")
	}

	// 3. 高吞吐压测：2000 条并发入队 + 后台追新，确保 0 丢弃且入队不阻塞等待统计
	ctx := context.Background()
	store := newTestSQLLogsStore(t)
	fixedNow := shanghaiTime(2026, 3, 10, 18, 0, 0)

	logsDom, err := NewSQLLogsDomain(ctx, store, SQLLogsConfig{
		QueueCapacity: 4096,
		BatchSize:     100,
		FlushInterval: 15 * time.Millisecond,
		Clock:         func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = logsDom.Close(context.Background()) }()

	engine, err := NewCallStatsEngine(store, logsDom, CallStatsConfig{
		BatchSize:             500,
		TickInterval:          20 * time.Millisecond,
		BackfillBudgetPerTick: 2,
		Now:                   func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatal(err)
	}
	logsDom.SetOnBatchFlushed(engine.NotifyNewLogs)
	engine.Start(ctx)
	defer func() { _ = engine.Stop(context.Background()) }()

	const totalLogs = 2000
	start := time.Now()
	for i := 0; i < totalLogs; i++ {
		if err := logsDom.AppendCall(ctx, map[string]any{
			"id":   fmt.Sprintf("perf-%05d", i),
			"time": shanghaiTime(2026, 3, 10, i%18, i%60, 0).Format("2006-01-02 15:04:05"),
			"detail": map[string]any{
				"channel":     []string{"chatgpt", "vivify", "igly"}[i%3],
				"model":       fmt.Sprintf("model-%02d", i%12),
				"status":      "success",
				"duration_ms": 150 + (i % 500),
			},
		}); err != nil {
			t.Fatalf("AppendCall(%d): %v", i, err)
		}
	}
	appendDur := time.Since(start)
	// 仅保留 30s 死锁保护上限（-race + 26 包并发在 4-vCPU Runner 上纯 CPU 脱敏耗时可能超过 3s，不代表阻塞等待统计）。
	if appendDur > 30*time.Second {
		t.Fatalf("2000 AppendCall took too long (%v), suspected deadlock", appendDur)
	}

	if err := logsDom.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	dropped, uncertain := logsDom.StatsDiagnostics()
	if dropped != 0 || uncertain != 0 {
		t.Fatalf("unexpected log drops during throughput test: dropped=%d uncertain=%d", dropped, uncertain)
	}

	waitUntil(t, 15*time.Second, "stats catches up 2000 logs", func() bool {
		resp, qErr := engine.QueryOverviewStats(ctx, OverviewStatsRequest{RangeMode: OverviewRangeMode24h})
		return qErr == nil && resp.Coverage.Complete && resp.Totals.Total == totalLogs
	})

	finalResp, err := engine.QueryOverviewStats(ctx, OverviewStatsRequest{RangeMode: OverviewRangeMode24h})
	if err != nil {
		t.Fatal(err)
	}
	assertResponseMatchesDirectRef(t, finalResp, directAggregateCallLogs(t, store, finalResp))
}

func TestCallStatsDelete_EarlyBranchRevisionCASConflictInvalidatesAndRebuilds(t *testing.T) {
	cases := []struct {
		name      string
		initState storage.CallStatsStateRow
	}{
		{
			name: "uninitialized_boundary_concurrent_revision_bump",
			initState: storage.CallStatsStateRow{
				ID:            storage.CallStatsStateRowID,
				Generation:    1,
				Revision:      1,
				Status:        storage.CallStatsStatusBuilding,
				BoundarySeqID: 0,
				BackfillDone:  false,
			},
		},
		{
			name: "invalidated_status_concurrent_revision_bump",
			initState: storage.CallStatsStateRow{
				ID:            storage.CallStatsStateRowID,
				Generation:    2,
				Revision:      3,
				Status:        storage.CallStatsStatusInvalidated,
				BoundarySeqID: 0,
				BackfillDone:  false,
			},
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			store := newTestSQLLogsStore(t)
			fixedNow := shanghaiTime(2026, 3, 10, 14, 30, 0)
			logTs := shanghaiTime(2026, 3, 10, 13, 15, 0)

			row1 := insertDirectCallLog(t, store, "early-cas-del-1", "call", logTs, "success", "chatgpt", "gpt-image-2.6", map[string]any{"duration_ms": 200})
			row2 := insertDirectCallLog(t, store, "early-cas-keep-2", "call", logTs, "success", "chatgpt", "gpt-image-2.6", map[string]any{"duration_ms": 400})

			// 预置目标早期控制行状态。
			if err := store.DB().Where("id = ?", storage.CallStatsStateRowID).Delete(&storage.CallStatsStateRow{}).Error; err != nil {
				t.Fatalf("delete seed state: %v", err)
			}
			initRow := tc.initState
			initRow.UpdatedAtMs = fixedNow.UTC().UnixMilli()
			if err := store.DB().Create(&initRow).Error; err != nil {
				t.Fatalf("create init state: %v", err)
			}

			// 注册一次性 GORM Query After 钩子：在 reconcileCallStatsOnDeleteTx 读取旧 state 后、
			// 执行早期分支 UPDATE 前，模拟并发统计协程推进 revision 并向 jm_call_stats 写入两条日志（含即将删除的 row1）。
			var hooked atomic.Bool
			cbName := "test:w1_early_branch_concurrent_bump_" + tc.name
			err := store.DB().Callback().Query().After("gorm:query").Register(cbName, func(tx *gorm.DB) {
				if tx.Statement == nil || tx.Statement.Table != storage.TableCallStatsState {
					return
				}
				if !hooked.CompareAndSwap(false, true) {
					return
				}
				cleanTx := tx.Session(&gorm.Session{NewDB: true})
				// 模拟并发工作协程将两行日志应用到当前 generation 并把 revision 递增 1。
				deltas, _, aggErr := aggregateCallLogRows([]callLogStatsSourceRow{
					{
						SeqID: row1.SeqID, LogType: row1.LogType, TimeStr: row1.TimeStr,
						CreatedAtMs: row1.CreatedAtMs, StatusBucket: row1.StatusBucket,
						ChannelID: row1.ChannelID, Model: row1.Model, DetailJSON: row1.DetailJSON,
					},
					{
						SeqID: row2.SeqID, LogType: row2.LogType, TimeStr: row2.TimeStr,
						CreatedAtMs: row2.CreatedAtMs, StatusBucket: row2.StatusBucket,
						ChannelID: row2.ChannelID, Model: row2.Model, DetailJSON: row2.DetailJSON,
					},
				}, 0)
				if aggErr != nil {
					t.Errorf("aggregateCallLogRows in hook: %v", aggErr)
					return
				}
				if applyErr := applyCallStatsDeltasTx(cleanTx, initRow.Generation, deltas, fixedNow.UTC().UnixMilli()); applyErr != nil {
					t.Errorf("applyCallStatsDeltasTx in hook: %v", applyErr)
					return
				}
				if updErr := cleanTx.Model(&storage.CallStatsStateRow{}).
					Where("id = ?", storage.CallStatsStateRowID).
					Updates(map[string]any{
						"status":          storage.CallStatsStatusReady,
						"boundary_seq_id": row2.SeqID,
						"backfill_cursor": row2.SeqID,
						"backfill_done":   true,
						"live_cursor":     row2.SeqID,
						"watermark_ms":    floorDivInt64(fixedNow.UTC().UnixMilli(), 60_000) * 60_000,
						"revision":        initRow.Revision + 1,
						"updated_at_ms":   fixedNow.UTC().UnixMilli(),
					}).Error; updErr != nil {
					t.Errorf("simulate concurrent worker bump failed: %v", updErr)
				}
			})
			if err != nil {
				t.Fatalf("register gorm callback: %v", err)
			}
			defer func() { _ = store.DB().Callback().Query().Remove(cbName) }()

			// 模拟删除 row1 与 reconcileCallStatsOnDeleteTx 同事务提交。
			if err := store.WithTx(ctx, func(tx *gorm.DB) error {
				if err := tx.Where("seq_id = ?", row1.SeqID).Delete(&storage.CallLogRow{}).Error; err != nil {
					return err
				}
				return reconcileCallStatsOnDeleteTx(store, tx, []callLogStatsSourceRow{{
					SeqID: row1.SeqID, LogType: row1.LogType, TimeStr: row1.TimeStr,
					CreatedAtMs: row1.CreatedAtMs, StatusBucket: row1.StatusBucket,
					ChannelID: row1.ChannelID, Model: row1.Model, DetailJSON: row1.DetailJSON,
				}}, fixedNow.UTC().UnixMilli())
			}); err != nil {
				t.Fatalf("delete tx failed: %v", err)
			}
			if !hooked.Load() {
				t.Fatal("expected test hook to fire during reconcileCallStatsOnDeleteTx")
			}

			// 验证早期分支 CAS 冲突已立即触发 invalidated 并清空派生表，绝不保留幽灵桶。
			var afterState storage.CallStatsStateRow
			if err := store.DB().Where("id = ?", storage.CallStatsStateRowID).First(&afterState).Error; err != nil {
				t.Fatalf("read state after conflict: %v", err)
			}
			if afterState.Status != storage.CallStatsStatusInvalidated || afterState.Generation != initRow.Generation+1 {
				t.Fatalf("expected invalidated next generation (%d), got status=%q gen=%d rev=%d",
					initRow.Generation+1, afterState.Status, afterState.Generation, afterState.Revision)
			}
			var leftover int64
			if err := store.DB().Model(&storage.CallStatRow{}).Count(&leftover).Error; err != nil {
				t.Fatalf("count jm_call_stats: %v", err)
			}
			if leftover != 0 {
				t.Fatalf("expected jm_call_stats cleared after invalidation, got %d rows", leftover)
			}

			// 重建统计后仅包含未删除的 row2（total=1, avg=400ms），绝无已删 row1 的幽灵计数。
			engine, err := NewCallStatsEngine(store, nil, CallStatsConfig{
				BatchSize: 50,
				Now:       func() time.Time { return fixedNow },
			})
			if err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 6; i++ {
				if err := engine.RunOnce(ctx); err != nil {
					t.Fatalf("RunOnce(%d): %v", i, err)
				}
			}
			resp, err := engine.QueryOverviewStats(ctx, OverviewStatsRequest{RangeMode: OverviewRangeMode24h})
			if err != nil {
				t.Fatalf("QueryOverviewStats after rebuild: %v", err)
			}
			if !resp.Coverage.Complete || resp.Totals.Total != 1 {
				t.Fatalf("rebuilt stats must have exact total=1 (no ghost count), got coverage=%+v totals=%+v", resp.Coverage, resp.Totals)
			}
			if resp.Totals.AvgDurationMs == nil || *resp.Totals.AvgDurationMs != 400.0 {
				t.Fatalf("rebuilt avg_duration_ms = %v, want 400.0 (only row2)", resp.Totals.AvgDurationMs)
			}
			assertResponseMatchesDirectRef(t, resp, directAggregateCallLogs(t, store, resp))
		})
	}
}

func TestCallStatsEngine_PauseAndDrainWaitsForInFlightReadsAndResumesCleanly(t *testing.T) {
	ctx := context.Background()
	store := newTestSQLLogsStore(t)
	fixedNow := shanghaiTime(2026, 3, 10, 16, 0, 0)

	insertDirectCallLog(t, store, "drain-read-1", "call", shanghaiTime(2026, 3, 10, 15, 30, 0), "success", "chatgpt", "gpt-image-2.6", map[string]any{"duration_ms": 320})

	engine, err := NewCallStatsEngine(store, nil, CallStatsConfig{
		BatchSize:    50,
		QueryTimeout: 5 * time.Second,
		Now:          func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		if err := engine.RunOnce(ctx); err != nil {
			t.Fatalf("RunOnce(%d): %v", i, err)
		}
	}

	readEntered := make(chan struct{})
	readCtxCancelled := make(chan struct{})
	allowReadExit := make(chan struct{})
	engine.testBeforeReadQuery = func(qCtx context.Context) error {
		close(readEntered)
		<-qCtx.Done()
		close(readCtxCancelled)
		<-allowReadExit
		return qCtx.Err()
	}

	// 启动两个同键并发只读查询（leader + singleflight follower）。
	errCh := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			_, qErr := engine.QueryOverviewStats(ctx, OverviewStatsRequest{RangeMode: OverviewRangeMode24h})
			errCh <- qErr
		}()
	}
	<-readEntered

	// 1. 当在途单飞读尚未退出时，短超时的 PauseAndDrain 必须等待并返回超时错误，且已立即取消在途 readCtx。
	shortCtx, cancelShort := context.WithTimeout(ctx, 40*time.Millisecond)
	defer cancelShort()
	if err := engine.PauseAndDrain(shortCtx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("PauseAndDrain while read blocked = %v, want DeadlineExceeded", err)
	}
	select {
	case <-readCtxCancelled:
	case <-time.After(time.Second):
		t.Fatal("PauseAndDrain must cancel in-flight readCtx immediately")
	}

	// 2. 再次调用 PauseAndDrain，验证其持续阻塞直到在途单飞协程彻底退出后才返回 nil。
	drainResult := make(chan error, 1)
	go func() {
		drainCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		drainResult <- engine.PauseAndDrain(drainCtx)
	}()

	select {
	case err := <-drainResult:
		t.Fatalf("PauseAndDrain returned early before in-flight read exited: %v", err)
	case <-time.After(30 * time.Millisecond):
	}

	// 放行在途只读协程退出 -> PauseAndDrain 应立即返回 nil，且 leader 与 follower 均收到 ErrCallStatsPaused。
	close(allowReadExit)
	select {
	case err := <-drainResult:
		if err != nil {
			t.Fatalf("PauseAndDrain after read exit = %v, want nil", err)
		}
	case <-time.After(time.Second):
		t.Fatal("PauseAndDrain did not complete after in-flight read exited")
	}
	for i := 0; i < 2; i++ {
		select {
		case qErr := <-errCh:
			if !errors.Is(qErr, ErrCallStatsPaused) {
				t.Fatalf("in-flight query[%d] err = %v, want ErrCallStatsPaused", i, qErr)
			}
		case <-time.After(time.Second):
			t.Fatalf("in-flight query[%d] did not unblock", i)
		}
	}

	// 3. 暂停态下新请求直接返回 ErrCallStatsPaused。
	if _, err := engine.QueryOverviewStats(ctx, OverviewStatsRequest{RangeMode: OverviewRangeMode24h}); !errors.Is(err, ErrCallStatsPaused) {
		t.Fatalf("paused QueryOverviewStats = %v, want ErrCallStatsPaused", err)
	}

	// 4. Resume() 重建 readCtx 后读取立即可用且数据准确。
	engine.testBeforeReadQuery = nil
	engine.Resume()
	resp, err := engine.QueryOverviewStats(ctx, OverviewStatsRequest{RangeMode: OverviewRangeMode24h})
	if err != nil {
		t.Fatalf("QueryOverviewStats after Resume failed: %v", err)
	}
	if !resp.Coverage.Complete || resp.Totals.Total != 1 || resp.Totals.AvgDurationMs == nil || *resp.Totals.AvgDurationMs != 320.0 {
		t.Fatalf("unexpected overview stats after Resume: coverage=%+v totals=%+v", resp.Coverage, resp.Totals)
	}
}

func TestCallStats_RetryBackoffUsesMonotonicClockWithFrozenNow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := newTestSQLLogsStore(t)
	fixedNow := shanghaiTime(2026, 3, 10, 18, 0, 0)
	insertDirectCallLog(t, store, "backoff-1", "call", shanghaiTime(2026, 3, 10, 17, 10, 0), "success", "chatgpt", "gpt-image-2.6", map[string]any{"duration_ms": 200})

	engine, err := NewCallStatsEngine(store, nil, CallStatsConfig{
		TickInterval: 15 * time.Millisecond,
		Now:          func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatal(err)
	}

	// 模拟曾经发生过一次短暂错误，按单调时钟设置极短退避窗口；即便业务时钟 Now 冻结，退避到期后后台协程仍必须恢复推进。
	engine.stepMu.Lock()
	engine.consecutiveErrs = 1
	engine.nextRetryAt = time.Now().Add(40 * time.Millisecond)
	engine.stepMu.Unlock()

	engine.Start(ctx)
	defer func() { _ = engine.Stop(context.Background()) }()

	waitUntil(t, 10*time.Second, "engine recovers after monotonic backoff with frozen Now", func() bool {
		resp, qErr := engine.QueryOverviewStats(ctx, OverviewStatsRequest{RangeMode: OverviewRangeMode24h})
		return qErr == nil && resp.Coverage.Complete && resp.Totals.Total == 1
	})
}

func TestApplyCallStatsDeltasTx_BatchInsertUpdateAndConflictRollback(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := newTestSQLLogsStore(t)
	nowMs := shanghaiTime(2026, 3, 10, 18, 0, 0).UTC().UnixMilli()

	// 1. 构造 65 条新桶（超过 50 行单批上限，验证多分批批量写入）
	makeDelta := func(minOffset int64, model string, total int64) *callStatsBucketDelta {
		return &callStatsBucketDelta{
			Key: callStatsBucketKey{
				Granularity:    storage.CallStatsGranularityMinute,
				BucketStartMin: 29550000 + minOffset,
				DimKeyHash:     buildCallStatsDimKeyHash(true, "chatgpt", true, model),
			},
			ChannelPresent: true,
			ChannelID:      "chatgpt",
			ModelPresent:   true,
			Model:          model,
			TotalCount:     total,
			SuccessCount:   total,
			DurationSumMs:  total * 100,
			DurationCount:  total,
		}
	}
	batch1 := make([]*callStatsBucketDelta, 0, 65)
	for i := 0; i < 65; i++ {
		batch1 = append(batch1, makeDelta(int64(i), fmt.Sprintf("m-%02d", i), 2))
	}
	if err := store.WithTx(ctx, func(tx *gorm.DB) error {
		return applyCallStatsDeltasTx(tx, 1, batch1, nowMs)
	}); err != nil {
		t.Fatalf("batch1 insert failed: %v", err)
	}

	// 2. 混合 10 条已有桶更新 + 10 条全新桶插入，验证预取累加与新插精确无误
	batch2 := make([]*callStatsBucketDelta, 0, 20)
	for i := 0; i < 10; i++ {
		batch2 = append(batch2, makeDelta(int64(i), fmt.Sprintf("m-%02d", i), 3))
	}
	for i := 65; i < 75; i++ {
		batch2 = append(batch2, makeDelta(int64(i), fmt.Sprintf("m-%02d", i), 5))
	}
	if err := store.WithTx(ctx, func(tx *gorm.DB) error {
		return applyCallStatsDeltasTx(tx, 1, batch2, nowMs+1000)
	}); err != nil {
		t.Fatalf("batch2 mixed insert/update failed: %v", err)
	}

	var totalSum int64
	var rowCount int64
	if err := store.DB().Model(&storage.CallStatRow{}).Where("generation = 1").Count(&rowCount).Error; err != nil {
		t.Fatal(err)
	}
	if err := store.DB().Model(&storage.CallStatRow{}).Where("generation = 1").Select("COALESCE(SUM(total_count), 0)").Scan(&totalSum).Error; err != nil {
		t.Fatal(err)
	}
	// 65*2 + 10*3 + 10*5 = 130 + 30 + 50 = 210；总桶数 75
	if rowCount != 75 || totalSum != 210 {
		t.Fatalf("got rows=%d total=%d, want rows=75 total=210", rowCount, totalSum)
	}
}
