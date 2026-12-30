package logs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/jiujiu532/jovemage/internal/storage"
)

const (
	// OverviewStatsScopeDerived 标明响应来自可重建派生统计表，非明细扫描也非计费账本。
	OverviewStatsScopeDerived = "derived"
	// OverviewStatsTimezone 固定输出时区名称（UTC+8）。
	OverviewStatsTimezone = "Asia/Shanghai"

	OverviewRangeMode24h      = "24h"
	OverviewRangeModeDates    = "dates"
	OverviewRangeModeDay      = "day"
	OverviewRangeModeMultiDay = "multi_day"

	OverviewGranularityHour = "hour"
	OverviewGranularityDay  = "day"

	OverviewMaxDateRangeDays = 365
	OverviewTopModelsLimit   = 20
	OverviewTopSeriesLimit   = 8
	OverviewOtherModelKey    = "__other__"

	overviewReadConsistencyRetries = 2
)

// asiaShanghaiZone 固定 UTC+8，跨平台不依赖宿主机 tzdata，确保不同 time.Local 下输出字节一致。
var asiaShanghaiZone = time.FixedZone(OverviewStatsTimezone, 8*3600)

// OverviewStatsValidationError 表示概览统计查询输入参数不合法（HTTP 层映射为 400）。
type OverviewStatsValidationError struct {
	Code    string
	Message string
}

func (e *OverviewStatsValidationError) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

// OverviewStatsRequest 描述管理端概览历史调用统计的规范查询参数（range=24h 与 start_date/end_date 严格互斥）。
type OverviewStatsRequest struct {
	RangeMode string // "24h" | "dates"
	StartDate string // YYYY-MM-DD（UTC+8 双端包含，仅 RangeMode=="dates"）
	EndDate   string // YYYY-MM-DD（UTC+8 双端包含，仅 RangeMode=="dates"）
}

type validatedOverviewRequest struct {
	mode        string // "24h" | "day" | "multi_day"
	startDate   string
	endDate     string
	startDayMin int64
	endDayMin   int64 // 右开（次日 00:00 +08:00）
	dayCount    int
	canonical   string
}

// OverviewStatsResponse 是 GET|HEAD /api/overview/stats 的冻结响应结构。
type OverviewStatsResponse struct {
	Scope       string                     `json:"scope"`
	RangeMode   string                     `json:"range_mode"`
	Granularity string                     `json:"granularity"`
	Timezone    string                     `json:"timezone"`
	From        string                     `json:"from"`
	ToExclusive string                     `json:"to_exclusive"`
	AsOf        string                     `json:"as_of"`
	Coverage    OverviewStatsCoverage      `json:"coverage"`
	Totals      OverviewStatsTotals        `json:"totals"`
	Buckets     []OverviewStatsBucket      `json:"buckets"`
	Channels    []OverviewStatsChannelItem `json:"channels"`
	Models      []OverviewStatsModelItem   `json:"models"`
	ModelSeries []OverviewStatsModelSeries `json:"model_series"`
}

// OverviewStatsCoverage 诚实描述当前派生统计代次、回填进度、水位覆盖边界及异步日志丢弃告警。
type OverviewStatsCoverage struct {
	Status              string   `json:"status"`
	Complete            bool     `json:"complete"`
	Generation          uint64   `json:"generation"`
	BackfillDone        bool     `json:"backfill_done"`
	BackfillProgressPct *float64 `json:"backfill_progress_pct"`
	WatermarkAt         *string  `json:"watermark_at"`
	CoveredFrom         *string  `json:"covered_from"`
	CoveredToExclusive  *string  `json:"covered_to_exclusive"`
	LogDroppedCount     int64    `json:"log_dropped_count"`
	LogUncertainCount   int64    `json:"log_uncertain_count"`
	Notice              string   `json:"notice"`
}

// OverviewStatsTotals 提供选定范围内与 buckets/channels/models 严格可对账的区间总计。
type OverviewStatsTotals struct {
	Total                    int64    `json:"total"`
	Success                  int64    `json:"success"`
	Failed                   int64    `json:"failed"`
	Limited                  int64    `json:"limited"`
	Unknown                  int64    `json:"unknown"`
	SuccessRate              *float64 `json:"success_rate"`
	AvgDurationMs            *float64 `json:"avg_duration_ms"`
	DurationSampleCount      int64    `json:"duration_sample_count"`
	ActiveModelCount         int      `json:"active_model_count"`
	NamedModelCallsTotal     int64    `json:"named_model_calls_total"`
	UnnamedModelCallsTotal   int64    `json:"unnamed_model_calls_total"`
	NamedChannelCallsTotal   int64    `json:"named_channel_calls_total"`
	UnnamedChannelCallsTotal int64    `json:"unnamed_channel_calls_total"`
}

// OverviewStatsBucketChannel 表示单时间桶内按渠道分解的调用统计。
type OverviewStatsBucketChannel struct {
	ChannelID           string   `json:"channel_id"`
	Present             bool     `json:"present"`
	Total               int64    `json:"total"`
	Success             int64    `json:"success"`
	Failed              int64    `json:"failed"`
	Limited             int64    `json:"limited"`
	Unknown             int64    `json:"unknown"`
	SuccessRate         *float64 `json:"success_rate"`
	AvgDurationMs       *float64 `json:"avg_duration_ms"`
	DurationSampleCount int64    `json:"duration_sample_count"`
}

// OverviewStatsBucket 表示趋势图中的单个小时或自然日展示桶。
type OverviewStatsBucket struct {
	Start               string                       `json:"start"`
	EndExclusive        string                       `json:"end_exclusive"`
	Label               string                       `json:"label"`
	Covered             bool                         `json:"covered"`
	Total               int64                        `json:"total"`
	Success             int64                        `json:"success"`
	Failed              int64                        `json:"failed"`
	Limited             int64                        `json:"limited"`
	Unknown             int64                        `json:"unknown"`
	SuccessRate         *float64                     `json:"success_rate"`
	AvgDurationMs       *float64                     `json:"avg_duration_ms"`
	DurationSampleCount int64                        `json:"duration_sample_count"`
	ByChannel           []OverviewStatsBucketChannel `json:"by_channel"`
}

// OverviewStatsChannelItem 表示区间内分渠道汇总项（按 total DESC, channel_id ASC 排序）。
type OverviewStatsChannelItem struct {
	ChannelID           string   `json:"channel_id"`
	Present             bool     `json:"present"`
	Total               int64    `json:"total"`
	Success             int64    `json:"success"`
	Failed              int64    `json:"failed"`
	Limited             int64    `json:"limited"`
	Unknown             int64    `json:"unknown"`
	SuccessRate         *float64 `json:"success_rate"`
	AvgDurationMs       *float64 `json:"avg_duration_ms"`
	DurationSampleCount int64    `json:"duration_sample_count"`
	SharePercent        float64  `json:"share_percent"`
}

