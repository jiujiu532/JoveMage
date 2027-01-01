package observability

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"
)

const (
	// 受控线路固定枚举索引（严禁按模型名猜测线路，未完成权威选号归属一律计入 RouteUnassigned）。
	RouteUnassigned   = 0
	RouteChatGPTWeb   = 1
	RouteChatGPTCodex = 2
	RouteVivify       = 3
	RouteIgly         = 4
	RouteCount        = 5

	// 受控完成原因码（仅接受白名单枚举，绝不把任意 5xx 误标为超时）。
	ReasonCodeTimeout = "timeout"

	// 256 桶对数耗时直方图常量：桶 0 为精确 0ms，桶 1..254 为去重 ceil(2^(k/12)) 上界，桶 255 为溢出桶。
	HistogramBuckets        = 256
	HistogramOverflowBucket = 255

	// 有界时间桶容量与仪表盘快照默认窗口参数：
	// 全局 961 槽 = 900s 趋势 + 60s 滚动窗口 + 1 个当前未闭合秒；
	// 5 路（未分线 + 4 线路）各 61 槽 = 60s 滚动窗口 + 1 个当前未闭合秒。
	globalBucketSlots             = 961
	routeBucketSlots              = 61
	DefaultDashboardRangeSeconds  = 300
	ExtendedDashboardRangeSeconds = 900
	dashboardWindowSeconds        = 60
	dashboardSeriesStepSeconds    = 5
	clockJumpToleranceSeconds     = 5
	clockReanchorIntervalSeconds  = 60
)

// RouteMeta 描述一条受控线路的静态元数据。
type RouteMeta struct {
	Index     int
	Key       string
	ChannelID string
	LineID    string
	Label     string
}

var routeMetas = [RouteCount]RouteMeta{
	RouteUnassigned: {
		Index:     RouteUnassigned,
		Key:       "unassigned",
		ChannelID: "",
		LineID:    "",
		Label:     "未分线",
	},
	RouteChatGPTWeb: {
		Index:     RouteChatGPTWeb,
		Key:       "chatgpt:web",
		ChannelID: "chatgpt",
		LineID:    "web",
		Label:     "ChatGPT · Web",
	},
	RouteChatGPTCodex: {
		Index:     RouteChatGPTCodex,
		Key:       "chatgpt:codex",
		ChannelID: "chatgpt",
		LineID:    "codex",
		Label:     "ChatGPT · Codex",
	},
	RouteVivify: {
		Index:     RouteVivify,
		Key:       "vivify:vivify",
		ChannelID: "vivify",
		LineID:    "vivify",
		Label:     "Vivify",
	},
	RouteIgly: {
		Index:     RouteIgly,
		Key:       "igly:igly",
		ChannelID: "igly",
		LineID:    "igly",
		Label:     "igly",
	},
}

// RouteMetaByIndex 返回指定枚举索引对应的受控线路元数据，越界时回落至未分线。
func RouteMetaByIndex(idx int) RouteMeta {
	if idx < 0 || idx >= RouteCount {
		return routeMetas[RouteUnassigned]
	}
	return routeMetas[idx]
}

// ResolveRouteIndex 仅识别四条权威渠道+线路组合（大小写不敏感 trim），其余一律落入 RouteUnassigned。
func ResolveRouteIndex(channelID, lineID string) int {
	ch := strings.ToLower(strings.TrimSpace(channelID))
	ln := strings.ToLower(strings.TrimSpace(lineID))
	switch ch {
	case "chatgpt":
		switch ln {
		case "web":
			return RouteChatGPTWeb
		case "codex":
			return RouteChatGPTCodex
		}
	case "vivify":
		if ln == "vivify" {
			return RouteVivify
		}
	case "igly":
		if ln == "igly" {
			return RouteIgly
		}
	}
	return RouteUnassigned
}

// NormalizeLineID 按权威渠道+线路组合归一化 line_id；不匹配四条规范线路时返回空串。
func NormalizeLineID(channelID, lineID string) string {
	return routeMetas[ResolveRouteIndex(channelID, lineID)].LineID
}

// NormalizeReasonCode 仅接受受控原因码（当前仅 "timeout"），其余一律返回空串。
func NormalizeReasonCode(code string) string {
	if strings.ToLower(strings.TrimSpace(code)) == ReasonCodeTimeout {
		return ReasonCodeTimeout
	}
	return ""
}

// histUpperBounds 为离线预计算的 255 个非负整毫秒上界：
// 索引 0 为精确 0ms，索引 1..254 为 k>=0 递增去重的 ceil(2^(k/12))，最大上界 14,946,801ms。
// 索引 255（HistogramOverflowBucket）为溢出桶，下界为 histUpperBounds[254]+1。
var histUpperBounds = [HistogramOverflowBucket]int64{
	0, 1, 2, 3, 4, 5, 6, 7, 8, 9,
	10, 11, 12, 13, 14, 15, 16, 17, 18, 20,
	21, 22, 23, 24, 26, 27, 29, 31, 32, 34,
	36, 39, 41, 43, 46, 48, 51, 54, 58, 61,
	64, 68, 72, 77, 81, 86, 91, 96, 102, 108,
	115, 121, 128, 136, 144, 153, 162, 171, 182, 192,
	204, 216, 229, 242, 256, 272, 288, 305, 323, 342,
	363, 384, 407, 431, 457, 484, 512, 543, 575, 609,
	646, 684, 725, 768, 813, 862, 913, 967, 1024, 1085,
	1150, 1218, 1291, 1367, 1449, 1535, 1626, 1723, 1825, 1934,
	2048, 2170, 2299, 2436, 2581, 2734, 2897, 3069, 3251, 3445,
	3650, 3867, 4096, 4340, 4598, 4871, 5161, 5468, 5793, 6138,
	6502, 6889, 7299, 7733, 8192, 8680, 9196, 9742, 10322, 10936,
	11586, 12275, 13004, 13778, 14597, 15465, 16384, 17359, 18391, 19484,
	20643, 21871, 23171, 24549, 26008, 27555, 29193, 30929, 32768, 34717,
	36781, 38968, 41286, 43741, 46341, 49097, 52016, 55109, 58386, 61858,
	65536, 69433, 73562, 77936, 82571, 87481, 92682, 98194, 104032, 110218,
	116772, 123716, 131072, 138866, 147124, 155872, 165141, 174961, 185364, 196387,
	208064, 220436, 233544, 247431, 262144, 277732, 294247, 311744, 330281, 349921,
	370728, 392773, 416128, 440872, 467088, 494862, 524288, 555464, 588494, 623488,
	660562, 699841, 741456, 785545, 832256, 881744, 934176, 989724, 1048576, 1110928,
	1176987, 1246975, 1321123, 1399682, 1482911, 1571089, 1664511, 1763488, 1868351, 1979448,
	2097152, 2221856, 2353974, 2493949, 2642246, 2799363, 2965821, 3142178, 3329022, 3526976,
	3736701, 3958896, 4194304, 4443711, 4707948, 4987897, 5284492, 5598725, 5931642, 6284356,
	6658043, 7053951, 7473401, 7917792, 8388608, 8887421, 9415895, 9975793, 10568984, 11197449,
	11863284, 12568711, 13316086, 14107901, 14946801,
}

