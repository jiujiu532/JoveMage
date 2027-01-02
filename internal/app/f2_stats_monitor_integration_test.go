package app

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/backup"
	"github.com/jiujiu532/jovemage/internal/channels/chatgpt"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/logs"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/policy"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit"
	"github.com/jiujiu532/jovemage/internal/transport"
)

var f2AsiaShanghaiZone = time.FixedZone(logs.OverviewStatsTimezone, 8*3600)

// f2CompletedMinuteClockOffset 返回相对实时时钟的安全负偏移，使测试期产生的调用日志落在
// 统计水位（当前分钟下界）之前的完整分钟内，避免在测试刚结束的未完分钟内产生时间窗口抖动。
// 当当前 UTC+8 时刻 >= 00:03 时，日志同时保证落于今日自然日内（sameDay=true）。
func f2CompletedMinuteClockOffset(now time.Time) (offset time.Duration, sameDay bool) {
	cn := now.In(f2AsiaShanghaiZone)
	if cn.Hour() > 0 || cn.Minute() >= 3 {
		return -2 * time.Minute, true
	}
	return -2 * time.Minute, false
}

// f2LocalOnlyTransport 构造严格仅允许访问指定本地 MockUpstream URL 的传输守卫，防止任何外部出站。
func f2LocalOnlyTransport(t *testing.T, allowedURL string) transport.Transport {
	t.Helper()
	tr := transport.NewGoTransport()
	t.Cleanup(func() { _ = tr.Close() })
	return transport.RoundTripFunc(func(ctx context.Context, req transport.Request) (transport.Response, error) {
		if req.URL != allowedURL {
			return transport.Response{}, fmt.Errorf("unexpected outbound request to %q (allowed %q)", req.URL, allowedURL)
		}
		follow := false
		req.FollowRedirects = &follow
		if req.Stream {
			stream, err := tr.Stream(ctx, req)
			return transport.Response{Stream: stream}, err
		}
		return tr.Do(ctx, req)
	})
}

func f2DecodeOverviewStats(t *testing.T, body []byte) logs.OverviewStatsResponse {
	t.Helper()
	var resp logs.OverviewStatsResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode OverviewStatsResponse: %v body=%s", err, string(body))
	}
	return resp
}

// f2DrainCallStatsReady 驱动 CallStatsEngine 追平全部已落库 jm_call_logs 并进入 ready + backfill_done=true。
func f2DrainCallStatsReady(ctx context.Context, t *testing.T, application *App) storage.CallStatsStateRow {
	t.Helper()
	if application == nil || application.CallStats == nil || application.SQLStore == nil {
		t.Fatal("f2DrainCallStatsReady: app CallStats or SQLStore is nil")
	}
	var maxSeq int64
	if err := application.SQLStore.DB().WithContext(ctx).
		Raw("SELECT COALESCE(MAX(seq_id), 0) FROM " + storage.TableCallLogs).
		Scan(&maxSeq).Error; err != nil {
		t.Fatalf("read max call_logs seq_id: %v", err)
	}
	for i := 0; i < 200; i++ {
		if err := application.CallStats.RunOnce(ctx); err != nil {
			t.Fatalf("CallStats.RunOnce[%d]: %v", i, err)
		}
		var st storage.CallStatsStateRow
		if err := application.SQLStore.DB().WithContext(ctx).
			Where("id = ?", storage.CallStatsStateRowID).
			First(&st).Error; err != nil {
			t.Fatalf("read call_stats_state: %v", err)
		}
		if st.Status == storage.CallStatsStatusReady && st.BackfillDone && st.LiveCursor >= uint64(maxSeq) {
			return st
		}
	}
	var finalSt storage.CallStatsStateRow
	_ = application.SQLStore.DB().WithContext(ctx).Where("id = ?", storage.CallStatsStateRowID).First(&finalSt).Error
	t.Fatalf("CallStatsEngine did not reach ready/caught-up state: maxSeq=%d state=%+v", maxSeq, finalSt)
	return storage.CallStatsStateRow{}
}

type f2DirectBucketRef struct {
	Total               int64
	Success             int64
	Failed              int64
	Limited             int64
	Unknown             int64
	DurationSumMs       int64
	DurationSampleCount int64
}

type f2DirectRefResult struct {
	Total             f2DirectBucketRef
	Buckets           []f2DirectBucketRef
	Channels          map[string]f2DirectBucketRef
	Models            map[string]f2DirectBucketRef
	ActiveModelCount  int
	NamedModelCalls   int64
	UnnamedModelCalls int64
	NamedChanCalls    int64
	UnnamedChanCalls  int64
}

// f2ExtractValidDurationMs 与 CallStatsEngine 保持同口径：优先 duration_ms，其次 elapsed_ms，仅接受 (0, 86400000]。
func f2ExtractValidDurationMs(detailJSON string) (int64, bool) {
	trimmed := strings.TrimSpace(detailJSON)
	if trimmed == "" || trimmed == "{}" {
		return 0, false
	}
	var probe struct {
		DurationMs any `json:"duration_ms"`
		ElapsedMs  any `json:"elapsed_ms"`
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&probe); err != nil {
		return 0, false
	}
	const maxMs int64 = 86_400_000
	parseVal := func(val any) (int64, bool) {
		if val == nil {
			return 0, false
		}
		var f float64
		switch v := val.(type) {
		case json.Number:
			if i, err := v.Int64(); err == nil {
				if i > 0 && i <= maxMs {
					return i, true
				}
				return 0, false
			}
			p, err := v.Float64()
			if err != nil {
				return 0, false
			}
			f = p
		case float64:
			f = v
		case int64:
			if v > 0 && v <= maxMs {
				return v, true
			}
			return 0, false
		case string:
			s := strings.TrimSpace(v)
			if s == "" {
				return 0, false
			}
			if i, err := strconv.ParseInt(s, 10, 64); err == nil {
				if i > 0 && i <= maxMs {
					return i, true
				}
				return 0, false
			}
			p, err := strconv.ParseFloat(s, 64)
			if err != nil {
				return 0, false
			}
			f = p
		default:
			return 0, false
		}
		if math.IsNaN(f) || math.IsInf(f, 0) || f <= 0 || f > float64(maxMs) {
			return 0, false
		}
		if f < 1 {
			return 1, true
		}
		r := int64(math.Round(f))
		if r <= 0 {
			return 1, true
		}
		if r > maxMs {
			return maxMs, true
		}
		return r, true
	}
	if ms, ok := parseVal(probe.DurationMs); ok {
		return ms, true
	}
	if ms, ok := parseVal(probe.ElapsedMs); ok {
		return ms, true
	}
	return 0, false
}

func f2ResolveCallLogTsMs(createdAtMs int64, timeStr string) (int64, bool) {
	if createdAtMs > 0 {
		return createdAtMs, true
	}
	s := strings.TrimSpace(timeStr)
	if s == "" {
		return 0, false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if ts, err := time.Parse(layout, s); err == nil && ts.UTC().UnixMilli() > 0 {
			return ts.UTC().UnixMilli(), true
		}
	}
	for _, layout := range []string{"2006-01-02 15:04:05.000", "2006-01-02 15:04:05", "2006-01-02"} {
		if ts, err := time.ParseInLocation(layout, s, f2AsiaShanghaiZone); err == nil && ts.UTC().UnixMilli() > 0 {
			return ts.UTC().UnixMilli(), true
		}
	}
	return 0, false
}

func f2CalcRatePercent(num, den int64) *float64 {
	if den <= 0 {
		return nil
	}
	v := math.Round((float64(num)/float64(den))*1000) / 10
	return &v
}

func f2CalcWeightedAvgMs(sumMs, cnt int64) *float64 {
	if cnt <= 0 {
		return nil
	}
	v := math.Round((float64(sumMs)/float64(cnt))*10) / 10
	return &v
}

func f2AssertFloatPtrEqual(t *testing.T, label string, got, want *float64) {
	t.Helper()
	if got == nil && want == nil {
		return
	}
	if got == nil || want == nil {
		t.Fatalf("%s = %v, want %v", label, got, want)
	}
	if math.Abs(*got-*want) > 1e-6 {
		t.Fatalf("%s = %.4f, want %.4f", label, *got, *want)
	}
}