// OverviewStatsModelItem 表示区间内模型分布与排行项（Top 20 + __other__ + 未标模型单列）。
type OverviewStatsModelItem struct {
	Model               string   `json:"model"`
	Present             bool     `json:"present"`
	IsOther             bool     `json:"is_other"`
	Total               int64    `json:"total"`
	Success             int64    `json:"success"`
	Failed              int64    `json:"failed"`
	Limited             int64    `json:"limited"`
	Unknown             int64    `json:"unknown"`
	SuccessRate         *float64 `json:"success_rate"`
	AvgDurationMs       *float64 `json:"avg_duration_ms"`
	DurationSampleCount int64    `json:"duration_sample_count"`
	SharePercent        float64  `json:"share_percent"`
}

// OverviewStatsModelSeries 表示模型按时间桶对齐的趋势序列（Top 8 + __other__ + 未标模型单列）。
type OverviewStatsModelSeries struct {
	Model   string  `json:"model"`
	Present bool    `json:"present"`
	IsOther bool    `json:"is_other"`
	Total   int64   `json:"total"`
	Points  []int64 `json:"points"`
}

// ValidateOverviewStatsRequest 严格校验概览统计查询条件（固定 UTC+8，不支持未来日期、反序或超过 365 天）。
func ValidateOverviewStatsRequest(req OverviewStatsRequest, now time.Time) error {
	_, err := validateOverviewStatsRequest(req, now)
	return err
}

func validateOverviewStatsRequest(req OverviewStatsRequest, now time.Time) (validatedOverviewRequest, error) {
	if now.IsZero() {
		now = time.Now()
	}
	mode := strings.TrimSpace(req.RangeMode)
	startStr := strings.TrimSpace(req.StartDate)
	endStr := strings.TrimSpace(req.EndDate)

	switch mode {
	case OverviewRangeMode24h:
		if startStr != "" || endStr != "" {
			return validatedOverviewRequest{}, &OverviewStatsValidationError{
				Code:    "conflicting_range_params",
				Message: "range=24h 不能与 start_date 或 end_date 同时指定",
			}
		}
		return validatedOverviewRequest{
			mode:      OverviewRangeMode24h,
			canonical: "24h",
		}, nil

	case OverviewRangeModeDates:
		if startStr == "" || endStr == "" {
			return validatedOverviewRequest{}, &OverviewStatsValidationError{
				Code:    "missing_date_range",
				Message: "自定义日期查询必须同时提供 start_date 和 end_date",
			}
		}
		startDay, ok := parseStrictUTC8Date(startStr)
		if !ok {
			return validatedOverviewRequest{}, &OverviewStatsValidationError{
				Code:    "invalid_date",
				Message: "start_date 格式无效，必须为 YYYY-MM-DD",
			}
		}
		endDay, ok := parseStrictUTC8Date(endStr)
		if !ok {
			return validatedOverviewRequest{}, &OverviewStatsValidationError{
				Code:    "invalid_date",
				Message: "end_date 格式无效，必须为 YYYY-MM-DD",
			}
		}
		if startDay.After(endDay) {
			return validatedOverviewRequest{}, &OverviewStatsValidationError{
				Code:    "invalid_date_order",
				Message: "start_date 不能晚于 end_date",
			}
		}
		todayStr := now.In(asiaShanghaiZone).Format("2006-01-02")
		if startStr > todayStr || endStr > todayStr {
			return validatedOverviewRequest{}, &OverviewStatsValidationError{
				Code:    "future_date_not_allowed",
				Message: "查询日期不能晚于当前 UTC+8 自然日",
			}
		}
		dayCount := int(endDay.Sub(startDay)/(24*time.Hour)) + 1
		if dayCount < 1 || dayCount > OverviewMaxDateRangeDays {
			return validatedOverviewRequest{}, &OverviewStatsValidationError{
				Code:    "date_range_too_large",
				Message: fmt.Sprintf("查询日期跨度最多支持 %d 个自然日", OverviewMaxDateRangeDays),
			}
		}
		startDayMin := startDay.UTC().Unix() / 60
		endDayMin := endDay.AddDate(0, 0, 1).UTC().Unix() / 60
		resolvedMode := OverviewRangeModeMultiDay
		if dayCount == 1 {
			resolvedMode = OverviewRangeModeDay
		}
		return validatedOverviewRequest{
			mode:        resolvedMode,
			startDate:   startStr,
			endDate:     endStr,
			startDayMin: startDayMin,
			endDayMin:   endDayMin,
			dayCount:    dayCount,
			canonical:   fmt.Sprintf("dates:%s:%s", startStr, endStr),
		}, nil

	default:
		return validatedOverviewRequest{}, &OverviewStatsValidationError{
			Code:    "invalid_range",
			Message: "仅支持 range=24h 或 start_date 与 end_date 日期区间查询",
		}
	}
}

func parseStrictUTC8Date(raw string) (time.Time, bool) {
	if len(raw) != 10 || raw[4] != '-' || raw[7] != '-' {
		return time.Time{}, false
	}
	for i := 0; i < len(raw); i++ {
		if i == 4 || i == 7 {
			continue
		}
		if raw[i] < '0' || raw[i] > '9' {
			return time.Time{}, false
		}
	}
	t, err := time.ParseInLocation("2006-01-02", raw, asiaShanghaiZone)
	if err != nil {
		return time.Time{}, false
	}
	if t.Format("2006-01-02") != raw {
		return time.Time{}, false
	}
	return t, true
}

