import {
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type KeyboardEvent,
  type PointerEvent,
} from 'react'
import { Table2, TrendingUp } from 'lucide-react'
import { EmptyState } from '@/components/console/EmptyState'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import {
  SegmentedControl,
  type SegmentedOption,
} from '@/components/ui/segmented-control'
import type {
  MonitorDashboardRangeSeconds,
  MonitorDashboardSeriesPoint,
  MonitorRealtimeDashboard,
} from '@/contracts/console'
import { cn } from '@/lib/utils'
import {
  formatDurationMs,
  formatInt,
  formatMonitorTime,
  formatUnixUtc8Time,
  type MonitorTrendMetric,
} from './monitorFormat'

export interface MonitorTrendChartProps {
  dashboard: MonitorRealtimeDashboard | null
  requestedRangeSeconds: MonitorDashboardRangeSeconds
  isRangeLoading: boolean
  isRangeSwitching?: boolean
  isMobile: boolean
  onRangeChange: (next: MonitorDashboardRangeSeconds) => void
  onInteractionChange?: (interacting: boolean) => void
}

interface ChartPointDatum {
  index: number
  point: MonitorDashboardSeriesPoint
  timeLabel: string
  /** null 表示未覆盖或缺样本，曲线必须在此断开绝不补零 */
  value: number | null
}

interface AnomalyMarker {
  index: number
  label: string
  kind: 'failed' | 'rate_limited' | 'both'
}

const METRIC_OPTIONS: readonly SegmentedOption<MonitorTrendMetric>[] = [
  { value: 'rpm', label: '吞吐' },
  { value: 'active', label: '并发' },
  { value: 'p95', label: '耗时' },
]

const RANGE_OPTIONS: readonly SegmentedOption<string>[] = [
  { value: '300', label: '近 5 分钟' },
  { value: '900', label: '近 15 分钟' },
]

const DEFAULT_SVG_WIDTH = 640
const DESKTOP_PLOT_HEIGHT = 216
const MOBILE_PLOT_HEIGHT = 176

function computeNiceMax(rawMax: number, metric: MonitorTrendMetric): number {
  if (!Number.isFinite(rawMax) || rawMax <= 0) {
    if (metric === 'p95') return 10_000
    if (metric === 'active') return 10
    return 60
  }
  const padded = rawMax * 1.15
  const magnitude = Math.pow(10, Math.floor(Math.log10(padded)))
  const normalized = padded / magnitude
  let nice = 10
  if (normalized <= 1.2) nice = 1.2
  else if (normalized <= 1.5) nice = 1.5
  else if (normalized <= 2) nice = 2
  else if (normalized <= 3) nice = 3
  else if (normalized <= 5) nice = 5
  else if (normalized <= 8) nice = 8
  return Math.max(metric === 'p95' ? 100 : 3, Math.ceil(nice * magnitude))
}

function formatYAxisTick(
  val: number,
  metric: MonitorTrendMetric,
  useSecondsForP95: boolean,
): string {
  if (metric === 'p95') {
    if (val <= 0) return '0'
    if (useSecondsForP95) {
      const secs = val / 1_000
      return secs >= 10 ? `${Math.round(secs)}s` : `${secs.toFixed(1)}s`
    }
    return `${Math.round(val)}ms`
  }
  if (val >= 10_000) {
    return `${(val / 1_000).toFixed(val % 1_000 === 0 ? 0 : 1)}k`
  }
  return Math.round(val).toLocaleString('zh-CN')
}

function formatPointReadoutValue(
  point: MonitorDashboardSeriesPoint,
  metric: MonitorTrendMetric,
): string {
  if (!point.covered) return '未采集'
  if (metric === 'rpm') {
    return point.rpm === null ? '采集中（不足 60 秒）' : `${formatInt(point.rpm)} RPM`
  }
  if (metric === 'active') {
    return point.active === null ? '—' : `${formatInt(point.active)} 个`
  }
  if (point.p95Overflow) {
    return point.p95DurationMs !== null
      ? `> ${formatDurationMs(point.p95DurationMs)}`
      : '> 统计上限'
  }
  if (point.p95DurationMs === null) {
    return '无耗时样本'
  }
  const base = `≈ ${formatDurationMs(point.p95DurationMs)}`
  return point.p95Degraded ? `${base}（精度降级）` : base
}