// assertF2OverviewMatchesDirectSQL 独立直查 jm_call_logs 并按 resp.Buckets 逐桶、逐渠道、逐模型
// 与派生统计响应执行 100% 严格对账（确保概览接口无漏计、重计或错桶）。
func assertF2OverviewMatchesDirectSQL(t *testing.T, store *storage.SQLStore, resp logs.OverviewStatsResponse) f2DirectRefResult {
	t.Helper()
	if resp.Scope != logs.OverviewStatsScopeDerived {
		t.Fatalf("scope = %q, want %q", resp.Scope, logs.OverviewStatsScopeDerived)
	}
	if resp.Timezone != logs.OverviewStatsTimezone {
		t.Fatalf("timezone = %q, want %q", resp.Timezone, logs.OverviewStatsTimezone)
	}

	var rows []struct {
		SeqID        uint64           `gorm:"column:seq_id"`
		LogType      string           `gorm:"column:log_type"`
		CreatedAtMs  int64            `gorm:"column:created_at_ms"`
		TimeStr      string           `gorm:"column:time_str"`
		StatusBucket string           `gorm:"column:status_bucket"`
		ChannelID    string           `gorm:"column:channel_id"`
		Model        string           `gorm:"column:model"`
		DetailJSON   storage.JSONText `gorm:"column:detail_json"`
	}
	if err := store.DB().Table(storage.TableCallLogs).
		Select("seq_id, log_type, created_at_ms, time_str, status_bucket, channel_id, model, detail_json").
		Order("seq_id ASC").
		Scan(&rows).Error; err != nil {
		t.Fatalf("direct scan jm_call_logs: %v", err)
	}

	fromT, err := time.Parse(time.RFC3339, resp.From)
	if err != nil {
		t.Fatalf("parse resp.From %q: %v", resp.From, err)
	}
	toExclT, err := time.Parse(time.RFC3339, resp.ToExclusive)
	if err != nil {
		t.Fatalf("parse resp.ToExclusive %q: %v", resp.ToExclusive, err)
	}
	fromMs := fromT.UTC().UnixMilli()
	toExclMs := toExclT.UTC().UnixMilli()

	type slotBound struct{ startMs, endMs int64 }
	bounds := make([]slotBound, len(resp.Buckets))
	for i, b := range resp.Buckets {
		st, err := time.Parse(time.RFC3339, b.Start)
		if err != nil {
			t.Fatalf("parse bucket[%d].Start: %v", i, err)
		}
		et, err := time.Parse(time.RFC3339, b.EndExclusive)
		if err != nil {
			t.Fatalf("parse bucket[%d].EndExclusive: %v", i, err)
		}
		bounds[i] = slotBound{startMs: st.UTC().UnixMilli(), endMs: et.UTC().UnixMilli()}
	}

	ref := f2DirectRefResult{
		Buckets:  make([]f2DirectBucketRef, len(resp.Buckets)),
		Channels: make(map[string]f2DirectBucketRef),
		Models:   make(map[string]f2DirectBucketRef),
	}
	namedModels := make(map[string]struct{})
	add := func(dst *f2DirectBucketRef, status string, dur int64, hasDur bool) {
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
		tsMs, ok := f2ResolveCallLogTsMs(row.CreatedAtMs, row.TimeStr)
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
			t.Fatalf("call_log seq=%d tsMs=%d in [%d,%d) matched no bucket", row.SeqID, tsMs, fromMs, toExclMs)
		}

		ch := strings.ToLower(strings.TrimSpace(row.ChannelID))
		chPresent := ch != ""
		model := strings.TrimSpace(row.Model)
		modelPresent := model != ""
		status := strings.ToLower(strings.TrimSpace(row.StatusBucket))
		switch status {
		case "success", "failed", "limited":
		default:
			status = "unknown"
		}
		dur, hasDur := f2ExtractValidDurationMs(string(row.DetailJSON))

		add(&ref.Total, status, dur, hasDur)
		add(&ref.Buckets[bucketIdx], status, dur, hasDur)

		ck := fmt.Sprintf("%t:%s", chPresent, ch)
		cv := ref.Channels[ck]
		add(&cv, status, dur, hasDur)
		ref.Channels[ck] = cv
		if chPresent {
			ref.NamedChanCalls++
		} else {
			ref.UnnamedChanCalls++
		}

		mk := fmt.Sprintf("%t:%s", modelPresent, model)
		mv := ref.Models[mk]
		add(&mv, status, dur, hasDur)
		ref.Models[mk] = mv
		if modelPresent {
			ref.NamedModelCalls++
			namedModels[model] = struct{}{}
		} else {
			ref.UnnamedModelCalls++
		}
	}
	ref.ActiveModelCount = len(namedModels)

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
		t.Fatalf("totals mismatch:\ngot  %+v\nwant %+v activeModels=%d namedM=%d unnamedM=%d namedC=%d unnamedC=%d",
			resp.Totals, ref.Total, ref.ActiveModelCount, ref.NamedModelCalls, ref.UnnamedModelCalls, ref.NamedChanCalls, ref.UnnamedChanCalls)
	}
	f2AssertFloatPtrEqual(t, "totals.success_rate", resp.Totals.SuccessRate, f2CalcRatePercent(ref.Total.Success, ref.Total.Total))
	f2AssertFloatPtrEqual(t, "totals.avg_duration_ms", resp.Totals.AvgDurationMs, f2CalcWeightedAvgMs(ref.Total.DurationSumMs, ref.Total.DurationSampleCount))

	var sumBuckets int64
	for i, b := range resp.Buckets {
		rb := ref.Buckets[i]
		sumBuckets += b.Total
		if b.Total != rb.Total || b.Success != rb.Success || b.Failed != rb.Failed || b.Limited != rb.Limited || b.Unknown != rb.Unknown || b.DurationSampleCount != rb.DurationSampleCount {
			t.Fatalf("bucket[%d] (%s..%s) mismatch:\ngot  %+v\nwant %+v", i, b.Start, b.EndExclusive, b, rb)
		}
		f2AssertFloatPtrEqual(t, fmt.Sprintf("bucket[%d].success_rate", i), b.SuccessRate, f2CalcRatePercent(rb.Success, rb.Total))
		f2AssertFloatPtrEqual(t, fmt.Sprintf("bucket[%d].avg_duration_ms", i), b.AvgDurationMs, f2CalcWeightedAvgMs(rb.DurationSumMs, rb.DurationSampleCount))
		var chSum int64
		for _, ch := range b.ByChannel {
			chSum += ch.Total
			if ch.Success+ch.Failed+ch.Limited+ch.Unknown != ch.Total {
				t.Fatalf("bucket[%d] channel %q status breakdown mismatch", i, ch.ChannelID)
			}
		}
		if chSum != b.Total {
			t.Fatalf("bucket[%d] sum(by_channel)=%d != bucket.total=%d", i, chSum, b.Total)
		}
	}
	if sumBuckets != resp.Totals.Total {
		t.Fatalf("sum(buckets.total)=%d != totals.total=%d", sumBuckets, resp.Totals.Total)
	}

	var sumChannels int64
	if len(resp.Channels) != len(ref.Channels) {
		t.Fatalf("channels len=%d want %d: got=%+v", len(resp.Channels), len(ref.Channels), resp.Channels)
	}
	for _, ch := range resp.Channels {
		sumChannels += ch.Total
		ck := fmt.Sprintf("%t:%s", ch.Present, ch.ChannelID)
		rc, ok := ref.Channels[ck]
		if !ok {
			t.Fatalf("unexpected channel item %+v", ch)
		}
		if ch.Total != rc.Total || ch.Success != rc.Success || ch.Failed != rc.Failed || ch.Limited != rc.Limited || ch.Unknown != rc.Unknown || ch.DurationSampleCount != rc.DurationSampleCount {
			t.Fatalf("channel %s mismatch: got %+v want %+v", ck, ch, rc)
		}
		f2AssertFloatPtrEqual(t, "channel.avg_duration_ms", ch.AvgDurationMs, f2CalcWeightedAvgMs(rc.DurationSumMs, rc.DurationSampleCount))
	}
	if sumChannels != resp.Totals.Total {
		t.Fatalf("sum(channels.total)=%d != totals.total=%d", sumChannels, resp.Totals.Total)
	}

	var sumModels int64
	for _, m := range resp.Models {
		sumModels += m.Total
		if m.Success+m.Failed+m.Limited+m.Unknown != m.Total {
			t.Fatalf("model %q status breakdown mismatch", m.Model)
		}
		if !m.IsOther {
			mk := fmt.Sprintf("%t:%s", m.Present, m.Model)
			rm, ok := ref.Models[mk]
			if !ok {
				t.Fatalf("unexpected model item %+v", m)
			}
			if m.Total != rm.Total || m.Success != rm.Success || m.Failed != rm.Failed || m.Limited != rm.Limited || m.Unknown != rm.Unknown || m.DurationSampleCount != rm.DurationSampleCount {
				t.Fatalf("model %s mismatch: got %+v want %+v", mk, m, rm)
			}
		}
	}
	if sumModels != resp.Totals.Total {
		t.Fatalf("sum(models.total)=%d != totals.total=%d", sumModels, resp.Totals.Total)
	}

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
	return ref
}