// QueryOverviewStats 仅从派生统计表 jm_call_stats / jm_call_stats_state 读取一致视图并返回概览全量统计，
// 严禁扫描 jm_call_logs 明细表做冷回退；内置相同查询键的有界单飞合并与读并发信号量限流。
func (e *CallStatsEngine) QueryOverviewStats(ctx context.Context, req OverviewStatsRequest) (OverviewStatsResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	now := e.now()
	parsed, err := validateOverviewStatsRequest(req, now)
	if err != nil {
		return OverviewStatsResponse{}, err
	}
	if e == nil || e.store == nil || e.store.DB() == nil {
		return OverviewStatsResponse{}, ErrCallStatsNotReady
	}
	if e.isPaused() {
		return OverviewStatsResponse{}, ErrCallStatsPaused
	}
	if err := ctx.Err(); err != nil {
		return OverviewStatsResponse{}, err
	}

	// 按规范查询键有界单飞合并：各调用方保留独立取消，不因 leader 取消中断搭车请求。
	// 启动新单飞协程前在 e.mu 下校验 paused/stopped、捕获当前 readCtx 与 readWG 并完成 Add(1)，
	// 确保与 PauseAndDrain / Stop 的 readCancel + Wait 严格互斥且零 WaitGroup 竞态。
	e.sfMu.Lock()
	if flight, ok := e.inflight[parsed.canonical]; ok {
		e.sfMu.Unlock()
		select {
		case <-flight.done:
			if flight.err != nil {
				return OverviewStatsResponse{}, flight.err
			}
			return cloneOverviewStatsResponse(flight.resp), nil
		case <-ctx.Done():
			return OverviewStatsResponse{}, ctx.Err()
		}
	}

	e.mu.Lock()
	if e.paused || e.stopped {
		e.mu.Unlock()
		e.sfMu.Unlock()
		return OverviewStatsResponse{}, ErrCallStatsPaused
	}
	if e.readCtx == nil {
		e.readCtx, e.readCancel = context.WithCancel(context.Background())
	}
	if e.readWG == nil {
		e.readWG = &sync.WaitGroup{}
	}
	parentReadCtx := e.readCtx
	readWG := e.readWG
	readWG.Add(1)
	e.mu.Unlock()

	flight := &overviewStatsInflight{done: make(chan struct{})}
	e.inflight[parsed.canonical] = flight
	e.sfMu.Unlock()

	go func() {
		defer readWG.Done()
		defer func() {
			e.sfMu.Lock()
			if e.inflight[parsed.canonical] == flight {
				delete(e.inflight, parsed.canonical)
			}
			e.sfMu.Unlock()
			close(flight.done)
		}()

		qCtx, cancel := context.WithTimeout(parentReadCtx, e.cfg.QueryTimeout)
		defer cancel()

		select {
		case e.readSem <- struct{}{}:
			defer func() { <-e.readSem }()
		case <-qCtx.Done():
			if e.isPaused() || e.isStopped() || parentReadCtx.Err() != nil {
				flight.err = ErrCallStatsPaused
			} else {
				flight.err = ErrCallStatsBusy
			}
			return
		}

		if e.isPaused() || e.isStopped() || parentReadCtx.Err() != nil {
			flight.err = ErrCallStatsPaused
			return
		}
		resp, qErr := e.queryOverviewStatsConsistent(qCtx, parsed)
		if e.isPaused() || e.isStopped() || parentReadCtx.Err() != nil {
			flight.resp = OverviewStatsResponse{}
			flight.err = ErrCallStatsPaused
			return
		}
		flight.resp = resp
		flight.err = qErr
	}()

	select {
	case <-flight.done:
		if flight.err != nil {
			return OverviewStatsResponse{}, flight.err
		}
		return cloneOverviewStatsResponse(flight.resp), nil
	case <-ctx.Done():
		return OverviewStatsResponse{}, ctx.Err()
	}
}

type bucketPlanSlot struct {
	startMin        int64
	endExclMin      int64
	label           string
	granularity     string // "hour" | "minute" | "mixed_day"
	needsMinuteSeg  bool
	minuteSegStart  int64
	minuteSegEnd    int64
	minuteCoveredOK bool
	covered         bool
}

type statsReadRange struct {
	granularity string
	startMin    int64
	endExclMin  int64
}

func (e *CallStatsEngine) queryOverviewStatsConsistent(ctx context.Context, parsed validatedOverviewRequest) (OverviewStatsResponse, error) {
	if e.testBeforeReadQuery != nil {
		if err := e.testBeforeReadQuery(ctx); err != nil {
			return OverviewStatsResponse{}, err
		}
	}
	var lastErr error
	for attempt := 0; attempt <= overviewReadConsistencyRetries; attempt++ {
		if err := ctx.Err(); err != nil {
			return OverviewStatsResponse{}, err
		}
		now := e.now()

		var (
			stBefore storage.CallStatsStateRow
			stAfter  storage.CallStatsStateRow
			found    bool
			rows     []storage.CallStatRow
			plan     overviewQueryPlan
		)

		txErr := e.store.DB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			err := tx.Where("id = ?", storage.CallStatsStateRowID).First(&stBefore).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				found = false
				return nil
			}
			if err != nil {
				return err
			}
			found = true

			plan = buildOverviewQueryPlan(parsed, stBefore, now)
			if stBefore.Status == storage.CallStatsStatusInvalidated || len(plan.readRanges) == 0 {
				stAfter = stBefore
				return nil
			}

			for _, rr := range plan.readRanges {
				if rr.endExclMin <= rr.startMin {
					continue
				}
				var segRows []storage.CallStatRow
				if err := tx.
					Where(
						"generation = ? AND granularity = ? AND bucket_start_min >= ? AND bucket_start_min < ?",
						stBefore.Generation, rr.granularity, rr.startMin, rr.endExclMin,
					).
					Find(&segRows).Error; err != nil {
					return err
				}
				rows = append(rows, segRows...)
			}

			if err := tx.Where("id = ?", storage.CallStatsStateRowID).First(&stAfter).Error; err != nil {
				return err
			}
			return nil
		}, &sql.TxOptions{ReadOnly: true})

		if txErr != nil {
			return OverviewStatsResponse{}, wrapCallStatsDBErr(e.store, "query overview stats", txErr)
		}

		if !found {
			emptyState := storage.CallStatsStateRow{
				ID:     storage.CallStatsStateRowID,
				Status: storage.CallStatsStatusInvalidated,
			}
			plan = buildOverviewQueryPlan(parsed, emptyState, now)
			return e.assembleOverviewResponse(parsed, emptyState, plan, nil, now), nil
		}

		// 校验读取前后代次与修订号一致，防止跨越删除/重建/批量推进拼接撕裂视图。
		if stBefore.Generation == stAfter.Generation && stBefore.Revision == stAfter.Revision {
			return e.assembleOverviewResponse(parsed, stBefore, plan, rows, now), nil
		}
		lastErr = ErrCallStatsBusy
	}
	if lastErr != nil {
		return OverviewStatsResponse{}, lastErr
	}
	return OverviewStatsResponse{}, ErrCallStatsBusy
}

type overviewQueryPlan struct {
	rangeMode             string // "24h" | "day" | "multi_day"
	granularity           string // "hour" | "day"
	fromMin               int64
	toExclMin             int64
	hasWatermark          bool
	watermarkMin          int64
	slots                 []bucketPlanSlot
	readRanges            []statsReadRange
	complete              bool
	minuteRetentionGap    bool
	watermarkLagBehindNow bool
}