// HistogramOverflowLowerBound 返回溢出桶（桶 255）的最小下界毫秒值。
func HistogramOverflowLowerBound() int64 {
	return histUpperBounds[HistogramOverflowBucket-1] + 1
}

// histBucketIndex 使用 O(log 256) 二分查找把非负整毫秒耗时映射到 0..255 桶索引。
func histBucketIndex(ms int64) int {
	if ms <= 0 {
		return 0
	}
	if ms > histUpperBounds[HistogramOverflowBucket-1] {
		return HistogramOverflowBucket
	}
	lo, hi := 1, HistogramOverflowBucket-1
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		if histUpperBounds[mid] < ms {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return lo
}

// Histogram256 是定长 256 桶对数耗时直方图（带 uint32 饱和保护，绝不回绕）。
type Histogram256 struct {
	counts   [HistogramBuckets]uint32
	degraded bool
}

// Add 将单个非负整毫秒样本计入对应直方图桶；负值直接忽略，单桶达到 MaxUint32 时饱和置 degraded。
func (h *Histogram256) Add(ms int64) {
	if h == nil || ms < 0 {
		return
	}
	idx := histBucketIndex(ms)
	if h.counts[idx] == math.MaxUint32 {
		h.degraded = true
		return
	}
	h.counts[idx]++
}

// Merge 将另一份直方图的各桶计数累加到当前直方图（带饱和保护）。
func (h *Histogram256) Merge(other *Histogram256) {
	if h == nil || other == nil {
		return
	}
	if other.degraded {
		h.degraded = true
	}
	for i := range h.counts {
		add := other.counts[i]
		if add == 0 {
			continue
		}
		if math.MaxUint32-h.counts[i] < add {
			h.counts[i] = math.MaxUint32
			h.degraded = true
		} else {
			h.counts[i] += add
		}
	}
}

// Sub 从当前直方图逐桶减去另一份直方图（用于滑动窗口出窗）；若遇下溢保护置零并标记 degraded。
func (h *Histogram256) Sub(other *Histogram256) {
	if h == nil || other == nil {
		return
	}
	if other.degraded {
		h.degraded = true
	}
	for i := range h.counts {
		sub := other.counts[i]
		if sub == 0 {
			continue
		}
		if h.counts[i] >= sub {
			h.counts[i] -= sub
		} else {
			h.counts[i] = 0
			h.degraded = true
		}
	}
}

// Count 返回直方图当前累计样本总数。
func (h *Histogram256) Count() uint64 {
	if h == nil {
		return 0
	}
	var total uint64
	for _, c := range h.counts {
		total += uint64(c)
	}
	return total
}

// Degraded 返回直方图是否触发过饱和或下溢降级。
func (h *Histogram256) Degraded() bool {
	if h == nil {
		return false
	}
	return h.degraded
}

// P95 按整数精确 ceil(0.95*n) = (95*n+99)/100 计算近似 P95 桶区间。
// 正常桶返回 (upperBound[b], prevUpperBound+1, false, degraded, true)；
// 桶 0 返回 (0, 0, false, degraded, true)；
// 溢出桶返回 (upperBound[254]+1, upperBound[254]+1, true, degraded, true)；无样本时 ok=false。
func (h *Histogram256) P95() (p95Ms int64, lowerMs int64, overflow bool, degraded bool, ok bool) {
	if h == nil {
		return 0, 0, false, false, false
	}
	total := h.Count()
	if total == 0 {
		return 0, 0, false, h.degraded, false
	}
	target := (95*total + 99) / 100
	var cum uint64
	for b := 0; b < HistogramBuckets; b++ {
		c := uint64(h.counts[b])
		if c == 0 {
			continue
		}
		cum += c
		if cum >= target {
			switch b {
			case 0:
				return 0, 0, false, h.degraded, true
			case HistogramOverflowBucket:
				lower := HistogramOverflowLowerBound()
				return lower, lower, true, h.degraded, true
			default:
				return histUpperBounds[b], histUpperBounds[b-1] + 1, false, h.degraded, true
			}
		}
	}
	return 0, 0, false, h.degraded, false
}

// globalSecBucket 保存单个 UTC 秒的全局有界聚合指标。
type globalSecBucket struct {
	sec           int64
	starts        int64
	completed     int64
	success       int64
	rateLimited   int64
	failed        int64
	unknown       int64
	timeout       int64
	activeDelta   int64
	durationSumMs int64
	durationCount int64
	slowCount     int64
	verySlowCount int64
	hist          Histogram256
	valid         bool
}

// routeSecBucket 保存单条受控线路（或未分线）在单个 UTC 秒的有界聚合指标。
type routeSecBucket struct {
	sec           int64
	starts        int64
	assigned      int64
	completed     int64
	success       int64
	rateLimited   int64
	failed        int64
	unknown       int64
	timeout       int64
	activeDelta   int64
	durationSumMs int64
	durationCount int64
	slowCount     int64
	verySlowCount int64
	hist          Histogram256
	valid         bool
}

// monitorMetrics 是固定容量的常驻聚合存储（1,266 槽，静态体积约 1.37 MiB，远低于 4 MiB 预算）。
type monitorMetrics struct {
	lastCheckWallSec int64
	lastCheckMono    time.Time
	originWallSec    int64
	lastSeenSec      int64
	clockReset       bool
	hasWrites        bool
	global           [globalBucketSlots]globalSecBucket
	routes           [RouteCount][routeBucketSlots]routeSecBucket
}

func newMonitorMetrics(now time.Time) *monitorMetrics {
	m := &monitorMetrics{}
	m.resetLocked(now)
	return m
}

func (m *monitorMetrics) resetLocked(now time.Time) {
	nowSec := now.UTC().Unix()
	m.lastCheckWallSec = nowSec
	m.lastCheckMono = now
	m.originWallSec = nowSec
	m.lastSeenSec = nowSec
	m.clockReset = false
	m.hasWrites = false
	clear(m.global[:])
	for i := range m.routes {
		clear(m.routes[i][:])
	}
}

func (m *monitorMetrics) clearBucketsForClockJumpLocked(now time.Time) {
	nowSec := now.UTC().Unix()
	clear(m.global[:])
	for i := range m.routes {
		clear(m.routes[i][:])
	}
	m.clockReset = true
	m.originWallSec = nowSec
	m.lastCheckWallSec = nowSec
	m.lastCheckMono = now
	m.lastSeenSec = nowSec
}

// checkClockLocked 采用增量检查点检测真实时钟跳变或假时钟回拨：
// 1. 若秒号倒退（nowSec < m.lastSeenSec）或真实时钟下 |deltaWall - deltaMono| > 5s，则触发清桶；
// 2. 未跳变且单调时钟相对检查点推进 >= 60s 时平滑重锚 (lastCheckWallSec, lastCheckMono)，
//    防止长跑晶振频差累积误清桶；
// 3. 触发清桶仅重置时间桶与覆盖起点，绝不破坏真实在途计数。
func (m *monitorMetrics) checkClockLocked(now time.Time, fakeClock bool) {
	nowSec := now.UTC().Unix()
	jumped := nowSec < m.lastSeenSec
	var deltaMono int64
	if !fakeClock && !jumped {
		deltaWall := nowSec - m.lastCheckWallSec
		deltaMono = int64(now.Sub(m.lastCheckMono).Seconds())
		diff := deltaWall - deltaMono
		if diff > clockJumpToleranceSeconds || diff < -clockJumpToleranceSeconds {
			jumped = true
		}
	}
	if jumped {
		m.clearBucketsForClockJumpLocked(now)
		return
	}
	if nowSec > m.lastSeenSec {
		m.lastSeenSec = nowSec
	}
	if !fakeClock && deltaMono >= clockReanchorIntervalSeconds {
		m.lastCheckWallSec = nowSec
		m.lastCheckMono = now
	}
}

func slotIndex(sec, size int64) int {
	idx := sec % size
	if idx < 0 {
		idx += size
	}
	return int(idx)
}

func (m *monitorMetrics) globalBucket(sec int64) *globalSecBucket {
	slot := &m.global[slotIndex(sec, globalBucketSlots)]
	if !slot.valid || slot.sec != sec {
		*slot = globalSecBucket{sec: sec, valid: true}
	}
	return slot
}

func (m *monitorMetrics) routeBucket(routeIdx int, sec int64) *routeSecBucket {
	if routeIdx < 0 || routeIdx >= RouteCount {
		routeIdx = RouteUnassigned
	}
	slot := &m.routes[routeIdx][slotIndex(sec, routeBucketSlots)]
	if !slot.valid || slot.sec != sec {
		*slot = routeSecBucket{sec: sec, valid: true}
	}
	return slot
}

func (m *monitorMetrics) recordCompletionLocked(sec int64, routeIdx int, status int, reasonCode string, durationMs *int64, updateActiveDelta bool) {
	gb := m.globalBucket(sec)
	rb := m.routeBucket(routeIdx, sec)
	if updateActiveDelta {
		gb.activeDelta--
		rb.activeDelta--
	}
	recordGlobalCompletionOnly(gb, status, reasonCode, durationMs)
	recordRouteCompletionOnly(rb, status, reasonCode, durationMs)
	m.hasWrites = true
}

func recordGlobalCompletionOnly(gb *globalSecBucket, status int, reasonCode string, durationMs *int64) {
	gb.completed++
	switch {
	case status >= 200 && status < 300:
		gb.success++
	case status == http.StatusTooManyRequests:
		gb.rateLimited++
	case status >= 400:
		gb.failed++
	default:
		gb.unknown++
	}
	if NormalizeReasonCode(reasonCode) == ReasonCodeTimeout {
		gb.timeout++
	}
	if durationMs != nil && *durationMs >= 0 {
		d := *durationMs
		gb.durationSumMs += d
		gb.durationCount++
		if d >= DefaultSlowDurationThresholdMs {
			gb.slowCount++
		}
		if d >= DefaultVerySlowDurationThresholdMs {
			gb.verySlowCount++
		}
		gb.hist.Add(d)
	}
}

func recordRouteCompletionOnly(rb *routeSecBucket, status int, reasonCode string, durationMs *int64) {
	rb.completed++
	switch {
	case status >= 200 && status < 300:
		rb.success++
	case status == http.StatusTooManyRequests:
		rb.rateLimited++
	case status >= 400:
		rb.failed++
	default:
		rb.unknown++
	}
	if NormalizeReasonCode(reasonCode) == ReasonCodeTimeout {
		rb.timeout++
	}
	if durationMs != nil && *durationMs >= 0 {
		d := *durationMs
		rb.durationSumMs += d
		rb.durationCount++
		if d >= DefaultSlowDurationThresholdMs {
			rb.slowCount++
		}
		if d >= DefaultVerySlowDurationThresholdMs {
			rb.verySlowCount++
		}
		rb.hist.Add(d)
	}
}

func newEpochPrefix() string {
	var buf [6]byte
	if _, err := rand.Read(buf[:]); err == nil {
		return hex.EncodeToString(buf[:])
	}
	var fallback [6]byte
	ns := uint64(time.Now().UnixNano())
	for i := 0; i < len(fallback); i++ {
		fallback[i] = byte(ns >> (8 * i))
	}
	return hex.EncodeToString(fallback[:])
}

// DashboardTotals 描述全局最近 60 秒闭合窗口的汇总与当前实时并发。
type DashboardTotals struct {
	Active              int64    `json:"active"`
	Starts              int64    `json:"starts"`
	RPM                 *int64   `json:"rpm"`
	RPS                 *float64 `json:"rps"`
	Completed           int64    `json:"completed"`
	Success             int64    `json:"success"`
	Failed              int64    `json:"failed"`
	RateLimited         int64    `json:"rate_limited"`
	Unknown             int64    `json:"unknown"`
	Exceptions          int64    `json:"exceptions"`
	Timeout             int64    `json:"timeout"`
	SuccessRate         *float64 `json:"success_rate"`
	DurationSampleCount int64    `json:"duration_sample_count"`
	AvgDurationMs       *float64 `json:"avg_duration_ms"`
	P95DurationMs       *int64   `json:"p95_duration_ms"`
	P95LowerMs          *int64   `json:"p95_lower_ms"`
	P95Approximate      bool     `json:"p95_approximate"`
	P95Overflow         bool     `json:"p95_overflow"`
	HistogramDegraded   bool     `json:"histogram_degraded"`
	SlowCount           int64    `json:"slow_count"`
	VerySlowCount       int64    `json:"very_slow_count"`
}

// DashboardLineMetrics 描述单条受控线路或未分线在最近 60 秒闭合窗口的统计与当前实时并发。
type DashboardLineMetrics struct {
	Key                 string   `json:"key"`
	ChannelID           string   `json:"channel_id"`
	LineID              string   `json:"line_id"`
	Label               string   `json:"label"`
	Active              int64    `json:"active"`
	ActiveShare         *float64 `json:"active_share"`
	Assigned            int64    `json:"assigned"`
	AssignedRPM         *int64   `json:"assigned_rpm"`
	Completed           int64    `json:"completed"`
	Success             int64    `json:"success"`
	Failed              int64    `json:"failed"`
	RateLimited         int64    `json:"rate_limited"`
	Unknown             int64    `json:"unknown"`
	Exceptions          int64    `json:"exceptions"`
	Timeout             int64    `json:"timeout"`
	SuccessRate         *float64 `json:"success_rate"`
	DurationSampleCount int64    `json:"duration_sample_count"`
	AvgDurationMs       *float64 `json:"avg_duration_ms"`
	P95DurationMs       *int64   `json:"p95_duration_ms"`
	P95LowerMs          *int64   `json:"p95_lower_ms"`
	P95Approximate      bool     `json:"p95_approximate"`
	P95Overflow         bool     `json:"p95_overflow"`
	HistogramDegraded   bool     `json:"histogram_degraded"`
	SlowCount           int64    `json:"slow_count"`
	VerySlowCount       int64    `json:"very_slow_count"`
}

// DashboardSeriesPoint 描述趋势图上单个 5 秒边界点（含边界并发、滚动 60s 吞吐/P95 与近 5s 异常计数）。
type DashboardSeriesPoint struct {
	TimestampSec      int64  `json:"timestamp_sec"`
	At                string `json:"at"`
	Covered           bool   `json:"covered"`
	Active            *int64 `json:"active"`
	RPM               *int64 `json:"rpm"`
	P95DurationMs     *int64 `json:"p95_duration_ms"`
	P95LowerMs        *int64 `json:"p95_lower_ms"`
	P95Overflow       bool   `json:"p95_overflow"`
	HistogramDegraded bool   `json:"histogram_degraded"`
	Failed5s          int64  `json:"failed_5s"`
	RateLimited5s     int64  `json:"rate_limited_5s"`
}

// DashboardDetailScope 披露当前进程内明细环与阶段事件环的有界保留范围与截断状态。
type DashboardDetailScope struct {
	ActiveRetained    int  `json:"active_retained"`
	ActiveTotal       int  `json:"active_total"`
	ActiveCapacity    int  `json:"active_capacity"`
	ActiveTruncated   bool `json:"active_truncated"`
	CompletedRetained int  `json:"completed_retained"`
	CompletedCapacity int  `json:"completed_capacity"`
	EventsRetained    int  `json:"events_retained"`
	EventsCapacity    int  `json:"events_capacity"`
}

// RealtimeDashboardSnapshot 是锁外计算完成的实时监控仪表盘快照（含不透明代号与覆盖秒数）。
type RealtimeDashboardSnapshot struct {
	Epoch           string                 `json:"epoch"`
	AsOf            string                 `json:"as_of"`
	AsOfUnix        int64                  `json:"as_of_unix"`
	WindowSeconds   int                    `json:"window_seconds"`
	RangeSeconds    int                    `json:"range_seconds"`
	CoverageSeconds int                    `json:"coverage_seconds"`
	Complete        bool                   `json:"complete"`
	ClockReset      bool                   `json:"clock_reset"`
	Totals          DashboardTotals        `json:"totals"`
	Lines           []DashboardLineMetrics `json:"lines"`
	Unassigned      DashboardLineMetrics   `json:"unassigned"`
	Series          []DashboardSeriesPoint `json:"series"`
	DetailScope     DashboardDetailScope   `json:"detail_scope"`
}

// StageSpan 描述单次调用按真实发射顺序配对后的受控阶段区间耗时。
type StageSpan struct {
	Stage          string `json:"stage"`
	Status         string `json:"status"`
	LineID         string `json:"line_id,omitempty"`
	StartedAt      string `json:"started_at,omitempty"`
	EndedAt        string `json:"ended_at,omitempty"`
	StartElapsedMs *int64 `json:"start_elapsed_ms,omitempty"`
	EndElapsedMs   *int64 `json:"end_elapsed_ms,omitempty"`
	DurationMs     *int64 `json:"duration_ms,omitempty"`
	InProgress     bool   `json:"in_progress,omitempty"`
	Incomplete     bool   `json:"incomplete,omitempty"`
}

// dashboardRawCopy 承载锁内一次性复制出的有界原始槽与元数据，所有聚合运算均在锁外完成。
type dashboardRawCopy struct {
	epoch         string
	now           time.Time
	nowSec        int64
	originWallSec int64
	clockReset    bool
	rangeSeconds  int
	activeTotal   int
	activeByRoute [RouteCount]int
	detailScope   DashboardDetailScope
	globalSlots   []globalSecBucket
	routeSlots    [RouteCount][]routeSecBucket
}

func normalizeDashboardRangeSeconds(rangeSeconds int) int {
	if rangeSeconds == ExtendedDashboardRangeSeconds {
		return ExtendedDashboardRangeSeconds
	}
	return DefaultDashboardRangeSeconds
}

func emptyDashboardSnapshot(rangeSeconds int) RealtimeDashboardSnapshot {
	rSec := normalizeDashboardRangeSeconds(rangeSeconds)
	lines := make([]DashboardLineMetrics, RouteCount-1)
	for i := 1; i < RouteCount; i++ {
		meta := routeMetas[i]
		lines[i-1] = DashboardLineMetrics{
			Key:       meta.Key,
			ChannelID: meta.ChannelID,
			LineID:    meta.LineID,
			Label:     meta.Label,
		}
	}
	unassignedMeta := routeMetas[RouteUnassigned]
	return RealtimeDashboardSnapshot{
		WindowSeconds: dashboardWindowSeconds,
		RangeSeconds:  rSec,
		Lines:         lines,
		Unassigned: DashboardLineMetrics{
			Key:       unassignedMeta.Key,
			ChannelID: unassignedMeta.ChannelID,
			LineID:    unassignedMeta.LineID,
			Label:     unassignedMeta.Label,
		},
		Series: []DashboardSeriesPoint{},
		DetailScope: DashboardDetailScope{
			ActiveCapacity:    DefaultCallActiveCapacity,
			CompletedCapacity: DefaultCallCompletedCapacity,
			EventsCapacity:    DefaultStageEventCapacity,
		},
	}
}

func (r *CallRecorder) epochStringLocked() string {
	return fmt.Sprintf("%s-%d", r.epochPrefix, r.epoch)
}

// EpochString 返回当前进程内不透明代号（启动随机前缀 + Reset 递增代次）。
func (r *CallRecorder) EpochString() string {
	if r == nil {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ensureInitLocked(r.nowLocked())
	return r.epochStringLocked()
}

// SnapshotDashboard 在锁内仅复制所需范围时间槽与在途计数，锁外完成 60s 滚动窗口与 5s 步长趋势计算。
func (r *CallRecorder) SnapshotDashboard(rangeSeconds int) RealtimeDashboardSnapshot {
	rSec := normalizeDashboardRangeSeconds(rangeSeconds)
	if r == nil {
		return emptyDashboardSnapshot(rSec)
	}
	raw := allocDashboardRawCopy(rSec)

	r.mu.Lock()
	r.copyDashboardRawLocked(&raw)
	r.mu.Unlock()

	return buildDashboardSnapshot(&raw)
}

// SnapshotRealtimeWithDashboard 在单次持锁内同时抓取明细快照与仪表盘有界时间槽，保证两者代次与并发严格对齐。
func (r *CallRecorder) SnapshotRealtimeWithDashboard(rangeSeconds int) (RealtimeSnapshot, RealtimeDashboardSnapshot) {
	rSec := normalizeDashboardRangeSeconds(rangeSeconds)
	if r == nil {
		return RealtimeSnapshot{
			ActiveCapacity:    DefaultCallActiveCapacity,
			CompletedCapacity: DefaultCallCompletedCapacity,
			EventsCapacity:    DefaultStageEventCapacity,
		}, emptyDashboardSnapshot(rSec)
	}
	raw := allocDashboardRawCopy(rSec)

	r.mu.Lock()
	r.copyDashboardRawLocked(&raw)
	rtSnap := r.snapshotRealtimeAtLocked(raw.now)
	r.mu.Unlock()

	return rtSnap, buildDashboardSnapshot(&raw)
}

func allocDashboardRawCopy(rangeSeconds int) dashboardRawCopy {
	raw := dashboardRawCopy{
		rangeSeconds: rangeSeconds,
		globalSlots:  make([]globalSecBucket, rangeSeconds+dashboardWindowSeconds+1),
	}
	for idx := 0; idx < RouteCount; idx++ {
		raw.routeSlots[idx] = make([]routeSecBucket, dashboardWindowSeconds)
	}
	return raw
}

func (r *CallRecorder) copyDashboardRawLocked(dst *dashboardRawCopy) {
	now := r.nowLocked()
	r.ensureInitLocked(now)
	r.metrics.checkClockLocked(now, r.nowFn != nil)

	nowSec := now.UTC().Unix()
	origin := r.metrics.originWallSec
	baseSec := nowSec - int64(dst.rangeSeconds) - dashboardWindowSeconds

	dst.epoch = r.epochStringLocked()
	dst.now = now
	dst.nowSec = nowSec
	dst.originWallSec = origin
	dst.clockReset = r.metrics.clockReset
	dst.activeTotal = r.activeTotal
	dst.activeByRoute = r.activeByRoute
	dst.detailScope = DashboardDetailScope{
		ActiveRetained:    len(r.activeOrder),
		ActiveTotal:       r.activeTotal,
		ActiveCapacity:    r.activeCap(),
		ActiveTruncated:   r.activeTotal > len(r.activeOrder),
		CompletedRetained: r.completedCount,
		CompletedCapacity: r.completedCap(),
		EventsRetained:    r.eventsCount,
		EventsCapacity:    r.eventsCap(),
	}

	// 按需复制 [T - rangeSeconds - 60, T] 范围的全局槽；无效/过期/早于 origin 槽保持零值跳过复制。
	for i := range dst.globalSlots {
		s := baseSec + int64(i)
		if s < origin {
			continue
		}
		src := &r.metrics.global[slotIndex(s, globalBucketSlots)]
		if !src.valid || src.sec != s {
			continue
		}
		if src.durationCount == 0 {
			copyGlobalScalar(&dst.globalSlots[i], src)
		} else {
			dst.globalSlots[i] = *src
		}
	}

	// 5 路仅需最近 60 个已闭合秒 [T-60, T)。
	routeBaseSec := nowSec - dashboardWindowSeconds
	for routeIdx := 0; routeIdx < RouteCount; routeIdx++ {
		dstRoute := dst.routeSlots[routeIdx]
		srcRoute := &r.metrics.routes[routeIdx]
		for i := 0; i < dashboardWindowSeconds; i++ {
			s := routeBaseSec + int64(i)
			if s < origin {
				continue
			}
			src := &srcRoute[slotIndex(s, routeBucketSlots)]
			if !src.valid || src.sec != s {
				continue
			}
			if src.durationCount == 0 {
				copyRouteScalar(&dstRoute[i], src)
			} else {
				dstRoute[i] = *src
			}
		}
	}
}

func copyGlobalScalar(dst, src *globalSecBucket) {
	dst.sec = src.sec
	dst.starts = src.starts
	dst.completed = src.completed
	dst.success = src.success
	dst.rateLimited = src.rateLimited
	dst.failed = src.failed
	dst.unknown = src.unknown
	dst.timeout = src.timeout
	dst.activeDelta = src.activeDelta
	dst.durationSumMs = src.durationSumMs
	dst.durationCount = src.durationCount
	dst.slowCount = src.slowCount
	dst.verySlowCount = src.verySlowCount
	dst.valid = src.valid
}

func copyRouteScalar(dst, src *routeSecBucket) {
	dst.sec = src.sec
	dst.starts = src.starts
	dst.assigned = src.assigned
	dst.completed = src.completed
	dst.success = src.success
	dst.rateLimited = src.rateLimited
	dst.failed = src.failed
	dst.unknown = src.unknown
	dst.timeout = src.timeout
	dst.activeDelta = src.activeDelta
	dst.durationSumMs = src.durationSumMs
	dst.durationCount = src.durationCount
	dst.slowCount = src.slowCount
	dst.verySlowCount = src.verySlowCount
	dst.valid = src.valid
}

func buildDashboardSnapshot(raw *dashboardRawCopy) RealtimeDashboardSnapshot {
	T := raw.nowSec
	origin := raw.originWallSec
	rSec := raw.rangeSeconds

	cov := T - origin
	if cov < 0 {
		cov = 0
	}
	if cov > dashboardWindowSeconds {
		cov = dashboardWindowSeconds
	}
	complete := cov >= dashboardWindowSeconds

	totals := buildDashboardTotals(raw, complete)

	lines := make([]DashboardLineMetrics, RouteCount-1)
	for routeIdx := 1; routeIdx < RouteCount; routeIdx++ {
		lines[routeIdx-1] = buildDashboardRouteMetrics(raw, routeIdx, complete)
	}
	unassigned := buildDashboardRouteMetrics(raw, RouteUnassigned, complete)

	series := buildDashboardSeries(raw)
	// 当整个视图范围与 60s 滚动窗口均已越过跳变起点、不再有任何断口时自动恢复 false。
	clockReset := raw.clockReset && (T-origin) < int64(rSec)+dashboardWindowSeconds

	return RealtimeDashboardSnapshot{
		Epoch:           raw.epoch,
		AsOf:            raw.now.In(beijing).Format("2006-01-02 15:04:05"),
		AsOfUnix:        T,
		WindowSeconds:   dashboardWindowSeconds,
		RangeSeconds:    rSec,
		CoverageSeconds: int(cov),
		Complete:        complete,
		ClockReset:      clockReset,
		Totals:          totals,
		Lines:           lines,
		Unassigned:      unassigned,
		Series:          series,
		DetailScope:     raw.detailScope,
	}
}

func buildDashboardTotals(raw *dashboardRawCopy, complete bool) DashboardTotals {
	var (
		starts        int64
		completed     int64
		success       int64
		failed        int64
		rateLimited   int64
		unknown       int64
		timeout       int64
		durationSumMs int64
		durationCount int64
		slowCount     int64
		verySlowCount int64
		hist          Histogram256
	)

	// 全局 [T-60, T) 对应 globalSlots 中 [rSec, rSec+60)。
	startIdx := raw.rangeSeconds
	endIdx := raw.rangeSeconds + dashboardWindowSeconds
	for i := startIdx; i < endIdx; i++ {
		slot := &raw.globalSlots[i]
		if !slot.valid {
			continue
		}
		starts += slot.starts
		completed += slot.completed
		success += slot.success
		failed += slot.failed
		rateLimited += slot.rateLimited
		unknown += slot.unknown
		timeout += slot.timeout
		durationSumMs += slot.durationSumMs
		durationCount += slot.durationCount
		slowCount += slot.slowCount
		verySlowCount += slot.verySlowCount
		if slot.durationCount > 0 {
			hist.Merge(&slot.hist)
		}
	}

	out := DashboardTotals{
		Active:              int64(raw.activeTotal),
		Starts:              starts,
		Completed:           completed,
		Success:             success,
		Failed:              failed,
		RateLimited:         rateLimited,
		Unknown:             unknown,
		Exceptions:          failed + rateLimited,
		Timeout:             timeout,
		DurationSampleCount: durationCount,
		SlowCount:           slowCount,
		VerySlowCount:       verySlowCount,
	}

	if complete {
		rpm := starts
		rps := math.Round((float64(starts)/float64(dashboardWindowSeconds))*100) / 100
		out.RPM = &rpm
		out.RPS = &rps
	}
	if completed > 0 {
		sr := math.Round((float64(success)/float64(completed))*1000) / 10
		out.SuccessRate = &sr
	}
	if durationCount > 0 {
		avg := math.Round((float64(durationSumMs)/float64(durationCount))*10) / 10
		out.AvgDurationMs = &avg
	}
	p95, lower, overflow, degraded, ok := hist.P95()
	if ok {
		out.P95DurationMs = &p95
		out.P95LowerMs = &lower
		out.P95Approximate = true
		out.P95Overflow = overflow
	}
	out.HistogramDegraded = degraded
	return out
}

func buildDashboardRouteMetrics(raw *dashboardRawCopy, routeIdx int, complete bool) DashboardLineMetrics {
	meta := RouteMetaByIndex(routeIdx)
	var (
		assigned      int64
		completed     int64
		success       int64
		failed        int64
		rateLimited   int64
		unknown       int64
		timeout       int64
		durationSumMs int64
		durationCount int64
		slowCount     int64
		verySlowCount int64
		hist          Histogram256
	)

	for i := range raw.routeSlots[routeIdx] {
		slot := &raw.routeSlots[routeIdx][i]
		if !slot.valid {
			continue
		}
		assigned += slot.assigned
		completed += slot.completed
		success += slot.success
		failed += slot.failed
		rateLimited += slot.rateLimited
		unknown += slot.unknown
		timeout += slot.timeout
		durationSumMs += slot.durationSumMs
		durationCount += slot.durationCount
		slowCount += slot.slowCount
		verySlowCount += slot.verySlowCount
		if slot.durationCount > 0 {
			hist.Merge(&slot.hist)
		}
	}

	active := int64(raw.activeByRoute[routeIdx])
	out := DashboardLineMetrics{
		Key:                 meta.Key,
		ChannelID:           meta.ChannelID,
		LineID:              meta.LineID,
		Label:               meta.Label,
		Active:              active,
		Assigned:            assigned,
		Completed:           completed,
		Success:             success,
		Failed:              failed,
		RateLimited:         rateLimited,
		Unknown:             unknown,
		Exceptions:          failed + rateLimited,
		Timeout:             timeout,
		DurationSampleCount: durationCount,
		SlowCount:           slowCount,
		VerySlowCount:       verySlowCount,
	}

	if raw.activeTotal > 0 {
		share := math.Round((float64(active)/float64(raw.activeTotal))*1000) / 10
		out.ActiveShare = &share
	}
	if complete && routeIdx != RouteUnassigned {
		arpm := assigned
		out.AssignedRPM = &arpm
	}
	if completed > 0 {
		sr := math.Round((float64(success)/float64(completed))*1000) / 10
		out.SuccessRate = &sr
	}
	if durationCount > 0 {
		avg := math.Round((float64(durationSumMs)/float64(durationCount))*10) / 10
		out.AvgDurationMs = &avg
	}
	p95, lower, overflow, degraded, ok := hist.P95()
	if ok {
		out.P95DurationMs = &p95
		out.P95LowerMs = &lower
		out.P95Approximate = true
		out.P95Overflow = overflow
	}
	out.HistogramDegraded = degraded
	return out
}

func buildDashboardSeries(raw *dashboardRawCopy) []DashboardSeriesPoint {
	T := raw.nowSec
	origin := raw.originWallSec
	rSec := raw.rangeSeconds
	baseSec := T - int64(rSec) - dashboardWindowSeconds

	// 1. 从当前实时并发逆推 [T - rSec, T] 每个整秒边界点的并发数：
	// 先扣除当前未闭合秒 T 的 activeDelta 得到边界 T，再逐秒减去已闭合秒 activeDelta。
	activeAt := make([]int64, rSec+1)
	cur := int64(raw.activeTotal)
	if openSlot := &raw.globalSlots[rSec+dashboardWindowSeconds]; openSlot.valid && openSlot.sec == T {
		cur -= openSlot.activeDelta
	}
	if cur < 0 {
		cur = 0
	}
	activeAt[rSec] = cur
	for i := rSec - 1; i >= 0; i-- {
		s := (T - int64(rSec)) + int64(i)
		if s >= origin {
			slot := &raw.globalSlots[int(s-baseSec)]
			if slot.valid && slot.sec == s {
				cur -= slot.activeDelta
			}
			if cur < 0 {
				cur = 0
			}
		}
		activeAt[i] = cur
	}

	// 2. 滑动 60 秒窗口计算每个 5 秒步长点的入口 RPM 与近似 P95，复杂度 O(range + 256)。
	numPoints := rSec/dashboardSeriesStepSeconds + 1
	series := make([]DashboardSeriesPoint, numPoints)
	t0 := T - int64(rSec)

	var (
		winStarts int64
		winHist   Histogram256
	)
	for s := t0 - dashboardWindowSeconds; s < t0; s++ {
		if s < origin {
			continue
		}
		slot := &raw.globalSlots[int(s-baseSec)]
		if !slot.valid || slot.sec != s {
			continue
		}
		winStarts += slot.starts
		if slot.durationCount > 0 {
			winHist.Merge(&slot.hist)
		}
	}

	for p := 0; p < numPoints; p++ {
		t := t0 + int64(p*dashboardSeriesStepSeconds)
		if p > 0 {
			// 出窗 5 秒 [t-65, t-60)
			for s := t - dashboardWindowSeconds - dashboardSeriesStepSeconds; s < t-dashboardWindowSeconds; s++ {
				if s < origin {
					continue
				}
				slot := &raw.globalSlots[int(s-baseSec)]
				if !slot.valid || slot.sec != s {
					continue
				}
				winStarts -= slot.starts
				if slot.durationCount > 0 {
					winHist.Sub(&slot.hist)
				}
			}
			// 入窗 5 秒 [t-5, t)
			for s := t - dashboardSeriesStepSeconds; s < t; s++ {
				if s < origin {
					continue
				}
				slot := &raw.globalSlots[int(s-baseSec)]
				if !slot.valid || slot.sec != s {
					continue
				}
				winStarts += slot.starts
				if slot.durationCount > 0 {
					winHist.Merge(&slot.hist)
				}
			}
			// 若窗口曾触发饱和/下溢降级，重扫当前 60 槽避免旧降级标记或饱和残差滞留到后续窗口。
			if winHist.degraded {
				winHist = Histogram256{}
				for s := t - dashboardWindowSeconds; s < t; s++ {
					if s < origin {
						continue
					}
					slot := &raw.globalSlots[int(s-baseSec)]
					if !slot.valid || slot.sec != s || slot.durationCount == 0 {
						continue
					}
					winHist.Merge(&slot.hist)
				}
			}
		}

		// 统计边界 t 之前 5 个已闭合秒 [t-5, t) 内的失败与限流数。
		var failed5s, rateLimited5s int64
		for s := t - dashboardSeriesStepSeconds; s < t; s++ {
			if s < origin {
				continue
			}
			slot := &raw.globalSlots[int(s-baseSec)]
			if !slot.valid || slot.sec != s {
				continue
			}
			failed5s += slot.failed
			rateLimited5s += slot.rateLimited
		}

		covered := t-origin >= dashboardWindowSeconds
		pt := DashboardSeriesPoint{
			TimestampSec:  t,
			At:            time.Unix(t, 0).In(beijing).Format("2006-01-02 15:04:05"),
			Covered:       covered,
			Failed5s:      failed5s,
			RateLimited5s: rateLimited5s,
		}
		if t >= origin {
			v := activeAt[p*dashboardSeriesStepSeconds]
			pt.Active = &v
		}
		if covered {
			rpm := winStarts
			if rpm < 0 {
				rpm = 0
			}
			pt.RPM = &rpm
			p95, lower, overflow, degraded, ok := winHist.P95()
			if ok {
				pt.P95DurationMs = &p95
				pt.P95LowerMs = &lower
				pt.P95Overflow = overflow
			}
			pt.HistogramDegraded = degraded
		}
		series[p] = pt
	}
	return series
}

// BuildStageSpans 按真实发射顺序配对 started 与 ok/failed，以累计时间差计算单段耗时。
// 尾部未闭合 started 仅在 call.Active==true 时以截至快照的 ElapsedMs 标注 InProgress=true；
// 缺失配对、错序、无时间或被截断时如实置 DurationMs=nil，绝不伪造。
func BuildStageSpans(call CallInfo) []StageSpan {
	if len(call.Stages) == 0 {
		return nil
	}
	spans := make([]StageSpan, 0, len(call.Stages))
	openByStage := make(map[string]int, 5)

	for _, ev := range call.Stages {
		stage := normalizeStageName(ev.Stage)
		if stage == "" {
			continue
		}
		status := normalizeStageStatus(ev.Status)

		switch status {
		case StageStatusStarted:
			// 同阶段已有未闭合 started：将前一段标记为不完整（不伪造耗时），再开启新一段。
			if prevIdx, exists := openByStage[stage]; exists {
				spans[prevIdx].Incomplete = true
				delete(openByStage, stage)
			}
			span := StageSpan{
				Stage:          stage,
				Status:         StageStatusStarted,
				LineID:         NormalizeLineID(ev.ChannelID, ev.LineID),
				StartedAt:      ev.At,
				StartElapsedMs: cloneInt64Ptr(ev.ElapsedMs),
			}
			idx := len(spans)
			spans = append(spans, span)
			openByStage[stage] = idx

		case StageStatusOK, StageStatusFailed:
			if openIdx, exists := openByStage[stage]; exists {
				delete(openByStage, stage)
				sp := &spans[openIdx]
				sp.Status = status
				sp.EndedAt = ev.At
				sp.EndElapsedMs = cloneInt64Ptr(ev.ElapsedMs)
				if ln := NormalizeLineID(ev.ChannelID, ev.LineID); ln != "" {
					sp.LineID = ln
				}
				if sp.StartElapsedMs != nil && sp.EndElapsedMs != nil && *sp.EndElapsedMs >= *sp.StartElapsedMs {
					d := *sp.EndElapsedMs - *sp.StartElapsedMs
					sp.DurationMs = &d
				} else {
					sp.Incomplete = true
				}
			} else {
				// 缺失前序 started（例如被单调用 16 条上限截断或仅发射了结果事件）：不伪造耗时。
				spans = append(spans, StageSpan{
					Stage:        stage,
					Status:       status,
					LineID:       NormalizeLineID(ev.ChannelID, ev.LineID),
					EndedAt:      ev.At,
					EndElapsedMs: cloneInt64Ptr(ev.ElapsedMs),
					Incomplete:   true,
				})
			}

		case StageStatusSkipped:
			if openIdx, exists := openByStage[stage]; exists {
				delete(openByStage, stage)
				sp := &spans[openIdx]
				sp.Status = StageStatusSkipped
				sp.EndedAt = ev.At
				sp.EndElapsedMs = cloneInt64Ptr(ev.ElapsedMs)
				if ln := NormalizeLineID(ev.ChannelID, ev.LineID); ln != "" {
					sp.LineID = ln
				}
				if sp.StartElapsedMs != nil && sp.EndElapsedMs != nil {
					if *sp.EndElapsedMs >= *sp.StartElapsedMs {
						d := *sp.EndElapsedMs - *sp.StartElapsedMs
						sp.DurationMs = &d
					} else {
						sp.Incomplete = true
					}
				}
			} else {
				spans = append(spans, StageSpan{
					Stage:        stage,
					Status:       StageStatusSkipped,
					LineID:       NormalizeLineID(ev.ChannelID, ev.LineID),
					EndedAt:      ev.At,
					EndElapsedMs: cloneInt64Ptr(ev.ElapsedMs),
				})
			}

		default:
			spans = append(spans, StageSpan{
				Stage:        stage,
				Status:       status,
				LineID:       NormalizeLineID(ev.ChannelID, ev.LineID),
				EndedAt:      ev.At,
				EndElapsedMs: cloneInt64Ptr(ev.ElapsedMs),
				Incomplete:   true,
			})
		}
	}

	// 处理剩余未闭合 started 阶段：仅在途请求的尾部未闭合 started 标注 InProgress。
	tailIdx := len(spans) - 1
	for _, idx := range openByStage {
		sp := &spans[idx]
		if call.Active && idx == tailIdx {
			sp.InProgress = true
			if call.ElapsedMs != nil && sp.StartElapsedMs != nil && *call.ElapsedMs >= *sp.StartElapsedMs {
				endVal := *call.ElapsedMs
				d := endVal - *sp.StartElapsedMs
				sp.EndElapsedMs = &endVal
				sp.DurationMs = &d
			} else {
				sp.Incomplete = true
			}
		} else {
			sp.Incomplete = true
		}
	}

	return spans
}

func cloneInt64Ptr(src *int64) *int64 {
	if src == nil {
		return nil
	}
	v := *src
	return &v
}