// TestF2App_SetupHotActivationStatsAndMonitorEndToEnd 验证 F2 组合根端到端闭环（A2 / A3 / A7）：
//  1. 全新空白目录启动 -> POST /auth/setup 完成 SQLite v5 首装并热切换（/api/storage/info 为 schema_version=5）；
//  2. 空库态 GET/HEAD /api/overview/stats?range=24h 立即 200，coverage.status="ready"，total=0，success_rate/avg_duration_ms=null；
//  3. 经可控阻塞的本地 MockUpstream 发起真实 POST /v1/images/generations：
//     - 阻塞期间 GET /api/monitor/realtime 显示在途 active>=1，GET /api/monitor/realtime/{call_id} 呈现在途阶段事件；
//     - 放行完成后移出 active、进入 recent 且 duration_ms!=nil、stages 含真实经过的各阶段、零凭据泄露；
//  4. sqlLogs.Flush + CallStats.RunOnce 后，GET /api/overview/stats?range=24h 与今日自然日与 jm_call_logs 严格一致；
//  5. POST /api/backups 导出 jovemage-v3（确认 manifest schema_version=5 且不含派生统计表），新增一次调用并更新统计后
//     执行原地覆盖恢复，验证旧代统计不可见、CallRecorder 实时窗口重置清空、重跑 CallStats.RunOnce 从恢复后源日志准确重建。
func TestF2App_SetupHotActivationStatsAndMonitorEndToEnd(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dataDir := filepath.Join(root, "fresh-data")
	cfgPath := filepath.Join(root, "conf", "config.json")
	adminPass := "f2-e2e-admin-secret-2026"
	noEnv := func(string) (string, bool) { return "", false }

	offset, sameDay := f2CompletedMinuteClockOffset(time.Now())
	startDayCN := time.Now().In(f2AsiaShanghaiZone).Format("2006-01-02")

	testPNG := makeP4TestPNG(t, 42, 160, 220, 16, 16)
	encodedPNG := base64.StdEncoding.EncodeToString(testPNG)

	upstream := testkit.NewMockUpstream(t)
	var (
		gateMu    sync.Mutex
		enteredCh chan struct{}
		releaseCh chan struct{}
		upSeq     atomic.Int64
	)
	upstream.Handle(http.MethodPost, chatgpt.CodexResponsesPath, func(w http.ResponseWriter, r *http.Request) {
		seq := upSeq.Add(1)
		gateMu.Lock()
		entered := enteredCh
		release := releaseCh
		gateMu.Unlock()
		if entered != nil && release != nil {
			select {
			case entered <- struct{}{}:
			default:
			}
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		// 保留极短耗时确保真实 duration_ms > 0（有效耗时样本）。
		time.Sleep(15 * time.Millisecond)
		writeP6SSE(w,
			fmt.Sprintf(`{"type":"response.output_item.done","item":{"id":"f2-img-%d","type":"image_generation_call","result":"%s"}}`, seq, encodedPNG),
			fmt.Sprintf(`{"type":"response.completed","response":{"id":"f2-resp-%d","output":[]}}`, seq),
		)
	})

	guard := f2LocalOnlyTransport(t, upstream.BaseURL()+chatgpt.CodexResponsesPath)

	// 1. 全新空白目录启动，确认未提前创建配置文件或数据目录。
	application, err := New(Options{
		ConfigPath: cfgPath,
		DataDir:    dataDir,
		Listen:     "127.0.0.1:0",
		Env:        noEnv,
		Transport:  guard,
		MediaNow:   func() time.Time { return time.Now().Add(offset) },
	})
	if err != nil {
		t.Fatalf("New blank setup app: %v", err)
	}
	t.Cleanup(func() { _ = application.Close() })

	for _, p := range []string{cfgPath, dataDir} {
		if _, statErr := os.Stat(p); !os.IsNotExist(statErr) {
			t.Fatalf("setup mode must not pre-create %s (err=%v)", p, statErr)
		}
	}

	h := application.Handler()

	// POST /auth/setup 完成 SQLite v5 首装并热切换。
	setupReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/auth/setup", strings.NewReader(mustP6JSON(map[string]any{
		"admin_password":   adminPass,
		"confirm_password": adminPass,
		"database":         map[string]any{"backend": storage.BackendSQLite},
	})))
	setupReq.Host = "127.0.0.1"
	setupReq.Header.Set("Origin", "http://127.0.0.1")
	setupReq.Header.Set("Content-Type", "application/json")
	setupRec := httptest.NewRecorder()
	h.ServeHTTP(setupRec, setupReq)
	if setupRec.Code != http.StatusOK {
		t.Fatalf("POST /auth/setup = %d %s", setupRec.Code, setupRec.Body.String())
	}

	sess := loginAppAdmin(t, application, adminPass)

	// 核验 GET /api/storage/info 为 SQLite 当前 schema_version 且业务存储全就绪。
	infoRec := httptest.NewRecorder()
	h.ServeHTTP(infoRec, sess.newRequest(http.MethodGet, "/api/storage/info", ""))
	if infoRec.Code != http.StatusOK {
		t.Fatalf("GET /api/storage/info = %d %s", infoRec.Code, infoRec.Body.String())
	}
	var storageInfo map[string]any
	if err := json.Unmarshal(infoRec.Body.Bytes(), &storageInfo); err != nil {
		t.Fatalf("decode /api/storage/info: %v", err)
	}
	backendObj, _ := storageInfo["backend"].(map[string]any)
	healthObj, _ := storageInfo["health"].(map[string]any)
	if backendObj["type"] != storage.BackendSQLite ||
		healthObj["ok"] != true ||
		healthObj["business_storage_ready"] != true ||
		healthObj["schema_version"] != float64(storage.CurrentSchemaVersion) {
		t.Fatalf("unexpected /api/storage/info after setup: %#v", storageInfo)
	}

	// 2. 空库态 GET /api/overview/stats?range=24h 立即 200，后台初始化完成后 coverage.status=="ready"、total==0、null 率/均值。
	var emptyStats logs.OverviewStatsResponse
	var emptyRawBody string
	deadline := time.Now().Add(3 * time.Second)
	for {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, sess.newRequest(http.MethodGet, "/api/overview/stats?range=24h", ""))
		if rec.Code != http.StatusOK {
			t.Fatalf("empty GET /api/overview/stats?range=24h = %d %s", rec.Code, rec.Body.String())
		}
		if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
			t.Fatalf("expected Cache-Control no-store, got %q", cc)
		}
		emptyRawBody = rec.Body.String()
		emptyStats = f2DecodeOverviewStats(t, rec.Body.Bytes())
		if emptyStats.Totals.Total != 0 || emptyStats.Totals.SuccessRate != nil || emptyStats.Totals.AvgDurationMs != nil {
			t.Fatalf("empty DB overview totals must be 0/null/null, got %+v", emptyStats.Totals)
		}
		if emptyStats.Coverage.Status == storage.CallStatsStatusReady && emptyStats.Coverage.Complete {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("empty DB overview stats did not become ready in time: coverage=%+v", emptyStats.Coverage)
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !emptyStats.Coverage.BackfillDone || emptyStats.Coverage.Generation < 1 {
		t.Fatalf("empty DB coverage unexpected: %+v", emptyStats.Coverage)
	}
	if len(emptyStats.Channels) != 0 || len(emptyStats.Models) != 0 || len(emptyStats.ModelSeries) != 0 {
		t.Fatalf("empty DB channels/models/series must be empty: ch=%d m=%d s=%d", len(emptyStats.Channels), len(emptyStats.Models), len(emptyStats.ModelSeries))
	}
	if !strings.Contains(emptyRawBody, `"success_rate":null`) || !strings.Contains(emptyRawBody, `"avg_duration_ms":null`) {
		t.Fatalf("expected explicit JSON null for success_rate/avg_duration_ms: %s", emptyRawBody)
	}
	headRec := httptest.NewRecorder()
	h.ServeHTTP(headRec, sess.newRequest(http.MethodHead, "/api/overview/stats?range=24h", ""))
	if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 {
		t.Fatalf("HEAD /api/overview/stats?range=24h = %d bodyLen=%d", headRec.Code, headRec.Body.Len())
	}

	// 3. 配置本地模拟 ChatGPT 上游、添加测试账号 + 应用 API Key。
	settingsRec := httptest.NewRecorder()
	h.ServeHTTP(settingsRec, sess.newRequest(http.MethodPost, "/api/settings", mustP6JSON(map[string]any{
		"channels": map[string]any{
			"chatgpt": map[string]any{
				"enabled":       true,
				"base_url":      upstream.BaseURL(),
				"skip_sentinel": true,
			},
		},
	})))
	if settingsRec.Code != http.StatusOK {
		t.Fatalf("POST /api/settings = %d %s", settingsRec.Code, settingsRec.Body.String())
	}

	accountJWT := makeP10UnsignedJWT(map[string]any{
		"client_id": accounts.CodexOAuthClientID,
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_plan_type":  "plus",
			"chatgpt_account_id": "f2-e2e-codex-acc-secret",
		},
	})
	accRec := httptest.NewRecorder()
	h.ServeHTTP(accRec, sess.newRequest(http.MethodPost, "/api/accounts", mustP6JSON(map[string]any{
		"accounts": []map[string]any{
			{
				"access_token": accountJWT,
				"email":        "f2-e2e-codex@example.invalid",
				"status":       "正常",
				"quota":        100,
			},
		},
	})))
	if accRec.Code != http.StatusOK {
		t.Fatalf("POST /api/accounts = %d %s", accRec.Code, accRec.Body.String())
	}

	keyRec := httptest.NewRecorder()
	h.ServeHTTP(keyRec, sess.newRequest(http.MethodPost, "/api/keys", mustP6JSON(map[string]any{
		"name":             "f2-e2e-key",
		"allowed_channels": []string{"chatgpt"},
	})))
	if keyRec.Code != http.StatusOK {
		t.Fatalf("POST /api/keys = %d %s", keyRec.Code, keyRec.Body.String())
	}
	var keyOut struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(keyRec.Body.Bytes(), &keyOut); err != nil || keyOut.Key == "" {
		t.Fatalf("decode key create: err=%v body=%s", err, keyRec.Body.String())
	}
	apiKey := keyOut.Key
	secretPrompt := "f2-private-prompt-must-never-leak-to-monitor"
	secrets := []string{adminPass, apiKey, accountJWT, "f2-e2e-codex-acc-secret", secretPrompt}

	// 阻塞本地上游并从真实 HTTP 入口发起 POST /v1/images/generations。
	gateEntered := make(chan struct{}, 1)
	gateRelease := make(chan struct{})
	gateMu.Lock()
	enteredCh = gateEntered
	releaseCh = gateRelease
	gateMu.Unlock()

	genDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		body := mustP6JSON(map[string]any{
			"model":           "gpt-image-2.6",
			"prompt":          secretPrompt,
			"response_format": "url",
			"n":               1,
		})
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/v1/images/generations", strings.NewReader(body))
		req.Host = "127.0.0.1"
		req.Header.Set("Authorization", "Bearer "+apiKey)
		req.Header.Set("Idempotency-Key", "f2-e2e-gen-1")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(observability.TraceIDHeader, "f2-trace-e2e-1")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		genDone <- rec
	}()

	select {
	case <-gateEntered:
	case <-time.After(5 * time.Second):
		close(gateRelease)
		t.Fatal("timed out waiting for POST /v1/images/generations to reach local MockUpstream")
	}

	// 阻塞期间检查 GET /api/monitor/realtime：window.active >= 1，active 列表包含本次在途调用。
	rtActiveRec := httptest.NewRecorder()
	h.ServeHTTP(rtActiveRec, sess.newRequest(http.MethodGet, "/api/monitor/realtime", ""))
	if rtActiveRec.Code != http.StatusOK {
		close(gateRelease)
		t.Fatalf("in-flight GET /api/monitor/realtime = %d %s", rtActiveRec.Code, rtActiveRec.Body.String())
	}
	testkit.AssertNoSecrets(t, "in-flight /api/monitor/realtime", rtActiveRec.Body.String(), secrets...)
	var rtActive map[string]any
	if err := json.Unmarshal(rtActiveRec.Body.Bytes(), &rtActive); err != nil {
		close(gateRelease)
		t.Fatalf("decode in-flight realtime: %v", err)
	}
	winActive, _ := rtActive["window"].(map[string]any)
	activeList, _ := rtActive["active"].([]any)
	if winActive["active"] != float64(1) || len(activeList) != 1 {
		close(gateRelease)
		t.Fatalf("expected 1 active call during upstream block, window=%#v active=%#v", winActive, activeList)
	}
	activeItem := activeList[0].(map[string]any)
	callID, _ := activeItem["call_id"].(string)
	if callID == "" ||
		activeItem["active"] != true ||
		activeItem["channel_id"] != "chatgpt" ||
		activeItem["model"] != "gpt-image-2.6" ||
		activeItem["current_stage"] != observability.StageUpstreamExecute {
		close(gateRelease)
		t.Fatalf("unexpected active monitor item: %#v", activeItem)
	}
	if _, hasDur := activeItem["duration_ms"]; hasDur {
		close(gateRelease)
		t.Fatalf("in-flight call must not carry duration_ms: %#v", activeItem)
	}

	// 阻塞期间检查 GET /api/monitor/realtime/{call_id}：返回在途状态与已发生的真实阶段事件。
	detailActiveRec := httptest.NewRecorder()
	h.ServeHTTP(detailActiveRec, sess.newRequest(http.MethodGet, "/api/monitor/realtime/"+callID, ""))
	if detailActiveRec.Code != http.StatusOK {
		close(gateRelease)
		t.Fatalf("in-flight GET /api/monitor/realtime/%s = %d %s", callID, detailActiveRec.Code, detailActiveRec.Body.String())
	}
	testkit.AssertNoSecrets(t, "in-flight /api/monitor/realtime/{call_id}", detailActiveRec.Body.String(), secrets...)
	var detailActivePayload map[string]any
	if err := json.Unmarshal(detailActiveRec.Body.Bytes(), &detailActivePayload); err != nil {
		close(gateRelease)
		t.Fatal(err)
	}
	detailActive, _ := detailActivePayload["detail"].(map[string]any)
	if detailActive["active"] != true || detailActive["current_stage"] != observability.StageUpstreamExecute {
		close(gateRelease)
		t.Fatalf("unexpected in-flight detail: %#v", detailActive)
	}
	inFlightStages := map[string]bool{}
	for _, raw := range detailActive["stages"].([]any) {
		ev := raw.(map[string]any)
		inFlightStages[fmt.Sprint(ev["stage"])+":"+fmt.Sprint(ev["status"])] = true
	}
	for _, want := range []string{
		"ingress:started", "ingress:ok",
		"account_select:started", "account_select:ok",
		"proxy_resolve:started", "proxy_resolve:ok",
		"upstream_execute:started",
	} {
		if !inFlightStages[want] {
			close(gateRelease)
			t.Fatalf("missing in-flight stage event %q in %#v", want, inFlightStages)
		}
	}
	if inFlightStages["result_save:started"] || inFlightStages["result_save:ok"] {
		close(gateRelease)
		t.Fatalf("in-flight detail must not prematurely emit result_save: %#v", inFlightStages)
	}

	// 放行上游并等待生图请求完成。
	close(gateRelease)
	gateMu.Lock()
	enteredCh = nil
	releaseCh = nil
	gateMu.Unlock()

	genRec := <-genDone
	if genRec.Code != http.StatusOK {
		t.Fatalf("POST /v1/images/generations = %d %s", genRec.Code, genRec.Body.String())
	}

	// 完成后核验 active 已移出、recent 出现完成记录、duration_ms != nil、stages 含真实阶段、零凭据泄露。
	rtDoneRec := httptest.NewRecorder()
	h.ServeHTTP(rtDoneRec, sess.newRequest(http.MethodGet, "/api/monitor/realtime", ""))
	if rtDoneRec.Code != http.StatusOK {
		t.Fatalf("post-complete GET /api/monitor/realtime = %d %s", rtDoneRec.Code, rtDoneRec.Body.String())
	}
	testkit.AssertNoSecrets(t, "post-complete /api/monitor/realtime", rtDoneRec.Body.String(), secrets...)
	var rtDone map[string]any
	if err := json.Unmarshal(rtDoneRec.Body.Bytes(), &rtDone); err != nil {
		t.Fatal(err)
	}
	winDone, _ := rtDone["window"].(map[string]any)
	activeDone, _ := rtDone["active"].([]any)
	recentDone, _ := rtDone["recent"].([]any)
	if winDone["active"] != float64(0) || len(activeDone) != 0 || winDone["completed"] != float64(1) || len(recentDone) != 1 {
		t.Fatalf("post-complete monitor window mismatch: window=%#v active=%d recent=%d", winDone, len(activeDone), len(recentDone))
	}
	recentItem := recentDone[0].(map[string]any)
	if recentItem["call_id"] != callID ||
		recentItem["status"] != float64(http.StatusOK) ||
		recentItem["duration_ms"] == nil ||
		recentItem["current_stage"] != observability.StageResultSave {
		t.Fatalf("unexpected completed recent item: %#v", recentItem)
	}

	detailDoneRec := httptest.NewRecorder()
	h.ServeHTTP(detailDoneRec, sess.newRequest(http.MethodGet, "/api/monitor/realtime/"+callID, ""))
	if detailDoneRec.Code != http.StatusOK {
		t.Fatalf("post-complete GET /api/monitor/realtime/%s = %d %s", callID, detailDoneRec.Code, detailDoneRec.Body.String())
	}
	testkit.AssertNoSecrets(t, "post-complete /api/monitor/realtime/{call_id}", detailDoneRec.Body.String(), secrets...)
	var detailDonePayload map[string]any
	if err := json.Unmarshal(detailDoneRec.Body.Bytes(), &detailDonePayload); err != nil {
		t.Fatal(err)
	}
	detailDone := detailDonePayload["detail"].(map[string]any)
	if detailDone["duration_ms"] == nil || detailDone["completed_at"] == "" {
		t.Fatalf("completed detail missing duration_ms or completed_at: %#v", detailDone)
	}
	doneStages := map[string]bool{}
	for _, raw := range detailDone["stages"].([]any) {
		ev := raw.(map[string]any)
		doneStages[fmt.Sprint(ev["stage"])+":"+fmt.Sprint(ev["status"])] = true
	}
	for _, want := range []string{
		"ingress:ok", "account_select:ok", "proxy_resolve:ok",
		"upstream_execute:ok", "result_save:started", "result_save:ok",
	} {
		if !doneStages[want] {
			t.Fatalf("missing completed stage %q in %#v", want, doneStages)
		}
	}

	// 4. 刷盘异步日志并驱动 CallStats.RunOnce，核验 range=24h 与今日自然日同 jm_call_logs 严格一致。
	if err := application.sqlLogs.Flush(ctx); err != nil {
		t.Fatalf("sqlLogs.Flush: %v", err)
	}
	_ = f2DrainCallStatsReady(ctx, t, application)

	stats24Rec := httptest.NewRecorder()
	h.ServeHTTP(stats24Rec, sess.newRequest(http.MethodGet, "/api/overview/stats?range=24h", ""))
	if stats24Rec.Code != http.StatusOK {
		t.Fatalf("GET /api/overview/stats?range=24h = %d %s", stats24Rec.Code, stats24Rec.Body.String())
	}
	testkit.AssertNoSecrets(t, "/api/overview/stats?range=24h", stats24Rec.Body.String(), secrets...)
	stats24 := f2DecodeOverviewStats(t, stats24Rec.Body.Bytes())
	if stats24.Coverage.Status != storage.CallStatsStatusReady || !stats24.Coverage.Complete {
		t.Fatalf("stats24 coverage not ready: %+v", stats24.Coverage)
	}
	if stats24.Totals.Total != 1 || stats24.Totals.Success != 1 || stats24.Totals.DurationSampleCount != 1 || stats24.Totals.AvgDurationMs == nil {
		t.Fatalf("stats24 totals unexpected: %+v", stats24.Totals)
	}
	assertF2OverviewMatchesDirectSQL(t, application.SQLStore, stats24)

	todayCN := time.Now().In(f2AsiaShanghaiZone).Format("2006-01-02")
	statsTodayRec := httptest.NewRecorder()
	h.ServeHTTP(statsTodayRec, sess.newRequest(http.MethodGet, fmt.Sprintf("/api/overview/stats?start_date=%s&end_date=%s", todayCN, todayCN), ""))
	if statsTodayRec.Code != http.StatusOK {
		t.Fatalf("GET /api/overview/stats today = %d %s", statsTodayRec.Code, statsTodayRec.Body.String())
	}
	statsToday := f2DecodeOverviewStats(t, statsTodayRec.Body.Bytes())
	if statsToday.RangeMode != logs.OverviewRangeModeDay || statsToday.Granularity != logs.OverviewGranularityHour || len(statsToday.Buckets) != 24 {
		t.Fatalf("today overview shape mismatch: mode=%s gran=%s buckets=%d", statsToday.RangeMode, statsToday.Granularity, len(statsToday.Buckets))
	}
	assertF2OverviewMatchesDirectSQL(t, application.SQLStore, statsToday)
	if sameDay && todayCN == startDayCN && statsToday.Totals.Total != 1 {
		t.Fatalf("today overview totals = %d, want 1", statsToday.Totals.Total)
	}

	// 5. 触发 POST /api/backups 导出 jovemage-v3 归档并校验 manifest schema_version 且不含派生统计表与控制台旁表。
	bkRec := httptest.NewRecorder()
	h.ServeHTTP(bkRec, sess.newRequest(http.MethodPost, "/api/backups", `{"include_images":false,"encrypt":false}`))
	if bkRec.Code != http.StatusOK {
		t.Fatalf("POST /api/backups = %d %s", bkRec.Code, bkRec.Body.String())
	}
	var bkOut struct {
		Item backup.LogicBackupSummary `json:"item"`
	}
	if err := json.Unmarshal(bkRec.Body.Bytes(), &bkOut); err != nil {
		t.Fatalf("decode backup create: %v body=%s", err, bkRec.Body.String())
	}
	if bkOut.Item.FormatVersion != backup.LogicFormatVersion || bkOut.Item.SchemaVersion != storage.CurrentSchemaVersion || bkOut.Item.FileName == "" {
		t.Fatalf("unexpected backup summary: %+v", bkOut.Item)
	}

	dlRec := httptest.NewRecorder()
	h.ServeHTTP(dlRec, sess.newRequest(http.MethodGet, "/api/backups/"+bkOut.Item.FileName+"/download", ""))
	if dlRec.Code != http.StatusOK {
		t.Fatalf("download backup = %d %s", dlRec.Code, dlRec.Body.String())
	}
	zr, err := zip.NewReader(bytes.NewReader(dlRec.Body.Bytes()), int64(dlRec.Body.Len()))
	if err != nil {
		t.Fatalf("open downloaded backup zip: %v", err)
	}
	var (
		foundManifest bool
		manifest      backup.LogicManifest
		tableFiles    int
	)
	for _, zf := range zr.File {
		if strings.Contains(zf.Name, "call_stats") {
			t.Fatalf("backup archive must NOT contain derived stats entry: %s", zf.Name)
		}
		if strings.HasPrefix(zf.Name, "tables/") && strings.HasSuffix(zf.Name, ".ndjson") {
			tableFiles++
		}
		if zf.Name == "manifest.json" {
			foundManifest = true
			rc, openErr := zf.Open()
			if openErr != nil {
				t.Fatalf("open manifest.json: %v", openErr)
			}
			rawManifest, readErr := io.ReadAll(rc)
			_ = rc.Close()
			if readErr != nil {
				t.Fatalf("read manifest.json: %v", readErr)
			}
			if err := json.Unmarshal(rawManifest, &manifest); err != nil {
				t.Fatalf("unmarshal manifest.json: %v", err)
			}
		}
	}
	if !foundManifest || manifest.FormatVersion != backup.LogicFormatVersion || manifest.SchemaVersion != storage.CurrentSchemaVersion {
		t.Fatalf("unexpected backup manifest: found=%v manifest=%+v", foundManifest, manifest)
	}
	if tableFiles != 12 || len(manifest.DomainCounts) != 12 {
		t.Fatalf("backup table count mismatch: files=%d domainCounts=%d", tableFiles, len(manifest.DomainCounts))
	}
	for _, forbidden := range []string{"call_stats", "call_stats_state", storage.TableCallStats, storage.TableCallStatsState} {
		if _, exists := manifest.DomainCounts[forbidden]; exists {
			t.Fatalf("manifest.domain_counts must not contain derived table %q", forbidden)
		}
	}

	// 备份后再新增一条调用并刷新统计（此时 total=2、monitor completed=2）。
	gen2Req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/v1/images/generations", strings.NewReader(mustP6JSON(map[string]any{
		"model":           "gpt-image-2.6",
		"prompt":          "post-backup-second-call",
		"response_format": "url",
		"n":               1,
	})))
	gen2Req.Host = "127.0.0.1"
	gen2Req.Header.Set("Authorization", "Bearer "+apiKey)
	gen2Req.Header.Set("Idempotency-Key", "f2-e2e-gen-2")
	gen2Req.Header.Set("Content-Type", "application/json")
	gen2Rec := httptest.NewRecorder()
	h.ServeHTTP(gen2Rec, gen2Req)
	if gen2Rec.Code != http.StatusOK {
		t.Fatalf("second POST /v1/images/generations = %d %s", gen2Rec.Code, gen2Rec.Body.String())
	}
	if err := application.sqlLogs.Flush(ctx); err != nil {
		t.Fatalf("second sqlLogs.Flush: %v", err)
	}
	stateBeforeRestore := f2DrainCallStatsReady(ctx, t, application)

	preRestoreRec := httptest.NewRecorder()
	h.ServeHTTP(preRestoreRec, sess.newRequest(http.MethodGet, "/api/overview/stats?range=24h", ""))
	if preRestoreRec.Code != http.StatusOK {
		t.Fatalf("pre-restore overview stats = %d %s", preRestoreRec.Code, preRestoreRec.Body.String())
	}
	preRestoreStats := f2DecodeOverviewStats(t, preRestoreRec.Body.Bytes())
	if preRestoreStats.Totals.Total != 2 {
		t.Fatalf("pre-restore totals.total = %d, want 2", preRestoreStats.Totals.Total)
	}

	// 预检并执行原地覆盖恢复至仅含 1 条日志的备份。
	inspectRec := httptest.NewRecorder()
	h.ServeHTTP(inspectRec, sess.newRequest(http.MethodPost, "/api/backups/inspect", mustP6JSON(map[string]any{
		"file_name": bkOut.Item.FileName,
	})))
	if inspectRec.Code != http.StatusOK {
		t.Fatalf("POST /api/backups/inspect = %d %s", inspectRec.Code, inspectRec.Body.String())
	}
	var preview struct {
		ArchiveSHA256    string `json:"archive_sha256"`
		TargetInstanceID string `json:"target_instance_id"`
	}
	if err := json.Unmarshal(inspectRec.Body.Bytes(), &preview); err != nil {
		t.Fatal(err)
	}

	restoreRec := httptest.NewRecorder()
	h.ServeHTTP(restoreRec, sess.newRequest(http.MethodPost, "/api/backups/restore", mustP6JSON(map[string]any{
		"file_name":               bkOut.Item.FileName,
		"confirm_overwrite":       true,
		"expected_archive_sha256": preview.ArchiveSHA256,
		"expected_instance_id":    preview.TargetInstanceID,
	})))
	if restoreRec.Code != http.StatusOK {
		t.Fatalf("POST /api/backups/restore = %d %s", restoreRec.Code, restoreRec.Body.String())
	}

	// 验证恢复后：
	// (a) 旧代派生统计行已清空不可见，代次严格递增，且响应绝不暴露恢复前 total=2；
	var oldGenRows int64
	if err := application.SQLStore.DB().Model(&storage.CallStatRow{}).
		Where("generation <= ?", stateBeforeRestore.Generation).
		Count(&oldGenRows).Error; err != nil {
		t.Fatalf("count old generation stats: %v", err)
	}
	if oldGenRows != 0 {
		t.Fatalf("old generation stats rows must be cleared on restore, found %d (oldGen=%d)", oldGenRows, stateBeforeRestore.Generation)
	}
	postRestoreImmediateRec := httptest.NewRecorder()
	h.ServeHTTP(postRestoreImmediateRec, sess.newRequest(http.MethodGet, "/api/overview/stats?range=24h", ""))
	if postRestoreImmediateRec.Code == http.StatusOK {
		immStats := f2DecodeOverviewStats(t, postRestoreImmediateRec.Body.Bytes())
		if immStats.Coverage.Generation <= stateBeforeRestore.Generation {
			t.Fatalf("expected generation > %d immediately after restore, got %d", stateBeforeRestore.Generation, immStats.Coverage.Generation)
		}
		if immStats.Totals.Total > 1 {
			t.Fatalf("old generation stats leaked after overwrite restore: totals.total=%d (want <=1)", immStats.Totals.Total)
		}
	} else if postRestoreImmediateRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unexpected immediate post-restore overview status=%d body=%s", postRestoreImmediateRec.Code, postRestoreImmediateRec.Body.String())
	}

	// (b) CallRecorder 实时窗口已被重置清空，恢复前 call_id 立即 404；
	rtClearedRec := httptest.NewRecorder()
	h.ServeHTTP(rtClearedRec, sess.newRequest(http.MethodGet, "/api/monitor/realtime", ""))
	if rtClearedRec.Code != http.StatusOK {
		t.Fatalf("post-restore GET /api/monitor/realtime = %d %s", rtClearedRec.Code, rtClearedRec.Body.String())
	}
	var rtCleared map[string]any
	if err := json.Unmarshal(rtClearedRec.Body.Bytes(), &rtCleared); err != nil {
		t.Fatal(err)
	}
	winCleared := rtCleared["window"].(map[string]any)
	if winCleared["active"] != float64(0) || winCleared["completed"] != float64(0) || winCleared["events"] != float64(0) {
		t.Fatalf("CallRecorder window was not reset after restore: %#v", winCleared)
	}
	oldCallRec := httptest.NewRecorder()
	h.ServeHTTP(oldCallRec, sess.newRequest(http.MethodGet, "/api/monitor/realtime/"+callID, ""))
	if oldCallRec.Code != http.StatusNotFound {
		t.Fatalf("pre-restore call_id must return 404 after window reset, got %d", oldCallRec.Code)
	}

	// (c) 重跑 CallStats.RunOnce 从恢复后的 1 条源日志准确重建并与 jm_call_logs 严格对账。
	rebuiltState := f2DrainCallStatsReady(ctx, t, application)
	if rebuiltState.Generation <= stateBeforeRestore.Generation {
		t.Fatalf("rebuilt generation = %d, want > %d", rebuiltState.Generation, stateBeforeRestore.Generation)
	}

	rebuiltRec := httptest.NewRecorder()
	h.ServeHTTP(rebuiltRec, sess.newRequest(http.MethodGet, "/api/overview/stats?range=24h", ""))
	if rebuiltRec.Code != http.StatusOK {
		t.Fatalf("rebuilt GET /api/overview/stats?range=24h = %d %s", rebuiltRec.Code, rebuiltRec.Body.String())
	}
	rebuiltStats := f2DecodeOverviewStats(t, rebuiltRec.Body.Bytes())
	if rebuiltStats.Coverage.Status != storage.CallStatsStatusReady || !rebuiltStats.Coverage.Complete {
		t.Fatalf("rebuilt coverage not ready: %+v", rebuiltStats.Coverage)
	}
	if rebuiltStats.Totals.Total != 1 || rebuiltStats.Totals.Success != 1 {
		t.Fatalf("rebuilt totals = %+v, want total=1 success=1", rebuiltStats.Totals)
	}
	assertF2OverviewMatchesDirectSQL(t, application.SQLStore, rebuiltStats)

	rebuiltTodayRec := httptest.NewRecorder()
	h.ServeHTTP(rebuiltTodayRec, sess.newRequest(http.MethodGet, fmt.Sprintf("/api/overview/stats?start_date=%s&end_date=%s", todayCN, todayCN), ""))
	if rebuiltTodayRec.Code != http.StatusOK {
		t.Fatalf("rebuilt today overview stats = %d %s", rebuiltTodayRec.Code, rebuiltTodayRec.Body.String())
	}
	assertF2OverviewMatchesDirectSQL(t, application.SQLStore, f2DecodeOverviewStats(t, rebuiltTodayRec.Body.Bytes()))
}