func buildOverviewQueryPlan(parsed validatedOverviewRequest, st storage.CallStatsStateRow, now time.Time) overviewQueryPlan {
	nowFloorMin := floorDivInt64(now.UTC().UnixMilli(), 60_000)

	hasWatermark := false
	wmMin := nowFloorMin
	if st.Status != storage.CallStatsStatusInvalidated {
		if st.WatermarkMs > 0 {
			hasWatermark = true
			wmMin = floorDivInt64(st.WatermarkMs, 60_000)
		} else if st.Status == storage.CallStatsStatusReady && st.BackfillDone {
			hasWatermark = true
			wmMin = nowFloorMin
		}
	}

	stateHealthyForCoverage := hasWatermark && st.BackfillDone &&
		(st.Status == storage.CallStatsStatusReady || st.Status == storage.CallStatsStatusLagging)
	stateReady := hasWatermark && st.BackfillDone && st.Status == storage.CallStatsStatusReady

	switch parsed.mode {
	case OverviewRangeMode24h:
		toExclMin := nowFloorMin
		if hasWatermark {
			toExclMin = wmMin
		}
		fromMin := toExclMin - 1440
		rem := mod60(fromMin)

		plan := overviewQueryPlan{
			rangeMode:    OverviewRangeMode24h,
			granularity:  OverviewGranularityHour,
			fromMin:      fromMin,
			toExclMin:    toExclMin,
			hasWatermark: hasWatermark,
			watermarkMin: wmMin,
		}

		if rem == 0 {
			// 整点对齐：24 个整小时桶，只读 hour，分钟读取段为空（零重复）。
			plan.slots = make([]bucketPlanSlot, 24)
			for i := 0; i < 24; i++ {
				s := fromMin + int64(i)*60
				plan.slots[i] = bucketPlanSlot{
					startMin:    s,
					endExclMin:  s + 60,
					label:       formatMinLabelHHMM(s),
					granularity: storage.CallStatsGranularityHour,
					covered:     stateHealthyForCoverage,
				}
			}
			plan.readRanges = []statsReadRange{{
				granularity: storage.CallStatsGranularityHour,
				startMin:    fromMin,
				endExclMin:  toExclMin,
			}}
		} else {
			// 非整点滚动：首部不足一小时读 minute + 中间 23 个整点读 hour + 尾部不足一小时读 minute，精确 1440 分钟零重叠。
			firstFullHour := fromMin + (60 - rem)
			lastFullHour := toExclMin - rem

			headCoveredOK := stateHealthyForCoverage && st.MinuteRetentionMin <= fromMin
			if stateHealthyForCoverage && st.MinuteRetentionMin > fromMin {
				plan.minuteRetentionGap = true
			}
			tailCoveredOK := stateHealthyForCoverage && st.MinuteRetentionMin <= lastFullHour
			if stateHealthyForCoverage && st.MinuteRetentionMin > lastFullHour {
				plan.minuteRetentionGap = true
			}

			plan.slots = make([]bucketPlanSlot, 0, 25)
			plan.slots = append(plan.slots, bucketPlanSlot{
				startMin:        fromMin,
				endExclMin:      firstFullHour,
				label:           formatMinLabelHHMM(fromMin),
				granularity:     storage.CallStatsGranularityMinute,
				needsMinuteSeg:  true,
				minuteSegStart:  fromMin,
				minuteSegEnd:    firstFullHour,
				minuteCoveredOK: headCoveredOK,
				covered:         headCoveredOK,
			})
			for h := firstFullHour; h < lastFullHour; h += 60 {
				plan.slots = append(plan.slots, bucketPlanSlot{
					startMin:    h,
					endExclMin:  h + 60,
					label:       formatMinLabelHHMM(h),
					granularity: storage.CallStatsGranularityHour,
					covered:     stateHealthyForCoverage,
				})
			}
			plan.slots = append(plan.slots, bucketPlanSlot{
				startMin:        lastFullHour,
				endExclMin:      toExclMin,
				label:           formatMinLabelHHMM(lastFullHour),
				granularity:     storage.CallStatsGranularityMinute,
				needsMinuteSeg:  true,
				minuteSegStart:  lastFullHour,
				minuteSegEnd:    toExclMin,
				minuteCoveredOK: tailCoveredOK,
				covered:         tailCoveredOK,
			})

			// 读取分钟段时自动裁剪至 >= MinuteRetentionMin，避免读取已被标记过期的残余分钟桶。
			headReadStart := fromMin
			if st.MinuteRetentionMin > headReadStart {
				headReadStart = st.MinuteRetentionMin
			}
			if headReadStart < firstFullHour {
				plan.readRanges = append(plan.readRanges, statsReadRange{
					granularity: storage.CallStatsGranularityMinute,
					startMin:    headReadStart,
					endExclMin:  firstFullHour,
				})
			}
			if firstFullHour < lastFullHour {
				plan.readRanges = append(plan.readRanges, statsReadRange{
					granularity: storage.CallStatsGranularityHour,
					startMin:    firstFullHour,
					endExclMin:  lastFullHour,
				})
			}
			tailReadStart := lastFullHour
			if st.MinuteRetentionMin > tailReadStart {
				tailReadStart = st.MinuteRetentionMin
			}
			if tailReadStart < toExclMin {
				plan.readRanges = append(plan.readRanges, statsReadRange{
					granularity: storage.CallStatsGranularityMinute,
					startMin:    tailReadStart,
					endExclMin:  toExclMin,
				})
			}
		}

		plan.complete = stateReady && !plan.minuteRetentionGap
		return plan

	case OverviewRangeModeDay:
		// 单日：UTC+8 该日 00:00 → 次日 00:00 固定 24 小时轴；进行中的今日截断到统计截止点，未完小时只读完整分钟桶。
		dayStart := parsed.startDayMin
		dayEnd := parsed.endDayMin
		targetToExcl := dayEnd
		if nowFloorMin < targetToExcl {
			targetToExcl = nowFloorMin
		}
		if targetToExcl < dayStart {
			targetToExcl = dayStart
		}

		effToExcl := targetToExcl
		if hasWatermark {
			if wmMin < dayEnd {
				effToExcl = wmMin
			} else {
				effToExcl = dayEnd
			}
			if effToExcl < dayStart {
				effToExcl = dayStart
			}
		}

		plan := overviewQueryPlan{
			rangeMode:    OverviewRangeModeDay,
			granularity:  OverviewGranularityHour,
			fromMin:      dayStart,
			toExclMin:    effToExcl,
			hasWatermark: hasWatermark,
			watermarkMin: wmMin,
			slots:        make([]bucketPlanSlot, 24),
		}

		fullHoursEnd := floorToHourMin(effToExcl)
		if fullHoursEnd < dayStart {
			fullHoursEnd = dayStart
		}
		if fullHoursEnd > dayEnd {
			fullHoursEnd = dayEnd
		}

		for i := 0; i < 24; i++ {
			s := dayStart + int64(i)*60
			eMin := s + 60
			slot := bucketPlanSlot{
				startMin:   s,
				endExclMin: eMin,
				label:      formatMinLabelHHMM(s),
			}
			switch {
			case eMin <= fullHoursEnd:
				slot.granularity = storage.CallStatsGranularityHour
				slot.covered = stateHealthyForCoverage
			case s < effToExcl && effToExcl < eMin:
				slot.granularity = storage.CallStatsGranularityMinute
				slot.needsMinuteSeg = true
				slot.minuteSegStart = s
				slot.minuteSegEnd = effToExcl
				if stateHealthyForCoverage && st.MinuteRetentionMin <= s {
					slot.minuteCoveredOK = true
					slot.covered = true
				} else if stateHealthyForCoverage {
					plan.minuteRetentionGap = true
				}
			default:
				// 未来小时或水位尚未抵达的小时
				slot.granularity = storage.CallStatsGranularityHour
				slot.covered = false
			}
			plan.slots[i] = slot
		}

		if fullHoursEnd > dayStart {
			plan.readRanges = append(plan.readRanges, statsReadRange{
				granularity: storage.CallStatsGranularityHour,
				startMin:    dayStart,
				endExclMin:  fullHoursEnd,
			})
		}
		if effToExcl > fullHoursEnd && fullHoursEnd >= dayStart {
			minStart := fullHoursEnd
			if st.MinuteRetentionMin > minStart {
				minStart = st.MinuteRetentionMin
			}
			if minStart < effToExcl {
				plan.readRanges = append(plan.readRanges, statsReadRange{
					granularity: storage.CallStatsGranularityMinute,
					startMin:    minStart,
					endExclMin:  effToExcl,
				})
			}
		}

		if hasWatermark && effToExcl < targetToExcl {
			plan.watermarkLagBehindNow = true
		}
		plan.complete = stateReady && !plan.minuteRetentionGap && !plan.watermarkLagBehindNow
		return plan

	default:
		// 多日（2..365 天）：按 UTC+8 自然日聚合；整小时直接读 hour 桶，今日未完小时读截止前 minute 桶。
		rangeStart := parsed.startDayMin
		rangeEnd := parsed.endDayMin
		targetToExcl := rangeEnd
		if nowFloorMin < targetToExcl {
			targetToExcl = nowFloorMin
		}
		if targetToExcl < rangeStart {
			targetToExcl = rangeStart
		}

		effToExcl := targetToExcl
		if hasWatermark {
			if wmMin < rangeEnd {
				effToExcl = wmMin
			} else {
				effToExcl = rangeEnd
			}
			if effToExcl < rangeStart {
				effToExcl = rangeStart
			}
		}

		plan := overviewQueryPlan{
			rangeMode:    OverviewRangeModeMultiDay,
			granularity:  OverviewGranularityDay,
			fromMin:      rangeStart,
			toExclMin:    effToExcl,
			hasWatermark: hasWatermark,
			watermarkMin: wmMin,
			slots:        make([]bucketPlanSlot, parsed.dayCount),
		}

		fullHoursEnd := floorToHourMin(effToExcl)
		if fullHoursEnd < rangeStart {
			fullHoursEnd = rangeStart
		}
		if fullHoursEnd > rangeEnd {
			fullHoursEnd = rangeEnd
		}

		for d := 0; d < parsed.dayCount; d++ {
			s := rangeStart + int64(d)*1440
			eMin := s + 1440
			slot := bucketPlanSlot{
				startMin:    s,
				endExclMin:  eMin,
				label:       formatMinLabelDate(s),
				granularity: "mixed_day",
			}
			switch {
			case eMin <= effToExcl:
				slot.covered = stateHealthyForCoverage
			case s < effToExcl && effToExcl < eMin:
				if effToExcl > fullHoursEnd {
					slot.needsMinuteSeg = true
					slot.minuteSegStart = fullHoursEnd
					slot.minuteSegEnd = effToExcl
					if stateHealthyForCoverage && st.MinuteRetentionMin <= fullHoursEnd {
						slot.minuteCoveredOK = true
						slot.covered = true
					} else if stateHealthyForCoverage {
						plan.minuteRetentionGap = true
					}
				} else {
					slot.covered = stateHealthyForCoverage
				}
			default:
				slot.covered = false
			}
			plan.slots[d] = slot
		}

		if fullHoursEnd > rangeStart {
			plan.readRanges = append(plan.readRanges, statsReadRange{
				granularity: storage.CallStatsGranularityHour,
				startMin:    rangeStart,
				endExclMin:  fullHoursEnd,
			})
		}
		if effToExcl > fullHoursEnd && fullHoursEnd >= rangeStart {
			minStart := fullHoursEnd
			if st.MinuteRetentionMin > minStart {
				minStart = st.MinuteRetentionMin
			}
			if minStart < effToExcl {
				plan.readRanges = append(plan.readRanges, statsReadRange{
					granularity: storage.CallStatsGranularityMinute,
					startMin:    minStart,
					endExclMin:  effToExcl,
				})
			}
		}

		if hasWatermark && effToExcl < targetToExcl {
			plan.watermarkLagBehindNow = true
		}
		plan.complete = stateReady && !plan.minuteRetentionGap && !plan.watermarkLagBehindNow
		return plan
	}
}