/**
 * 第二层左侧（8 栏）：纯 SVG 单曲线运行趋势图
 * - 严格单曲线 + 渐变面积图（绝不使用双纵轴）；
 * - 使用经 dataviz 校验通过的局部曲线色（浅色 #b85d2e / 暗色 #d96e39），绝不改写全局主题令牌；
 * - 未覆盖/空样本断点严格断开不补零；空闲仍保留完整时间轴与 0 基线；
 * - 标注 5s 失败/限流最高非零峰值（并列取最近，同点合并标签）；
 * - 支持指针悬停准线、键盘左右方向键逐点读数、明细/图形切换及近 5/15 分钟切换（不影响上方 60s KPI）。
 */
export function MonitorTrendChart({
  dashboard,
  requestedRangeSeconds,
  isRangeLoading,
  isRangeSwitching = isRangeLoading,
  isMobile,
  onRangeChange,
  onInteractionChange,
}: MonitorTrendChartProps) {
  const gradientId = useId()
  const plotRef = useRef<HTMLDivElement | null>(null)
  const [metric, setMetric] = useState<MonitorTrendMetric>('rpm')
  const [showTable, setShowTable] = useState(false)
  const [plotSize, setPlotSize] = useState<{
    width: number
    height: number | null
  }>({
    width: DEFAULT_SVG_WIDTH,
    height: null,
  })
  const [selectedAtUnix, setSelectedAtUnix] = useState<number | null>(null)
  const [isInteracting, setIsInteracting] = useState(false)

  // 无 dashboard 时显式复位交互状态与光标，防止残留锁死自动轮询
  const hasDashboard = Boolean(dashboard)
  const [prevHasDashboard, setPrevHasDashboard] = useState(hasDashboard)
  if (prevHasDashboard !== hasDashboard) {
    setPrevHasDashboard(hasDashboard)
    if (!hasDashboard) {
      setIsInteracting(false)
      setSelectedAtUnix(null)
    }
  }

  useLayoutEffect(() => {
    const el = plotRef.current
    if (!el) return
    const updateSize = () => {
      const nextW = el.clientWidth
      const nextH = el.clientHeight
      setPlotSize((prev) => {
        const resolvedW =
          nextW > 120
            ? Math.abs(prev.width - nextW) >= 2
              ? nextW
              : prev.width
            : prev.width
        const resolvedH =
          nextH > 80
            ? prev.height === null || Math.abs(prev.height - nextH) >= 2
              ? nextH
              : prev.height
            : null
        if (resolvedW === prev.width && resolvedH === prev.height) {
          return prev
        }
        return { width: resolvedW, height: resolvedH }
      })
    }
    updateSize()
    if (typeof ResizeObserver === 'undefined') return
    const observer = new ResizeObserver(updateSize)
    observer.observe(el)
    return () => observer.disconnect()
  }, [showTable, dashboard, isMobile])

  const effectiveInteracting = hasDashboard && !showTable && isInteracting

  useEffect(() => {
    onInteractionChange?.(effectiveInteracting)
    return () => {
      onInteractionChange?.(false)
    }
  }, [effectiveInteracting, onInteractionChange])

  const series = useMemo(
    () => dashboard?.series ?? [],
    [dashboard],
  )

  const data = useMemo<ChartPointDatum[]>(() => {
    return series.map((point, index) => {
      const timeLabel =
        point.atUnix > 0
          ? formatUnixUtc8Time(point.atUnix)
          : formatMonitorTime(point.at)
      let value: number | null = null
      if (point.covered) {
        if (metric === 'rpm') {
          value = point.rpm
        } else if (metric === 'active') {
          value = point.active
        } else {
          value = point.p95DurationMs
        }
      }
      return { index, point, timeLabel, value }
    })
  }, [series, metric])

  // 按非 null 连续区段拆分，确保 !covered 或 null 严格断开曲线
  const segments = useMemo<ChartPointDatum[][]>(() => {
    const out: ChartPointDatum[][] = []
    let current: ChartPointDatum[] = []
    for (const item of data) {
      if (item.value !== null && Number.isFinite(item.value)) {
        current.push(item)
      } else if (current.length > 0) {
        out.push(current)
        current = []
      }
    }
    if (current.length > 0) out.push(current)
    return out
  }, [data])

  const hasUncoveredGap = useMemo(
    () => data.some((d) => !d.point.covered || d.value === null),
    [data],
  )
  const coveredCount = useMemo(
    () => data.filter((d) => d.point.covered).length,
    [data],
  )
  const validValues = useMemo(
    () =>
      data
        .map((d) => d.value)
        .filter((v): v is number => v !== null && Number.isFinite(v)),
    [data],
  )
  const rawMax = useMemo(
    () => (validValues.length > 0 ? Math.max(...validValues) : 0),
    [validValues],
  )
  const isAllZeroFlow =
    metric !== 'p95' && validValues.length > 0 && rawMax === 0
  const hasOverflowPoints = useMemo(
    () =>
      metric === 'p95' &&
      data.some((d) => d.point.covered && d.point.p95Overflow),
    [data, metric],
  )
  const isAllOverflowP95 =
    metric === 'p95' && validValues.length === 0 && hasOverflowPoints
  const isNoLatencySamples =
    metric === 'p95' && validValues.length === 0 && !hasOverflowPoints

  const yMax = useMemo(() => computeNiceMax(rawMax, metric), [rawMax, metric])
  const useSecondsForP95 = metric === 'p95' && yMax >= 1_000

  // 异常峰值标注：扫描非零 failed5s / rateLimited5s 最高点，并列取最近（>=），同点合并标签
  const anomalyMarkers = useMemo<AnomalyMarker[]>(() => {
    let maxFailedIdx = -1
    let maxFailedVal = 0
    let maxRateIdx = -1
    let maxRateVal = 0

    for (let i = 0; i < series.length; i += 1) {
      const p = series[i]!
      if (p.failed5s > 0 && p.failed5s >= maxFailedVal) {
        maxFailedVal = p.failed5s
        maxFailedIdx = i
      }
      if (p.rateLimited5s > 0 && p.rateLimited5s >= maxRateVal) {
        maxRateVal = p.rateLimited5s
        maxRateIdx = i
      }
    }

    if (maxFailedIdx === -1 && maxRateIdx === -1) return []
    if (maxFailedIdx === maxRateIdx && maxFailedIdx >= 0) {
      return [
        {
          index: maxFailedIdx,
          kind: 'both',
          label: `失败 ${formatInt(maxFailedVal)} · 限流 ${formatInt(maxRateVal)}`,
        },
      ]
    }
    const list: AnomalyMarker[] = []
    if (maxRateIdx >= 0) {
      list.push({
        index: maxRateIdx,
        kind: 'rate_limited',
        label: `限流峰值 ${formatInt(maxRateVal)}`,
      })
    }
    if (maxFailedIdx >= 0) {
      list.push({
        index: maxFailedIdx,
        kind: 'failed',
        label: `失败峰值 ${formatInt(maxFailedVal)}`,
      })
    }
    return list.sort((a, b) => a.index - b.index)
  }, [series])

  // 将选中时间戳映射到当前索引（避免后台刷新移动光标）
  const activeIndex = useMemo<number | null>(() => {
    if (selectedAtUnix === null || data.length === 0) return null
    const exact = data.findIndex((d) => d.point.atUnix === selectedAtUnix)
    if (exact >= 0) return exact
    return null
  }, [selectedAtUnix, data])

  const activeDatum =
    activeIndex !== null ? (data[activeIndex] ?? null) : null

  const fallbackPlotHeight = isMobile ? MOBILE_PLOT_HEIGHT : DESKTOP_PLOT_HEIGHT
  const padLeft = 46
  const padRight = 14
  const padTop = 22
  const padBottom = 26
  const chartW = Math.max(120, plotSize.width)
  const chartH =
    plotSize.height !== null && plotSize.height > 80
      ? plotSize.height
      : fallbackPlotHeight
  const usableW = Math.max(1, chartW - padLeft - padRight)
  const usableH = Math.max(1, chartH - padTop - padBottom)
  const baselineY = chartH - padBottom

  const getX = (idx: number): number => {
    if (data.length <= 1) return padLeft + usableW / 2
    return padLeft + (idx / (data.length - 1)) * usableW
  }

  const getY = (val: number): number => {
    const clamped = Math.max(0, Math.min(val, yMax))
    return baselineY - (clamped / yMax) * usableH
  }

  const yTicks = [0, 1, 2, 3].map((step) => (yMax * step) / 3)
  const xTickCount = chartW < 380 ? 2 : 4
  const xTickIndices = useMemo(() => {
    if (data.length === 0) return []
    if (data.length === 1) return [0]
    const set = new Set<number>()
    for (let j = 0; j <= xTickCount; j += 1) {
      set.add(Math.round((j * (data.length - 1)) / xTickCount))
    }
    return Array.from(set).sort((a, b) => a - b)
  }, [data.length, xTickCount])

  const selectIndex = (nextIdx: number) => {
    if (data.length === 0) return
    const clamped = Math.max(0, Math.min(nextIdx, data.length - 1))
    const target = data[clamped]
    if (target) {
      setSelectedAtUnix(target.point.atUnix)
    }
  }

  const handlePointerMove = (event: PointerEvent<HTMLDivElement>) => {
    if (data.length === 0 || !plotRef.current) return
    const rect = plotRef.current.getBoundingClientRect()
    const relX = event.clientX - rect.left - padLeft
    const ratio = Math.max(0, Math.min(1, relX / usableW))
    const idx = Math.round(ratio * Math.max(0, data.length - 1))
    setIsInteracting(true)
    selectIndex(idx)
  }

  const handlePointerLeave = () => {
    setIsInteracting(false)
    setSelectedAtUnix(null)
  }

  const handleKeyDown = (event: KeyboardEvent<HTMLDivElement>) => {
    if (data.length === 0) return
    if (event.key === 'ArrowLeft') {
      event.preventDefault()
      setIsInteracting(true)
      const current = activeIndex ?? data.length - 1
      selectIndex(current - 1)
    } else if (event.key === 'ArrowRight') {
      event.preventDefault()
      setIsInteracting(true)
      const current = activeIndex ?? data.length - 1
      selectIndex(current + 1)
    } else if (event.key === 'Home') {
      event.preventDefault()
      setIsInteracting(true)
      selectIndex(0)
    } else if (event.key === 'End') {
      event.preventDefault()
      setIsInteracting(true)
      selectIndex(data.length - 1)
    } else if (event.key === 'Escape') {
      setIsInteracting(false)
      setSelectedAtUnix(null)
    }
  }

  const metricMetaText = (() => {
    if (metric === 'rpm') {
      return hasUncoveredGap
        ? '60 秒滚动入口量 · RPM（未覆盖时段断开不补零）'
        : '60 秒滚动入口量 · RPM'
    }
    if (metric === 'active') {
      return '采样边界瞬时并发 · 个'
    }
    return '60 秒滚动 P95 耗时 · 直方图桶上界近似值'
  })()

  const activeReadoutText = useMemo(() => {
    if (!activeDatum) return null
    const parts = [
      activeDatum.timeLabel,
      formatPointReadoutValue(activeDatum.point, metric),
    ]
    if (activeDatum.point.failed5s > 0) {
      parts.push(`5s 失败 ${formatInt(activeDatum.point.failed5s)}`)
    }
    if (activeDatum.point.rateLimited5s > 0) {
      parts.push(`5s 限流 ${formatInt(activeDatum.point.rateLimited5s)}`)
    }
    return parts.join(' · ')
  }, [activeDatum, metric])

  const reverseData = useMemo(() => [...data].reverse(), [data])

  const actualRangeMinutes = dashboard ? Math.round(dashboard.rangeSeconds / 60) : 5
  const requestedRangeMinutes = Math.round(requestedRangeSeconds / 60)
  const hasRangeMismatch =
    Boolean(dashboard) &&
    dashboard!.rangeSeconds !== requestedRangeSeconds &&
    !isRangeSwitching &&
    !isRangeLoading
  const rangeMismatchNotice = hasRangeMismatch
    ? `未能加载近 ${requestedRangeMinutes} 分钟数据，当前仍显示近 ${actualRangeMinutes} 分钟`
    : null

  return (
    <Card
      data-slot="monitor-trend-card"
      className="flex h-full min-w-0 flex-col overflow-hidden [--monitor-plot:#b85d2e] dark:[--monitor-plot:#d96e39] forced-colors:[--monitor-plot:CanvasText]"
    >
      {/* 卡头：运行趋势 + 吞吐 | 并发 | 耗时 */}
      <div className="flex flex-wrap items-center justify-between gap-2 px-4 pt-3.5 pb-2">
        <div className="flex min-w-0 items-center gap-2">
          <h2 className="text-[14px] font-semibold tracking-[-0.01em] text-[var(--foreground)]">
            运行趋势
          </h2>
          {isRangeLoading && (
            <span
              data-testid="monitor-trend-range-loading"
              className="text-[11.5px] text-[var(--muted-foreground)]"
            >
              加载中…
            </span>
          )}
          {dashboard?.clockReset && (
            <span
              title="服务端检测到时钟跳变，已重置时间桶覆盖"
              className="rounded-md bg-[var(--status-limited-bg)] px-1.5 py-0.5 text-[11px] font-medium text-[var(--status-limited)]"
            >
              覆盖已重建
            </span>
          )}
        </div>

        {dashboard && (
          <SegmentedControl
            value={metric}
            onValueChange={setMetric}
            options={METRIC_OPTIONS}
            ariaLabel="趋势指标"
            size="sm"
          />
        )}
      </div>

      {/* 主体：旧服务降级 / 明细表 / 纯 SVG 趋势图 */}
      {!dashboard ? (
        <div className="flex min-h-[216px] flex-1 items-center justify-center px-4 pb-4">
          <EmptyState
            variant="quiet"
            tone="neutral"
            framed={false}
            slot="monitor-trend-legacy-empty"
            title="旧服务暂不支持实时趋势曲线"
            description="当前服务端未提供 5 / 15 分钟滚动序列，仍可在下方查看近期请求明细。"
          />
        </div>
      ) : showTable ? (
        <div
          data-testid="monitor-trend-table"
          role="region"
          tabIndex={0}
          aria-label="运行趋势数值明细表"
          className={cn(
            'console-scroll mx-3.5 mt-1 flex-1 overflow-auto rounded-lg border border-[var(--border)]/70 outline-none focus-visible:ring-2 focus-visible:ring-[var(--focus-ring)]',
            isMobile ? 'min-h-[176px] max-h-[240px]' : 'min-h-[216px] max-h-[280px]',
          )}
        >
          <table className="w-full border-collapse text-left text-[12px] num-tabular">
            <thead className="sticky top-0 z-10 bg-[var(--card)] text-[11.5px] font-medium text-[var(--muted-foreground)]">
              <tr className="border-b border-[var(--border)]">
                <th className="px-3 py-2 font-medium">时间 (UTC+8)</th>
                <th className="px-3 py-2 text-right font-medium">
                  {metric === 'rpm'
                    ? '入口 RPM'
                    : metric === 'active'
                      ? '时点并发'
                      : '滚动 P95'}
                </th>
                <th className="px-3 py-2 text-right font-medium">5s 失败</th>
                <th className="px-3 py-2 text-right font-medium">5s 限流</th>
                <th className="px-3 py-2 text-right font-medium">采样状态</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-[var(--border)]/60">
              {reverseData.map((row) => (
                <tr key={row.point.atUnix || row.index}>
                  <td className="px-3 py-1.5 font-mono-tech text-[var(--muted-foreground)]">
                    {row.timeLabel}
                  </td>
                  <td className="px-3 py-1.5 text-right font-medium text-[var(--foreground)]">
                    {row.point.covered
                      ? formatPointReadoutValue(row.point, metric)
                      : '—'}
                  </td>
                  <td
                    className={cn(
                      'px-3 py-1.5 text-right',
                      row.point.failed5s > 0
                        ? 'font-medium text-[var(--status-abnormal)]'
                        : 'text-[var(--muted-foreground)]',
                    )}
                  >
                    {row.point.covered ? formatInt(row.point.failed5s) : '—'}
                  </td>
                  <td
                    className={cn(
                      'px-3 py-1.5 text-right',
                      row.point.rateLimited5s > 0
                        ? 'font-medium text-[var(--status-limited)]'
                        : 'text-[var(--muted-foreground)]',
                    )}
                  >
                    {row.point.covered
                      ? formatInt(row.point.rateLimited5s)
                      : '—'}
                  </td>
                  <td className="px-3 py-1.5 text-right text-[var(--muted-foreground)]">
                    {row.point.covered ? '已覆盖' : '未覆盖'}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : (
        <div
          ref={plotRef}
          data-testid="monitor-trend-plot"
          tabIndex={0}
          role="group"
          aria-label="运行趋势图，使用左右方向键逐点读数"
          onPointerMove={handlePointerMove}
          onPointerLeave={handlePointerLeave}
          onPointerCancel={handlePointerLeave}
          onPointerUp={(event) => {
            if (event.pointerType === 'touch') {
              setIsInteracting(false)
            }
          }}
          onFocus={() => {
            setIsInteracting(true)
            if (activeIndex === null && data.length > 0) {
              selectIndex(data.length - 1)
            }
          }}
          onBlur={() => {
            setIsInteracting(false)
            setSelectedAtUnix(null)
          }}
          onKeyDown={handleKeyDown}
          className={cn(
            'relative mx-3.5 mt-1 min-w-0 flex-1 touch-pan-y select-none rounded-lg outline-none focus-visible:ring-2 focus-visible:ring-[var(--focus-ring)]',
            isMobile ? 'min-h-[176px]' : 'min-h-[216px]',
          )}
        >
          <svg
            width="100%"
            height="100%"
            viewBox={`0 0 ${chartW} ${chartH}`}
            role="img"
            aria-label={`${metricMetaText}，共 ${data.length} 个采样点`}
            className="absolute inset-0 block h-full w-full overflow-visible"
          >
            <defs>
              <linearGradient id={gradientId} x1="0" y1="0" x2="0" y2="1">
                <stop
                  offset="0%"
                  stopColor="var(--monitor-plot)"
                  stopOpacity="0.18"
                />
                <stop
                  offset="100%"
                  stopColor="var(--monitor-plot)"
                  stopOpacity="0.01"
                />
              </linearGradient>
            </defs>

            {/* 水平网格线与纵轴刻度 */}
            {yTicks.map((tickVal, idx) => {
              const y = getY(tickVal)
              return (
                <g key={`y-${idx}`}>
                  <line
                    x1={padLeft}
                    y1={y}
                    x2={chartW - padRight}
                    y2={y}
                    stroke="var(--border)"
                    strokeDasharray={idx === 0 ? undefined : '3 4'}
                    strokeOpacity={idx === 0 ? 0.95 : 0.7}
                  />
                  <text
                    x={padLeft - 8}
                    y={y + 4}
                    textAnchor="end"
                    fill="var(--muted-foreground)"
                    fontSize="11"
                  >
                    {formatYAxisTick(tickVal, metric, useSecondsForP95)}
                  </text>
                </g>
              )
            })}

            {/* 横轴时间刻度（UTC+8） */}
            {xTickIndices.map((idx, pos) => {
              const item = data[idx]
              if (!item) return null
              const x = getX(idx)
              const anchor =
                pos === 0
                  ? 'start'
                  : pos === xTickIndices.length - 1
                    ? 'end'
                    : 'middle'
              return (
                <text
                  key={`x-${idx}`}
                  x={x}
                  y={chartH - 6}
                  textAnchor={anchor}
                  fill="var(--muted-foreground)"
                  fontSize="11"
                >
                  {item.timeLabel}
                </text>
              )
            })}

            {/* 曲线与渐变面积：按非空连续段分别绘制，未覆盖/缺样本处严格断开 */}
            {segments.map((seg, segIndex) => {
              if (seg.length === 1) {
                const only = seg[0]!
                return (
                  <circle
                    key={`seg-dot-${segIndex}`}
                    data-slot="trend-point-isolated"
                    cx={getX(only.index)}
                    cy={getY(only.value!)}
                    r={3.5}
                    fill="var(--monitor-plot)"
                  />
                )
              }
              const linePath = seg
                .map(
                  (pt, i) =>
                    `${i === 0 ? 'M' : 'L'}${getX(pt.index).toFixed(2)},${getY(pt.value!).toFixed(2)}`,
                )
                .join(' ')
              const firstX = getX(seg[0]!.index).toFixed(2)
              const lastX = getX(seg[seg.length - 1]!.index).toFixed(2)
              const areaPath = `${linePath} L${lastX},${baselineY.toFixed(2)} L${firstX},${baselineY.toFixed(2)} Z`
              return (
                <g key={`seg-${segIndex}`} data-slot="trend-segment">
                  <path d={areaPath} fill={`url(#${gradientId})`} />
                  <path
                    data-slot="trend-line"
                    d={linePath}
                    fill="none"
                    stroke="var(--monitor-plot)"
                    strokeWidth={2}
                    strokeLinejoin="round"
                    strokeLinecap="round"
                  />
                </g>
              )
            })}

            {/* 末端实心圆点（仅当最末点有有效值时绘制） */}
            {data.length > 0 && data[data.length - 1]!.value !== null && (
              <circle
                cx={getX(data.length - 1)}
                cy={getY(data[data.length - 1]!.value!)}
                r={4}
                fill="var(--monitor-plot)"
                stroke="var(--card)"
                strokeWidth={2}
              />
            )}

            {/* 异常峰值标注（非零 failed5s / rateLimited5s 最高点，并列取最近，同点合并标签） */}
            {anomalyMarkers.map((marker, mIdx) => {
              const x = getX(marker.index)
              const prevX =
                mIdx > 0 ? getX(anomalyMarkers[mIdx - 1]!.index) : -Infinity
              const staggerY = mIdx > 0 && Math.abs(x - prevX) < 110 ? 15 : 0
              const nearRight = x > chartW - padRight - 108
              const labelX = nearRight ? x - 8 : x + 8
              const anchor = nearRight ? 'end' : 'start'
              const strokeColor =
                marker.kind === 'rate_limited'
                  ? 'var(--status-limited-bar)'
                  : 'var(--status-abnormal-bar)'
              const textColor =
                marker.kind === 'rate_limited'
                  ? 'var(--status-limited)'
                  : 'var(--status-abnormal)'

              return (
                <g
                  key={`peak-${marker.kind}-${marker.index}`}
                  data-testid={`trend-peak-${marker.kind}`}
                >
                  <line
                    x1={x}
                    y1={14 + staggerY}
                    x2={x}
                    y2={baselineY}
                    stroke={strokeColor}
                    strokeDasharray="2 4"
                    strokeWidth={1.25}
                  />
                  <path
                    d={`M${x} ${6 + staggerY} l4.5 7.5 h-9 z`}
                    fill={strokeColor}
                  />
                  <text
                    x={labelX}
                    y={13 + staggerY}
                    textAnchor={anchor}
                    fill={textColor}
                    fontSize="11"
                    fontWeight="500"
                  >
                    {marker.label}
                  </text>
                </g>
              )
            })}

            {/* 指针悬停 / 键盘读数准线 */}
            {activeDatum && (
              <g data-slot="trend-cursor">
                <line
                  x1={getX(activeDatum.index)}
                  y1={padTop - 8}
                  x2={getX(activeDatum.index)}
                  y2={baselineY}
                  stroke="var(--muted-foreground)"
                  strokeDasharray="3 4"
                  strokeWidth={1}
                />
                {activeDatum.value !== null && (
                  <circle
                    cx={getX(activeDatum.index)}
                    cy={getY(activeDatum.value)}
                    r={4.5}
                    fill="var(--monitor-plot)"
                    stroke="var(--card)"
                    strokeWidth={2}
                  />
                )}
              </g>
            )}
          </svg>

          {/* 温和状态提示（空闲/全溢出/无耗时样本/未覆盖），保留完整时间轴与基线不挡坐标 */}
          {coveredCount === 0 ? (
            <div className="pointer-events-none absolute inset-0 flex items-center justify-center">
              <span className="rounded-md bg-[var(--card)]/85 px-2.5 py-1 text-[12px] text-[var(--muted-foreground)]">
                等待首个闭合采样点
              </span>
            </div>
          ) : isAllOverflowP95 ? (
            <div className="pointer-events-none absolute inset-0 flex items-center justify-center">
              <span
                data-testid="monitor-trend-p95-overflow"
                className="rounded-md bg-[var(--card)]/85 px-2.5 py-1 text-[12px] text-[var(--status-limited)]"
              >
                当前窗口 P95 超出直方图上限
              </span>
            </div>
          ) : isNoLatencySamples ? (
            <div className="pointer-events-none absolute inset-0 flex items-center justify-center">
              <span className="rounded-md bg-[var(--card)]/85 px-2.5 py-1 text-[12px] text-[var(--muted-foreground)]">
                暂无耗时样本
              </span>
            </div>
          ) : isAllZeroFlow ? (
            <div className="pointer-events-none absolute inset-0 flex items-center justify-center">
              <span className="rounded-md bg-[var(--card)]/85 px-2.5 py-1 text-[12px] text-[var(--muted-foreground)]">
                当前无流量
              </span>
            </div>
          ) : null}

          {/* 悬浮 / 键盘读数浮条（按最大宽度 260px + 4px 边距钳制，防止右端裁剪） */}
          {activeDatum && activeReadoutText && (
            <div
              role="status"
              aria-live="polite"
              data-testid="monitor-trend-tooltip"
              style={{
                left: `${Math.max(
                  4,
                  Math.min(chartW - 264, getX(activeDatum.index) - 130),
                )}px`,
              }}
              className="pointer-events-none absolute top-1 z-10 max-w-[min(260px,calc(100%-8px))] truncate rounded-md bg-[var(--foreground)] px-2.5 py-1 text-[11.5px] font-medium text-[var(--card)] shadow-[var(--elevation-sm)] num-tabular"
            >
              {activeReadoutText}
            </div>
          )}
        </div>
      )}

      {/* 底栏：左口径说明或范围不匹配重试 | 右 明细/图形 + 近 5 分钟 / 近 15 分钟 */}
      <div className="flex flex-wrap items-center justify-between gap-2 border-t border-[var(--border)]/60 px-4 py-2 text-[11.5px]">
        <div className="flex min-w-0 items-center gap-2">
          {rangeMismatchNotice ? (
            <>
              <span
                data-testid="monitor-trend-range-mismatch"
                title={rangeMismatchNotice}
                className="min-w-0 truncate text-[var(--status-limited)]"
              >
                {rangeMismatchNotice}
              </span>
              <Button
                type="button"
                size="sm"
                variant="ghost"
                data-testid="monitor-trend-range-retry"
                onClick={() => onRangeChange(requestedRangeSeconds)}
                className="h-6 shrink-0 px-2 text-[11.5px] font-medium text-[var(--primary-text)] hover:bg-[var(--primary-soft)] hover:text-[var(--primary-text)]"
              >
                重试
              </Button>
            </>
          ) : (
            <span className="min-w-0 truncate text-[var(--muted-foreground)]">
              {dashboard ? metricMetaText : '旧服务仅提供近期明细'}
            </span>
          )}
        </div>

        {dashboard && (
          <div className="flex shrink-0 items-center gap-2">
            <Button
              type="button"
              size="sm"
              variant="ghost"
              data-testid="monitor-trend-table-toggle"
              aria-pressed={showTable}
              onClick={() => {
                const next = !showTable
                setShowTable(next)
                if (next) {
                  setIsInteracting(false)
                  setSelectedAtUnix(null)
                }
              }}
              className="h-7 gap-1 px-2 text-[12px] text-[var(--muted-foreground)] hover:text-[var(--foreground)]"
            >
              {showTable ? (
                <>
                  <TrendingUp
                    className="size-3.5"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                  <span>图形</span>
                </>
              ) : (
                <>
                  <Table2
                    className="size-3.5"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                  <span>明细</span>
                </>
              )}
            </Button>

            <SegmentedControl
              value={String(requestedRangeSeconds)}
              onValueChange={(nextVal) => {
                const parsed = nextVal === '900' ? 900 : 300
                if (parsed !== requestedRangeSeconds) {
                  onRangeChange(parsed)
                }
              }}
              options={RANGE_OPTIONS}
              ariaLabel="趋势时间范围"
              size="sm"
            />
          </div>
        )}
      </div>
    </Card>
  )
}