// TestF2App_ConcurrentGenerationWithStatsAndMonitorSmoke 验证高并发叠加观测冒烟（A2 / A3 / A8）：
// 隔离临时 SQLite + 本地快速 MockUpstream 并发发起 48 次独立生图请求，同时驱动 CallStats 追新、
// 每 20ms 轮询 GET /api/monitor/realtime、交替请求 GET /api/overview/stats?range=24h 与自然日区间；
// 断言 0 重复结算、0 生图错误、0 日志丢弃、派生统计与 jm_call_logs 逐桶对账 100% 一致，且 App.Close 优雅停机无死锁或泄漏。
func TestF2App_ConcurrentGenerationWithStatsAndMonitorSmoke(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	cfgPath := filepath.Join(root, "config.json")
	adminPass := "f2-smoke-admin-2026"

	offset, _ := f2CompletedMinuteClockOffset(time.Now())
	testPNG := makeP4TestPNG(t, 28, 130, 195, 16, 16)
	encodedPNG := base64.StdEncoding.EncodeToString(testPNG)

	upstream := testkit.NewMockUpstream(t)
	var upSeq atomic.Int64
	upstream.Handle(http.MethodPost, chatgpt.CodexResponsesPath, func(w http.ResponseWriter, r *http.Request) {
		seq := upSeq.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case <-time.After(3 * time.Millisecond):
		case <-r.Context().Done():
			return
		}
		writeP6SSE(w,
			fmt.Sprintf(`{"type":"response.output_item.done","item":{"id":"f2-smoke-%d","type":"image_generation_call","result":"%s"}}`, seq, encodedPNG),
			fmt.Sprintf(`{"type":"response.completed","response":{"id":"f2-smoke-resp-%d","output":[]}}`, seq),
		)
	})

	if err := config.WriteBootstrapConfig(ctx, cfgPath, map[string]any{
		"channels": map[string]any{
			"chatgpt": map[string]any{
				"enabled":       true,
				"base_url":      upstream.BaseURL(),
				"skip_sentinel": true,
			},
		},
	}); err != nil {
		t.Fatalf("WriteBootstrapConfig: %v", err)
	}

	env := func(k string) (string, bool) {
		switch k {
		case config.AdminPasswordEnv:
			return adminPass, true
		case storage.BackendEnv:
			return storage.BackendSQLite, true
		default:
			return "", false
		}
	}

	application, err := New(Options{
		ConfigPath: cfgPath,
		DataDir:    dataDir,
		Listen:     "127.0.0.1:0",
		Env:        env,
		Transport:  f2LocalOnlyTransport(t, upstream.BaseURL()+chatgpt.CodexResponsesPath),
		Budget:     policy.NewRateBudget(policy.RateBudgetConfig{PerSec: 200, Capacity: 200}),
		MediaNow:   func() time.Time { return time.Now().Add(offset) },
	})
	if err != nil {
		t.Fatalf("New smoke app: %v", err)
	}
	closed := false
	t.Cleanup(func() {
		if !closed {
			_ = application.Close()
		}
	})

	h := application.Handler()
	sess := loginAppAdmin(t, application, adminPass)

	// 准备 8 个独立 Codex 账号与 1 把应用密钥。
	const accountCount = 8
	accItems := make([]map[string]any, accountCount)
	for i := 0; i < accountCount; i++ {
		id := fmt.Sprintf("f2-smoke-acc-%d", i)
		accItems[i] = map[string]any{
			"access_token": makeP10UnsignedJWT(map[string]any{
				"client_id": accounts.CodexOAuthClientID,
				"https://api.openai.com/auth": map[string]any{
					"chatgpt_plan_type":  "plus",
					"chatgpt_account_id": id,
				},
			}),
			"email":  id + "@example.invalid",
			"status": "正常",
			"quota":  1000,
		}
	}
	seedRec := httptest.NewRecorder()
	h.ServeHTTP(seedRec, sess.newRequest(http.MethodPost, "/api/accounts", mustP6JSON(map[string]any{"accounts": accItems})))
	if seedRec.Code != http.StatusOK {
		t.Fatalf("seed accounts = %d %s", seedRec.Code, seedRec.Body.String())
	}

	keyRec := httptest.NewRecorder()
	h.ServeHTTP(keyRec, sess.newRequest(http.MethodPost, "/api/keys", mustP6JSON(map[string]any{
		"name":             "f2-smoke-key",
		"allowed_channels": []string{"chatgpt"},
	})))
	if keyRec.Code != http.StatusOK {
		t.Fatalf("create api key = %d %s", keyRec.Code, keyRec.Body.String())
	}
	var keyResp struct {
		Item struct {
			ID string `json:"id"`
		} `json:"item"`
		Key string `json:"key"`
	}
	if err := json.Unmarshal(keyRec.Body.Bytes(), &keyResp); err != nil || keyResp.Item.ID == "" || keyResp.Key == "" {
		t.Fatalf("decode api key: %v %s", err, keyRec.Body.String())
	}

	// 启动真实 HTTP 测试服务器以便多协程并发走完整 Gin + HTTP 栈。
	srv := httptest.NewServer(h)
	defer srv.Close()
	client := &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			MaxIdleConns:        32,
			MaxIdleConnsPerHost: 32,
		},
	}
	defer client.CloseIdleConnections()

	const totalRequests = 48
	const workers = 8

	pollCtx, cancelPoll := context.WithCancel(ctx)
	var (
		pollWG         sync.WaitGroup
		monitorPolls   atomic.Int64
		overviewOK     atomic.Int64
		statsTicks     atomic.Int64
		bgErrMu        sync.Mutex
		bgErrors       []string
		recordBGErr    = func(msg string) {
			bgErrMu.Lock()
			if len(bgErrors) < 10 {
				bgErrors = append(bgErrors, msg)
			}
			bgErrMu.Unlock()
		}
	)

	// 后台并发 1：持续驱动 CallStatsEngine 追新。
	pollWG.Add(1)
	go func() {
		defer pollWG.Done()
		runStep := func() {
			if err := application.CallStats.RunOnce(pollCtx); err != nil {
				if pollCtx.Err() == nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
					recordBGErr(fmt.Sprintf("CallStats.RunOnce: %v", err))
				}
			} else {
				statsTicks.Add(1)
			}
		}
		runStep()
		ticker := time.NewTicker(15 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-pollCtx.Done():
				return
			case <-ticker.C:
				runStep()
			}
		}
	}()

	// 后台并发 2：每 20ms 轮询 GET /api/monitor/realtime。
	pollWG.Add(1)
	go func() {
		defer pollWG.Done()
		pollMonitor := func() {
			req, err := http.NewRequestWithContext(pollCtx, http.MethodGet, srv.URL+"/api/monitor/realtime", nil)
			if err != nil {
				return
			}
			req.AddCookie(sess.cookie)
			res, err := client.Do(req)
			if err != nil {
				if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
					recordBGErr(fmt.Sprintf("GET /api/monitor/realtime transport: %v", err))
				}
				return
			}
			raw, readErr := io.ReadAll(io.LimitReader(res.Body, 512<<10))
			_ = res.Body.Close()
			if readErr != nil || res.StatusCode != http.StatusOK {
				if pollCtx.Err() == nil {
					recordBGErr(fmt.Sprintf("GET /api/monitor/realtime status=%d err=%v", res.StatusCode, readErr))
				}
				return
			}
			var payload map[string]any
			if err := json.Unmarshal(raw, &payload); err != nil {
				recordBGErr(fmt.Sprintf("decode monitor payload: %v", err))
				return
			}
			monitorPolls.Add(1)
		}
		pollMonitor()
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-pollCtx.Done():
				return
			case <-ticker.C:
				pollMonitor()
			}
		}
	}()

	// 后台并发 3：交替查询 GET /api/overview/stats?range=24h 与自然日区间（单日 / 两日）。
	todayStr := time.Now().In(f2AsiaShanghaiZone).Format("2006-01-02")
	yesterdayStr := time.Now().In(f2AsiaShanghaiZone).AddDate(0, 0, -1).Format("2006-01-02")
	overviewPaths := []string{
		"/api/overview/stats?range=24h",
		fmt.Sprintf("/api/overview/stats?start_date=%s&end_date=%s", todayStr, todayStr),
		fmt.Sprintf("/api/overview/stats?start_date=%s&end_date=%s", yesterdayStr, todayStr),
	}
	pollWG.Add(1)
	go func() {
		defer pollWG.Done()
		idx := 0
		pollOverview := func() {
			path := overviewPaths[idx%len(overviewPaths)]
			idx++
			req, err := http.NewRequestWithContext(pollCtx, http.MethodGet, srv.URL+path, nil)
			if err != nil {
				return
			}
			req.AddCookie(sess.cookie)
			res, err := client.Do(req)
			if err != nil {
				if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
					recordBGErr(fmt.Sprintf("GET %s transport: %v", path, err))
				}
				return
			}
			raw, readErr := io.ReadAll(io.LimitReader(res.Body, 512<<10))
			_ = res.Body.Close()
			if readErr != nil {
				if pollCtx.Err() == nil {
					recordBGErr(fmt.Sprintf("read %s: %v", path, readErr))
				}
				return
			}
			if res.StatusCode == http.StatusServiceUnavailable && strings.Contains(string(raw), "overview_stats_busy") {
				// 高频并发写入期间允许受控 busy 重试语义，但不允许 500 或 4xx。
				return
			}
			if res.StatusCode != http.StatusOK {
				if pollCtx.Err() == nil {
					recordBGErr(fmt.Sprintf("GET %s status=%d body=%s", path, res.StatusCode, string(raw)))
				}
				return
			}
			var statsResp logs.OverviewStatsResponse
			if err := json.Unmarshal(raw, &statsResp); err != nil {
				recordBGErr(fmt.Sprintf("decode %s: %v", path, err))
				return
			}
			var sumB int64
			for _, b := range statsResp.Buckets {
				sumB += b.Total
			}
			if sumB != statsResp.Totals.Total {
				recordBGErr(fmt.Sprintf("inconsistent snapshot on %s: sum(buckets)=%d != totals=%d", path, sumB, statsResp.Totals.Total))
				return
			}
			overviewOK.Add(1)
		}
		pollOverview()
		ticker := time.NewTicker(25 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-pollCtx.Done():
				return
			case <-ticker.C:
				pollOverview()
			}
		}
	}()

	// 并发发起 48 次独立生图请求。
	jobs := make(chan int, totalRequests)
	for i := 0; i < totalRequests; i++ {
		jobs <- i
	}
	close(jobs)

	var (
		genWG    sync.WaitGroup
		genErrMu sync.Mutex
		genErrs  []string
		relMu    sync.Mutex
		rels     = make(map[string]string, totalRequests)
	)
	for w := 0; w < workers; w++ {
		genWG.Add(1)
		go func() {
			defer genWG.Done()
			for idx := range jobs {
				idem := fmt.Sprintf("f2-smoke-req-%03d", idx)
				body := fmt.Sprintf(`{"model":"gpt-image-2.6","prompt":"smoke-%03d","response_format":"url","n":1}`, idx)
				req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/v1/images/generations", strings.NewReader(body))
				req.Header.Set("Authorization", "Bearer "+keyResp.Key)
				req.Header.Set("Idempotency-Key", idem)
				req.Header.Set("Content-Type", "application/json")
				res, err := client.Do(req)
				if err != nil {
					genErrMu.Lock()
					genErrs = append(genErrs, fmt.Sprintf("%s transport: %v", idem, err))
					genErrMu.Unlock()
					continue
				}
				raw, readErr := io.ReadAll(io.LimitReader(res.Body, 64<<10))
				_ = res.Body.Close()
				if readErr != nil || res.StatusCode != http.StatusOK {
					genErrMu.Lock()
					genErrs = append(genErrs, fmt.Sprintf("%s status=%d err=%v body=%s", idem, res.StatusCode, readErr, string(raw)))
					genErrMu.Unlock()
					continue
				}
				var out struct {
					Data []struct {
						URL string `json:"url"`
					} `json:"data"`
				}
				if err := json.Unmarshal(raw, &out); err != nil || len(out.Data) != 1 || !strings.Contains(out.Data[0].URL, "/images/") {
					genErrMu.Lock()
					genErrs = append(genErrs, fmt.Sprintf("%s invalid payload: %s", idem, string(raw)))
					genErrMu.Unlock()
					continue
				}
				rel := out.Data[0].URL[strings.Index(out.Data[0].URL, "/images/")+len("/images/"):]
				relMu.Lock()
				rels[idem] = rel
				relMu.Unlock()
			}
		}()
	}
	genWG.Wait()

	cancelPoll()
	pollWG.Wait()

	if len(genErrs) > 0 {
		t.Fatalf("expected 0 generation errors, got %d (first: %s)", len(genErrs), genErrs[0])
	}
	if len(bgErrors) > 0 {
		t.Fatalf("background stats/monitor polling errors: %v", bgErrors)
	}
	if monitorPolls.Load() == 0 || overviewOK.Load() == 0 {
		t.Fatalf("expected concurrent monitor/overview activity: monitorPolls=%d overviewOK=%d statsTicks=%d",
			monitorPolls.Load(), overviewOK.Load(), statsTicks.Load())
	}

	// 排空日志并驱动统计引擎追平。
	if err := application.sqlLogs.Flush(ctx); err != nil {
		t.Fatalf("sqlLogs.Flush: %v", err)
	}
	logStats := application.sqlLogs.Stats()
	if logStats.DroppedFull != 0 || logStats.DroppedWriteFailed != 0 || logStats.UncertainCommits != 0 ||
		logStats.Enqueued != logStats.Flushed || logStats.Flushed != totalRequests {
		t.Fatalf("log loss or count mismatch: %+v (want flushed=%d)", logStats, totalRequests)
	}

	finalState := f2DrainCallStatsReady(ctx, t, application)

	// 核验 0 重复结算与 1-to-1 落盘绑定。
	db := application.SQLStore.DB().WithContext(ctx)
	var tasksCnt, galleryCnt, dedupCnt, usageCnt int64
	if err := db.Model(&storage.ImageTaskRow{}).Where("status = ? AND usage_recorded = ? AND outbound_count = 1 AND succeeded_count = 1", "succeeded", true).Count(&tasksCnt).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&storage.GalleryItemRow{}).Where("owner_key_id = ?", keyResp.Item.ID).Count(&galleryCnt).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&storage.DedupFactRow{}).Where("usage_settled = ?", true).Count(&dedupCnt).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&storage.ChannelUsageRow{}).Where("api_key_id = ? AND result = ? AND quota_cost = 1", keyResp.Item.ID, "success").Count(&usageCnt).Error; err != nil {
		t.Fatal(err)
	}
	if int64(upstream.Count()) != totalRequests ||
		tasksCnt != totalRequests || galleryCnt != totalRequests || dedupCnt != totalRequests || usageCnt != totalRequests || len(rels) != totalRequests {
		t.Fatalf("duplicate or missing settlement: upstream=%d tasks=%d gallery=%d dedup=%d usage=%d rels=%d want=%d",
			upstream.Count(), tasksCnt, galleryCnt, dedupCnt, usageCnt, len(rels), totalRequests)
	}
	// 1-to-1 精确关联校验：每条任务对应唯一图库文件、唯一防重事实与唯一用量扣费记录。
	var joined []struct{ IdempotencyKey, TaskID, Rel, SettleKey string }
	if err := db.Table(storage.TableImageTasks+" AS t").
		Select("t.idempotency_key, t.task_id, g.rel, d.settle_key").
		Joins("JOIN "+storage.TableGalleryItems+" AS g ON g.task_id = t.task_id").
		Joins("JOIN "+storage.TableDedupFacts+" AS d ON d.task_id = t.task_id AND d.scope_hash = t.scope_hash").
		Where("t.status = ? AND t.usage_recorded = ? AND t.caller_id = ? AND t.outbound_count = 1 AND t.succeeded_count = 1", "succeeded", true, keyResp.Item.ID).
		Where("g.owner_key_id = ? AND g.local_available = ? AND d.usage_settled = ?", keyResp.Item.ID, true, true).
		Scan(&joined).Error; err != nil || len(joined) != totalRequests {
		t.Fatalf("1-to-1 task/gallery/dedup join mismatch: matched=%d want=%d err=%v", len(joined), totalRequests, err)
	}
	var billedIDs []string
	if err := db.Model(&storage.ChannelUsageRow{}).
		Where("api_key_id = ? AND result = ? AND quota_cost = 1", keyResp.Item.ID, "success").
		Pluck("entry_id", &billedIDs).Error; err != nil {
		t.Fatalf("pluck channel_usage entry_id: %v", err)
	}
	billed := make(map[string]bool, len(billedIDs))
	for _, id := range billedIDs {
		billed[id] = true
	}
	for _, row := range joined {
		if row.Rel == "" || rels[row.IdempotencyKey] != row.Rel || row.SettleKey != "img-"+row.TaskID || !billed[row.SettleKey] {
			t.Fatalf("missing image linkage or duplicate settlement: %+v", row)
		}
		delete(billed, row.SettleKey)
	}
	if len(billed) != 0 {
		t.Fatalf("unmatched extra channel_usage settlements remaining: %d", len(billed))
	}

	// 核验实时监控完成计数。
	rtFinalRec := httptest.NewRecorder()
	h.ServeHTTP(rtFinalRec, sess.newRequest(http.MethodGet, "/api/monitor/realtime", ""))
	if rtFinalRec.Code != http.StatusOK {
		t.Fatalf("final monitor status=%d", rtFinalRec.Code)
	}
	var rtFinal map[string]any
	if err := json.Unmarshal(rtFinalRec.Body.Bytes(), &rtFinal); err != nil {
		t.Fatal(err)
	}
	winFinal := rtFinal["window"].(map[string]any)
	sumFinal := rtFinal["summary"].(map[string]any)
	if winFinal["active"] != float64(0) || winFinal["completed"] != float64(totalRequests) ||
		sumFinal["success"] != float64(totalRequests) || sumFinal["duration_sample_count"] != float64(totalRequests) ||
		sumFinal["p95_duration_ms"] == nil {
		t.Fatalf("final monitor counts mismatch: window=%#v summary=%#v", winFinal, sumFinal)
	}

	// 核验派生统计（range=24h / 今日单日 / 两日多日）与 jm_call_logs 逐桶 100% 对账一致。
	for _, path := range overviewPaths {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, sess.newRequest(http.MethodGet, path, ""))
		if rec.Code != http.StatusOK {
			t.Fatalf("final GET %s = %d %s", path, rec.Code, rec.Body.String())
		}
		resp := f2DecodeOverviewStats(t, rec.Body.Bytes())
		if resp.Coverage.Status != storage.CallStatsStatusReady || !resp.Coverage.Complete {
			t.Fatalf("final %s coverage not ready: %+v", path, resp.Coverage)
		}
		assertF2OverviewMatchesDirectSQL(t, application.SQLStore, resp)
		if path == "/api/overview/stats?range=24h" && resp.Totals.Total != totalRequests {
			t.Fatalf("final 24h totals.total = %d, want %d", resp.Totals.Total, totalRequests)
		}
	}

	// 另核对派生小时桶全局总和 == 源日志总条数。
	var derivedHourTotal int64
	if err := db.Model(&storage.CallStatRow{}).
		Where("generation = ? AND granularity = ?", finalState.Generation, storage.CallStatsGranularityHour).
		Select("COALESCE(SUM(total_count), 0)").
		Scan(&derivedHourTotal).Error; err != nil {
		t.Fatal(err)
	}
	if derivedHourTotal != totalRequests {
		t.Fatalf("derived hour bucket sum = %d, want %d", derivedHourTotal, totalRequests)
	}

	// 优雅停机无死锁或连接泄漏（5s 看门狗 + 幂等二次 Close）。
	srv.Close()
	closeDone := make(chan error, 1)
	go func() {
		closeDone <- application.Close()
	}()
	select {
	case closeErr := <-closeDone:
		closed = true
		if closeErr != nil {
			t.Fatalf("App.Close returned error: %v", closeErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("App.Close deadlocked or exceeded 5s graceful shutdown timeout")
	}
	if application.SQLStore.Backend().OK {
		t.Fatal("SQLStore remained open after App.Close()")
	}
	if err := application.Close(); err != nil {
		t.Fatalf("idempotent second App.Close returned error: %v", err)
	}
}