type dimCounter struct {
	total         int64
	success       int64
	failed        int64
	limited       int64
	unknown       int64
	durationSumMs int64
	durationCount int64
}

func (c *dimCounter) addRow(r storage.CallStatRow) {
	c.total += r.TotalCount
	c.success += r.SuccessCount
	c.failed += r.FailedCount
	c.limited += r.LimitedCount
	c.unknown += r.UnknownCount
	c.durationSumMs += r.DurationSumMs
	c.durationCount += r.DurationCount
}

func (c *dimCounter) addCounter(other dimCounter) {
	c.total += other.total
	c.success += other.success
	c.failed += other.failed
	c.limited += other.limited
	c.unknown += other.unknown
	c.durationSumMs += other.durationSumMs
	c.durationCount += other.durationCount
}

type channelDimKey struct {
	present   bool
	channelID string
}

type modelDimKey struct {
	present bool
	model   string
}

func (e *CallStatsEngine) assembleOverviewResponse(
	parsed validatedOverviewRequest,
	st storage.CallStatsStateRow,
	plan overviewQueryPlan,
	rows []storage.CallStatRow,
	now time.Time,
) OverviewStatsResponse {
	slotCount := len(plan.slots)
	bucketCounters := make([]dimCounter, slotCount)
	bucketChannels := make([]map[channelDimKey]*dimCounter, slotCount)
	channelAgg := make(map[channelDimKey]*dimCounter)
	modelAgg := make(map[modelDimKey]*dimCounter)
	modelPoints := make(map[modelDimKey][]int64)

	var (
		totalCounter          dimCounter
		namedModelCalls       int64
		unnamedModelCalls     int64
		namedChannelCalls     int64
		unnamedChannelCalls   int64
	)

	for _, r := range rows {
		if r.TotalCount <= 0 {
			continue
		}
		idx := locateSlotIndex(plan.slots, r.BucketStartMin)
		if idx < 0 || idx >= slotCount {
			continue
		}

		totalCounter.addRow(r)
		if r.ModelPresent {
			namedModelCalls += r.TotalCount
		} else {
			unnamedModelCalls += r.TotalCount
		}
		if r.ChannelPresent {
			namedChannelCalls += r.TotalCount
		} else {
			unnamedChannelCalls += r.TotalCount
		}

		bucketCounters[idx].addRow(r)

		ck := channelDimKey{present: r.ChannelPresent, channelID: r.ChannelID}
		if !ck.present {
			ck.channelID = ""
		}
		if bucketChannels[idx] == nil {
			bucketChannels[idx] = make(map[channelDimKey]*dimCounter)
		}
		bc, ok := bucketChannels[idx][ck]
		if !ok {
			bc = &dimCounter{}
			bucketChannels[idx][ck] = bc
		}
		bc.addRow(r)

		ca, ok := channelAgg[ck]
		if !ok {
			ca = &dimCounter{}
			channelAgg[ck] = ca
		}
		ca.addRow(r)

		mk := modelDimKey{present: r.ModelPresent, model: r.Model}
		if !mk.present {
			mk.model = ""
		}
		ma, ok := modelAgg[mk]
		if !ok {
			ma = &dimCounter{}
			modelAgg[mk] = ma
		}
		ma.addRow(r)

		pts, ok := modelPoints[mk]
		if !ok {
			pts = make([]int64, slotCount)
			modelPoints[mk] = pts
		}
		pts[idx] += r.TotalCount
	}

	// 组装时间桶数组与实际已覆盖范围。
	buckets := make([]OverviewStatsBucket, slotCount)
	var (
		hasCoveredSlot     bool
		coveredFromMin     int64
		coveredToExclMin   int64
	)
	for i, slot := range plan.slots {
		c := bucketCounters[i]
		byCh := make([]OverviewStatsBucketChannel, 0, len(bucketChannels[i]))
		for ck, cc := range bucketChannels[i] {
			byCh = append(byCh, OverviewStatsBucketChannel{
				ChannelID:           ck.channelID,
				Present:             ck.present,
				Total:               cc.total,
				Success:             cc.success,
				Failed:              cc.failed,
				Limited:             cc.limited,
				Unknown:             cc.unknown,
				SuccessRate:         calcRatePercent(cc.success, cc.total),
				AvgDurationMs:       calcWeightedAvgMs(cc.durationSumMs, cc.durationCount),
				DurationSampleCount: cc.durationCount,
			})
		}
		sort.Slice(byCh, func(a, b int) bool {
			if byCh[a].Total != byCh[b].Total {
				return byCh[a].Total > byCh[b].Total
			}
			if byCh[a].ChannelID != byCh[b].ChannelID {
				return byCh[a].ChannelID < byCh[b].ChannelID
			}
			return byCh[a].Present && !byCh[b].Present
		})

		buckets[i] = OverviewStatsBucket{
			Start:               formatMinRFC3339(slot.startMin),
			EndExclusive:        formatMinRFC3339(slot.endExclMin),
			Label:               slot.label,
			Covered:             slot.covered,
			Total:               c.total,
			Success:             c.success,
			Failed:              c.failed,
			Limited:             c.limited,
			Unknown:             c.unknown,
			SuccessRate:         calcRatePercent(c.success, c.total),
			AvgDurationMs:       calcWeightedAvgMs(c.durationSumMs, c.durationCount),
			DurationSampleCount: c.durationCount,
			ByChannel:           byCh,
		}

		if slot.covered {
			slotCoveredEnd := slot.endExclMin
			if plan.hasWatermark && plan.watermarkMin < slotCoveredEnd {
				slotCoveredEnd = plan.watermarkMin
			}
			if !hasCoveredSlot {
				hasCoveredSlot = true
				coveredFromMin = slot.startMin
				coveredToExclMin = slotCoveredEnd
			} else if slotCoveredEnd > coveredToExclMin {
				coveredToExclMin = slotCoveredEnd
			}
		}
	}

	// 组装渠道排行（按 total DESC, channel_id ASC）。
	channelsOut := make([]OverviewStatsChannelItem, 0, len(channelAgg))
	for ck, cc := range channelAgg {
		channelsOut = append(channelsOut, OverviewStatsChannelItem{
			ChannelID:           ck.channelID,
			Present:             ck.present,
			Total:               cc.total,
			Success:             cc.success,
			Failed:              cc.failed,
			Limited:             cc.limited,
			Unknown:             cc.unknown,
			SuccessRate:         calcRatePercent(cc.success, cc.total),
			AvgDurationMs:       calcWeightedAvgMs(cc.durationSumMs, cc.durationCount),
			DurationSampleCount: cc.durationCount,
			SharePercent:        calcSharePercent(cc.total, totalCounter.total),
		})
	}
	sort.Slice(channelsOut, func(a, b int) bool {
		if channelsOut[a].Total != channelsOut[b].Total {
			return channelsOut[a].Total > channelsOut[b].Total
		}
		if channelsOut[a].ChannelID != channelsOut[b].ChannelID {
			return channelsOut[a].ChannelID < channelsOut[b].ChannelID
		}
		return channelsOut[a].Present && !channelsOut[b].Present
	})

	// 分离已标模型与未标模型：active_model_count 在截断前从 present==true 统计！
	type namedModelEntry struct {
		model   string
		counter dimCounter
		points  []int64
	}
	namedModels := make([]namedModelEntry, 0, len(modelAgg))
	var (
		hasUnnamedModel bool
		unnamedCounter  dimCounter
		unnamedPoints   []int64
	)
	for mk, mc := range modelAgg {
		if !mk.present {
			hasUnnamedModel = true
			unnamedCounter = *mc
			unnamedPoints = modelPoints[mk]
			continue
		}
		namedModels = append(namedModels, namedModelEntry{
			model:   mk.model,
			counter: *mc,
			points:  modelPoints[mk],
		})
	}
	activeModelCount := len(namedModels)

	sort.Slice(namedModels, func(a, b int) bool {
		if namedModels[a].counter.total != namedModels[b].counter.total {
			return namedModels[a].counter.total > namedModels[b].counter.total
		}
		return namedModels[a].model < namedModels[b].model
	})

	// 组装 models（Top 20 + __other__ + 未标模型单列）。
	modelsOut := make([]OverviewStatsModelItem, 0, minInt(len(namedModels), OverviewTopModelsLimit)+2)
	topModelsCount := minInt(len(namedModels), OverviewTopModelsLimit)
	for i := 0; i < topModelsCount; i++ {
		nm := namedModels[i]
		modelsOut = append(modelsOut, OverviewStatsModelItem{
			Model:               nm.model,
			Present:             true,
			IsOther:             false,
			Total:               nm.counter.total,
			Success:             nm.counter.success,
			Failed:              nm.counter.failed,
			Limited:             nm.counter.limited,
			Unknown:             nm.counter.unknown,
			SuccessRate:         calcRatePercent(nm.counter.success, nm.counter.total),
			AvgDurationMs:       calcWeightedAvgMs(nm.counter.durationSumMs, nm.counter.durationCount),
			DurationSampleCount: nm.counter.durationCount,
			SharePercent:        calcSharePercent(nm.counter.total, totalCounter.total),
		})
	}
	if len(namedModels) > OverviewTopModelsLimit {
		var otherCounter dimCounter
		for i := OverviewTopModelsLimit; i < len(namedModels); i++ {
			otherCounter.addCounter(namedModels[i].counter)
		}
		modelsOut = append(modelsOut, OverviewStatsModelItem{
			Model:               OverviewOtherModelKey,
			Present:             true,
			IsOther:             true,
			Total:               otherCounter.total,
			Success:             otherCounter.success,
			Failed:              otherCounter.failed,
			Limited:             otherCounter.limited,
			Unknown:             otherCounter.unknown,
			SuccessRate:         calcRatePercent(otherCounter.success, otherCounter.total),
			AvgDurationMs:       calcWeightedAvgMs(otherCounter.durationSumMs, otherCounter.durationCount),
			DurationSampleCount: otherCounter.durationCount,
			SharePercent:        calcSharePercent(otherCounter.total, totalCounter.total),
		})
	}
	if hasUnnamedModel {
		modelsOut = append(modelsOut, OverviewStatsModelItem{
			Model:               "",
			Present:             false,
			IsOther:             false,
			Total:               unnamedCounter.total,
			Success:             unnamedCounter.success,
			Failed:              unnamedCounter.failed,
			Limited:             unnamedCounter.limited,
			Unknown:             unnamedCounter.unknown,
			SuccessRate:         calcRatePercent(unnamedCounter.success, unnamedCounter.total),
			AvgDurationMs:       calcWeightedAvgMs(unnamedCounter.durationSumMs, unnamedCounter.durationCount),
			DurationSampleCount: unnamedCounter.durationCount,
			SharePercent:        calcSharePercent(unnamedCounter.total, totalCounter.total),
		})
	}

	// 组装 model_series（Top 8 + __other__ + 未标模型单列，每条 points 对齐 buckets 长度）。
	seriesOut := make([]OverviewStatsModelSeries, 0, minInt(len(namedModels), OverviewTopSeriesLimit)+2)
	topSeriesCount := minInt(len(namedModels), OverviewTopSeriesLimit)
	for i := 0; i < topSeriesCount; i++ {
		nm := namedModels[i]
		pts := make([]int64, slotCount)
		copy(pts, nm.points)
		seriesOut = append(seriesOut, OverviewStatsModelSeries{
			Model:   nm.model,
			Present: true,
			IsOther: false,
			Total:   nm.counter.total,
			Points:  pts,
		})
	}
	if len(namedModels) > OverviewTopSeriesLimit {
		otherPts := make([]int64, slotCount)
		var otherTotal int64
		for i := OverviewTopSeriesLimit; i < len(namedModels); i++ {
			otherTotal += namedModels[i].counter.total
			for j := 0; j < slotCount && j < len(namedModels[i].points); j++ {
				otherPts[j] += namedModels[i].points[j]
			}
		}
		seriesOut = append(seriesOut, OverviewStatsModelSeries{
			Model:   OverviewOtherModelKey,
			Present: true,
			IsOther: true,
			Total:   otherTotal,
			Points:  otherPts,
		})
	}
	if hasUnnamedModel {
		pts := make([]int64, slotCount)
		copy(pts, unnamedPoints)
		seriesOut = append(seriesOut, OverviewStatsModelSeries{
			Model:   "",
			Present: false,
			IsOther: false,
			Total:   unnamedCounter.total,
			Points:  pts,
		})
	}

	var dropped, uncertain int64
	if e != nil && e.logsDomain != nil {
		dropped, uncertain = e.logsDomain.StatsDiagnostics()
	}

	coverage := buildOverviewCoverage(st, plan, hasCoveredSlot, coveredFromMin, coveredToExclMin, dropped, uncertain)

	return OverviewStatsResponse{
		Scope:       OverviewStatsScopeDerived,
		RangeMode:   plan.rangeMode,
		Granularity: plan.granularity,
		Timezone:    OverviewStatsTimezone,
		From:        formatMinRFC3339(plan.fromMin),
		ToExclusive: formatMinRFC3339(plan.toExclMin),
		AsOf:        now.In(asiaShanghaiZone).Format(time.RFC3339),
		Coverage:    coverage,
		Totals: OverviewStatsTotals{
			Total:                    totalCounter.total,
			Success:                  totalCounter.success,
			Failed:                   totalCounter.failed,
			Limited:                  totalCounter.limited,
			Unknown:                  totalCounter.unknown,
			SuccessRate:              calcRatePercent(totalCounter.success, totalCounter.total),
			AvgDurationMs:            calcWeightedAvgMs(totalCounter.durationSumMs, totalCounter.durationCount),
			DurationSampleCount:      totalCounter.durationCount,
			ActiveModelCount:         activeModelCount,
			NamedModelCallsTotal:     namedModelCalls,
			UnnamedModelCallsTotal:   unnamedModelCalls,
			NamedChannelCallsTotal:   namedChannelCalls,
			UnnamedChannelCallsTotal: unnamedChannelCalls,
		},
		Buckets:     buckets,
		Channels:    channelsOut,
		Models:      modelsOut,
		ModelSeries: seriesOut,
	}
}

func buildOverviewCoverage(
	st storage.CallStatsStateRow,
	plan overviewQueryPlan,
	hasCoveredSlot bool,
	coveredFromMin int64,
	coveredToExclMin int64,
	dropped int64,
	uncertain int64,
) OverviewStatsCoverage {
	status := strings.TrimSpace(st.Status)
	if status == "" {
		status = storage.CallStatsStatusInvalidated
	}

	var progressPtr *float64
	if status != storage.CallStatsStatusInvalidated {
		var pct float64
		switch {
		case st.BackfillDone:
			pct = 100.0
		case st.BoundarySeqID > 0:
			raw := math.Round((float64(st.BackfillCursor)/float64(st.BoundarySeqID))*1000) / 10
			if raw >= 100.0 {
				raw = 99.9
			}
			if raw < 0 {
				raw = 0
			}
			pct = raw
		default:
			pct = 0.0
		}
		progressPtr = &pct
	}

	var watermarkPtr *string
	if plan.hasWatermark {
		s := formatMinRFC3339(plan.watermarkMin)
		watermarkPtr = &s
	}

	var coveredFromPtr, coveredToPtr *string
	if hasCoveredSlot {
		f := formatMinRFC3339(coveredFromMin)
		t := formatMinRFC3339(coveredToExclMin)
		coveredFromPtr = &f
		coveredToPtr = &t
	} else if plan.complete && plan.fromMin == plan.toExclMin {
		// 刚过午夜 00:00 尚无完整分钟且引擎就绪：零长区间也显式给出等值覆盖边界。
		f := formatMinRFC3339(plan.fromMin)
		t := formatMinRFC3339(plan.toExclMin)
		coveredFromPtr = &f
		coveredToPtr = &t
	}

	var notices []string
	switch status {
	case storage.CallStatsStatusInvalidated:
		notices = append(notices, "历史调用统计已失效，正在重建新代次聚合数据")
	case storage.CallStatsStatusBuilding:
		notices = append(notices, "历史调用统计回填中，当前仅展示已完成部分，结果尚未完整")
	case storage.CallStatsStatusLagging:
		notices = append(notices, "实时调用统计正在追赶最新日志，近期区间可能存在延迟")
	}
	if plan.minuteRetentionGap {
		notices = append(notices, "滚动窗口边界分钟桶超出保留范围，首尾不足一小时分段未完整覆盖")
	}
	if plan.watermarkLagBehindNow && status == storage.CallStatsStatusReady {
		notices = append(notices, "统计截止时间落后于当前分钟，已按最新已发布水位截断展示")
	}
	if dropped > 0 || uncertain > 0 {
		notices = append(notices, fmt.Sprintf("异步日志队列累计丢弃 %d 条、提交状态不明 %d 条，统计仅代表已落库调用日志", dropped, uncertain))
	}

	return OverviewStatsCoverage{
		Status:              status,
		Complete:            plan.complete,
		Generation:          st.Generation,
		BackfillDone:        st.BackfillDone,
		BackfillProgressPct: progressPtr,
		WatermarkAt:         watermarkPtr,
		CoveredFrom:         coveredFromPtr,
		CoveredToExclusive:  coveredToPtr,
		LogDroppedCount:     dropped,
		LogUncertainCount:   uncertain,
		Notice:              strings.Join(notices, "；"),
	}
}

func locateSlotIndex(slots []bucketPlanSlot, bucketStartMin int64) int {
	n := len(slots)
	if n == 0 {
		return -1
	}
	idx := sort.Search(n, func(i int) bool {
		return slots[i].endExclMin > bucketStartMin
	})
	if idx < n && bucketStartMin >= slots[idx].startMin && bucketStartMin < slots[idx].endExclMin {
		return idx
	}
	return -1
}

func mod60(v int64) int64 {
	r := v % 60
	if r < 0 {
		r += 60
	}
	return r
}

func floorToHourMin(m int64) int64 {
	return floorDivInt64(m, 60) * 60
}

func formatMinRFC3339(epochMin int64) string {
	return time.Unix(epochMin*60, 0).In(asiaShanghaiZone).Format(time.RFC3339)
}

func formatMinLabelHHMM(epochMin int64) string {
	return time.Unix(epochMin*60, 0).In(asiaShanghaiZone).Format("15:04")
}

func formatMinLabelDate(epochMin int64) string {
	return time.Unix(epochMin*60, 0).In(asiaShanghaiZone).Format("2006-01-02")
}

func calcRatePercent(numerator, denominator int64) *float64 {
	if denominator <= 0 {
		return nil
	}
	v := math.Round((float64(numerator)/float64(denominator))*1000) / 10
	return &v
}

func calcSharePercent(part, total int64) float64 {
	if total <= 0 {
		return 0
	}
	return math.Round((float64(part)/float64(total))*1000) / 10
}

func calcWeightedAvgMs(sumMs, count int64) *float64 {
	if count <= 0 {
		return nil
	}
	v := math.Round((float64(sumMs)/float64(count))*10) / 10
	return &v
}

func cloneFloat64Ptr(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneStringPtr(p *string) *string {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneOverviewStatsResponse(in OverviewStatsResponse) OverviewStatsResponse {
	out := in
	out.Coverage.BackfillProgressPct = cloneFloat64Ptr(in.Coverage.BackfillProgressPct)
	out.Coverage.WatermarkAt = cloneStringPtr(in.Coverage.WatermarkAt)
	out.Coverage.CoveredFrom = cloneStringPtr(in.Coverage.CoveredFrom)
	out.Coverage.CoveredToExclusive = cloneStringPtr(in.Coverage.CoveredToExclusive)
	out.Totals.SuccessRate = cloneFloat64Ptr(in.Totals.SuccessRate)
	out.Totals.AvgDurationMs = cloneFloat64Ptr(in.Totals.AvgDurationMs)

	out.Buckets = make([]OverviewStatsBucket, len(in.Buckets))
	for i, b := range in.Buckets {
		b.SuccessRate = cloneFloat64Ptr(b.SuccessRate)
		b.AvgDurationMs = cloneFloat64Ptr(b.AvgDurationMs)
		byCh := make([]OverviewStatsBucketChannel, len(b.ByChannel))
		for j, ch := range b.ByChannel {
			ch.SuccessRate = cloneFloat64Ptr(ch.SuccessRate)
			ch.AvgDurationMs = cloneFloat64Ptr(ch.AvgDurationMs)
			byCh[j] = ch
		}
		b.ByChannel = byCh
		out.Buckets[i] = b
	}

	out.Channels = make([]OverviewStatsChannelItem, len(in.Channels))
	for i, ch := range in.Channels {
		ch.SuccessRate = cloneFloat64Ptr(ch.SuccessRate)
		ch.AvgDurationMs = cloneFloat64Ptr(ch.AvgDurationMs)
		out.Channels[i] = ch
	}

	out.Models = make([]OverviewStatsModelItem, len(in.Models))
	for i, m := range in.Models {
		m.SuccessRate = cloneFloat64Ptr(m.SuccessRate)
		m.AvgDurationMs = cloneFloat64Ptr(m.AvgDurationMs)
		out.Models[i] = m
	}

	out.ModelSeries = make([]OverviewStatsModelSeries, len(in.ModelSeries))
	for i, s := range in.ModelSeries {
		pts := make([]int64, len(s.Points))
		copy(pts, s.Points)
		s.Points = pts
		out.ModelSeries[i] = s
	}

	return out
}
