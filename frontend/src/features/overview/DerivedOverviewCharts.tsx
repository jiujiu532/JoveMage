import { useId, useMemo, useState } from 'react'
import { BarChart3, PieChart, TrendingUp } from 'lucide-react'
import {
  Area,
  AreaChart,
  Bar,
  BarChart,
  CartesianGrid,
  ResponsiveContainer,
  Tooltip,
  XAxis,
  YAxis,
} from 'recharts'
import { EmptyState } from '@/components/console/EmptyState'
import { Badge } from '@/components/ui/badge'
import {
  Card,
  CardContent,
  CardHeader,
  CardTitle,
} from '@/components/ui/card'
import { SegmentedControl } from '@/components/ui/segmented-control'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import type {
  OverviewStatsBucket,
  OverviewStatsSnapshot,
} from '@/contracts/console'
import { usePrefersReducedMotion } from '@/hooks/useMediaQuery'
import type { AccountChannel, AccountEffectiveStatus } from '@/lib/routes'
import { cn } from '@/lib/utils'
import { getChannelColor } from './channelColors'
import {
  formatDurationMs,
  formatRatePercent,
  formatStatsChannelLabel,
  formatStatsModelLabel,
  formatUtc8DateTime,
  formatUtc8WindowBoundary,
  getCoverageBadgeMeta,
  getStatsModelColor,
  isRetainedAccountChannel,
} from './overviewFormat'

export type DerivedTrendView =
  | 'calls'
  | 'success_rate'
  | 'avg_duration'
  | 'channels'
  | 'models'

export type DerivedChartShape = 'area' | 'bar'
type BreakdownMode = 'models' | 'channels'

export interface DerivedOverviewChartsProps {
  stats: OverviewStatsSnapshot
  channelCatalogMap?: ReadonlyMap<string, string>
  chartShape: DerivedChartShape
  onChartShapeChange: (next: DerivedChartShape) => void
  onDrilldownAccounts?: (params: {
    channel?: AccountChannel
    status?: AccountEffectiveStatus
  }) => void
}

const VIEW_OPTIONS: readonly {
  value: DerivedTrendView
  label: string
}[] = [
  { value: 'calls', label: '调用趋势' },
  { value: 'success_rate', label: '成功率' },
  { value: 'avg_duration', label: '平均耗时' },
  { value: 'channels', label: '分渠道' },
  { value: 'models', label: '模型分布' },
]

const SHAPE_OPTIONS: readonly {
  value: DerivedChartShape
  label: string
  icon: typeof TrendingUp
}[] = [
  { value: 'area', label: '面积图', icon: TrendingUp },
  { value: 'bar', label: '柱状图', icon: BarChart3 },
]

const BREAKDOWN_OPTIONS: readonly {
  value: BreakdownMode
  label: string
}[] = [
  { value: 'models', label: '模型' },
  { value: 'channels', label: '渠道' },
]

const VIEW_TITLES: Record<DerivedTrendView, string> = {
  calls: '调用趋势',
  success_rate: '成功率趋势',
  avg_duration: '平均响应时间',
  channels: '分渠道趋势',
  models: '模型请求分布',
}

interface ChannelSeriesMeta {
  dataKey: string
  channelKey: string
  present: boolean
  label: string
  color: string
  total: number
}

interface ModelSeriesMeta {
  dataKey: string
  label: string
  present: boolean
  isOther: boolean
  color: string
  total: number
}

interface ChartDatum {
  label: string
  bucket: OverviewStatsBucket
  success: number | null
  failed: number | null
  limited: number | null
  unknown: number | null
  successRate: number | null
  avgDurationMs: number | null
  [dynamicKey: string]: unknown
}

function DerivedChartTooltip({
  active,
  payload,
  view,
  hasUnknownStatus,
  channelSeries,
  modelSeries,
}: {
  active?: boolean
  payload?: ReadonlyArray<{ payload?: ChartDatum }>
  view: DerivedTrendView
  hasUnknownStatus: boolean
  channelSeries: readonly ChannelSeriesMeta[]
  modelSeries: readonly ModelSeriesMeta[]
}) {
  if (!active || !payload || payload.length === 0) return null
  const datum = payload[0]?.payload
  if (!datum) return null
  const { bucket } = datum
  const windowLabel = `${formatUtc8DateTime(bucket.start)} – ${formatUtc8DateTime(bucket.endExclusive).slice(11)}`

  if (!bucket.covered) {
    return (
      <div className="min-w-[186px] rounded-xl border border-[var(--status-limited-border)] bg-[var(--popover)] px-3 py-2 text-[12px] text-[var(--foreground)] shadow-[var(--shadow-md)]">
        <div className="mb-1 font-medium num-tabular">{bucket.label}</div>
        <div className="text-[11px] text-[var(--muted-foreground)] num-tabular">
          {windowLabel}
        </div>
        <div className="mt-1.5 font-medium text-[var(--status-limited)]">
          未覆盖时段（已断开，不计为 0）
        </div>
      </div>
    )
  }

  return (
    <div className="min-w-[188px] rounded-xl border border-[var(--border-strong)] bg-[var(--popover)] px-3 py-2 text-[12px] text-[var(--foreground)] shadow-[var(--shadow-md)]">
      <div className="font-medium text-[var(--foreground)] num-tabular">
        {bucket.label}
      </div>
      <div className="mb-1.5 text-[11px] text-[var(--subtle-foreground)] num-tabular">
        {windowLabel}
      </div>

      {view === 'calls' && (
        <div className="space-y-1">
          <div className="flex items-center justify-between gap-4">
            <span className="inline-flex items-center gap-1.5 text-[var(--muted-foreground)]">
              <span
                className="h-2 w-2 rounded-full"
                style={{ backgroundColor: 'var(--chart-2)' }}
              />
              成功
            </span>
            <span className="font-semibold num-tabular">
              {bucket.success.toLocaleString('zh-CN')} 次
            </span>
          </div>
          <div className="flex items-center justify-between gap-4">
            <span className="inline-flex items-center gap-1.5 text-[var(--muted-foreground)]">
              <span
                className="h-2 w-2 rounded-full"
                style={{ backgroundColor: 'var(--chart-3)' }}
              />
              失败
            </span>
            <span className="font-semibold num-tabular">
              {bucket.failed.toLocaleString('zh-CN')} 次
            </span>
          </div>
          <div className="flex items-center justify-between gap-4">
            <span className="inline-flex items-center gap-1.5 text-[var(--muted-foreground)]">
              <span
                className="h-2 w-2 rounded-full"
                style={{ backgroundColor: 'var(--chart-5)' }}
              />
              限流
            </span>
            <span className="font-semibold num-tabular">
              {bucket.limited.toLocaleString('zh-CN')} 次
            </span>
          </div>
          {hasUnknownStatus && (
            <div className="flex items-center justify-between gap-4">
              <span className="inline-flex items-center gap-1.5 text-[var(--muted-foreground)]">
                <span
                  className="h-2 w-2 rounded-full"
                  style={{ backgroundColor: 'var(--status-disabled-bar)' }}
                />
                未知状态
              </span>
              <span className="font-semibold num-tabular">
                {bucket.unknown.toLocaleString('zh-CN')} 次
              </span>
            </div>
          )}
          <div className="mt-1 flex items-center justify-between gap-4 border-t border-[var(--border)] pt-1">
            <span className="text-[var(--muted-foreground)]">时段合计</span>
            <span className="font-semibold num-tabular">
              {bucket.total.toLocaleString('zh-CN')} 次
            </span>
          </div>
        </div>
      )}

      {view === 'success_rate' && (
        <div className="space-y-1">
          {bucket.total === 0 || bucket.successRate === null ? (
            <div className="text-[var(--muted-foreground)]">
              该时段无已记录调用（成功率 —）
            </div>
          ) : (
            <>
              <div className="flex items-center justify-between gap-4">
                <span className="text-[var(--muted-foreground)]">成功率</span>
                <span className="font-semibold text-[var(--status-normal)] num-tabular">
                  {bucket.successRate.toFixed(1)}%
                </span>
              </div>
              <div className="flex items-center justify-between gap-4 text-[11.5px] text-[var(--muted-foreground)]">
                <span>成功 / 总计</span>
                <span className="num-tabular">
                  {bucket.success.toLocaleString('zh-CN')} /{' '}
                  {bucket.total.toLocaleString('zh-CN')}
                </span>
              </div>
            </>
          )}
        </div>
      )}

      {view === 'avg_duration' && (
        <div className="space-y-1">
          {bucket.durationSampleCount === 0 || bucket.avgDurationMs === null ? (
            <div className="text-[var(--muted-foreground)]">
              该时段无有效耗时样本（—）
            </div>
          ) : (
            <>
              <div className="flex items-center justify-between gap-4">
                <span className="text-[var(--muted-foreground)]">平均耗时</span>
                <span className="font-semibold num-tabular">
                  {formatDurationMs(
                    bucket.avgDurationMs,
                    bucket.durationSampleCount,
                  )}
                </span>
              </div>
              <div className="flex items-center justify-between gap-4 text-[11.5px] text-[var(--muted-foreground)]">
                <span>有效样本</span>
                <span className="num-tabular">
                  {bucket.durationSampleCount.toLocaleString('zh-CN')} 条
                </span>
              </div>
            </>
          )}
        </div>
      )}

      {view === 'channels' && (
        <div className="space-y-1">
          {channelSeries.map((series) => {
            const val = bucket.byChannel[series.channelKey] ?? 0
            return (
              <div
                key={series.dataKey}
                className="flex items-center justify-between gap-4"
              >
                <span className="inline-flex items-center gap-1.5 text-[var(--muted-foreground)]">
                  <span
                    className="h-2 w-2 rounded-full"
                    style={{ backgroundColor: series.color }}
                  />
                  {series.label}
                </span>
                <span className="font-semibold num-tabular">
                  {val.toLocaleString('zh-CN')} 次
                </span>
              </div>
            )
          })}
          <div className="mt-1 flex items-center justify-between gap-4 border-t border-[var(--border)] pt-1">
            <span className="text-[var(--muted-foreground)]">时段合计</span>
            <span className="font-semibold num-tabular">
              {bucket.total.toLocaleString('zh-CN')} 次
            </span>
          </div>
        </div>
      )}

      {view === 'models' && (
        <div className="space-y-1">
          {modelSeries.map((series) => {
            const val = Number(datum[series.dataKey] ?? 0)
            return (
              <div
                key={series.dataKey}
                className="flex items-center justify-between gap-4"
              >
                <span className="inline-flex min-w-0 items-center gap-1.5 text-[var(--muted-foreground)]">
                  <span
                    className="h-2 w-2 shrink-0 rounded-full"
                    style={{ backgroundColor: series.color }}
                  />
                  <span className="max-w-[140px] truncate">{series.label}</span>
                </span>
                <span className="font-semibold num-tabular">
                  {val.toLocaleString('zh-CN')} 次
                </span>
              </div>
            )
          })}
          <div className="mt-1 flex items-center justify-between gap-4 border-t border-[var(--border)] pt-1">
            <span className="text-[var(--muted-foreground)]">时段合计</span>
            <span className="font-semibold num-tabular">
              {bucket.total.toLocaleString('zh-CN')} 次
            </span>
          </div>
        </div>
      )}
    </div>
  )
}

interface DonutSegment {
  key: string
  label: string
  value: number
  sharePercent: number
  color: string
}

/**
 * 紧凑高对比 SVG 圆环占比图：支持悬停扇区与下方排行明细双向联动高亮。
 */
function DonutShareRing({
  segments,
  hoveredKey,
  onHover,
  centerValue,
  centerLabel,
  ariaLabel,
}: {
  segments: readonly DonutSegment[]
  hoveredKey: string | null
  onHover: (key: string | null) => void
  centerValue: string
  centerLabel: string
  ariaLabel: string
}) {
  const radius = 34
  const circumference = 2 * Math.PI * radius
  const total = segments.reduce((sum, seg) => sum + Math.max(seg.value, 0), 0)
  const hoveredSeg = hoveredKey
    ? segments.find((seg) => seg.key === hoveredKey)
    : undefined

  const arcs = useMemo(() => {
    if (total <= 0) return []
    let accRatio = 0
    return segments.map((seg) => {
      const ratio = Math.max(seg.value, 0) / total
      const dashLen = ratio * circumference
      const gap = segments.length > 1 ? Math.min(1.6, dashLen * 0.25) : 0
      const visibleLen = Math.max(0.8, dashLen - gap)
      const dashOffset = -accRatio * circumference
      accRatio += ratio
      return {
        ...seg,
        visibleLen,
        dashOffset,
      }
    })
  }, [segments, total, circumference])

  return (
    <div
      className="relative flex size-[88px] shrink-0 items-center justify-center"
      role="img"
      aria-label={ariaLabel}
    >
      <svg
        viewBox="0 0 88 88"
        className="size-[88px] -rotate-90 overflow-visible"
        aria-hidden="true"
      >
        <circle
          cx="44"
          cy="44"
          r={radius}
          fill="none"
          stroke="var(--elevated)"
          strokeWidth="10"
        />
        {arcs.map((arc) => {
          const isHovered = hoveredKey === arc.key
          const dimmed = hoveredKey !== null && !isHovered
          return (
            <circle
              key={arc.key}
              cx="44"
              cy="44"
              r={radius}
              fill="none"
              stroke={arc.color}
              strokeWidth={isHovered ? 12 : 10}
              strokeDasharray={`${arc.visibleLen} ${circumference}`}
              strokeDashoffset={arc.dashOffset}
              strokeLinecap="butt"
              className="cursor-pointer transition-all duration-150"
              style={{ opacity: dimmed ? 0.3 : 1 }}
              onMouseEnter={() => onHover(arc.key)}
              onMouseLeave={() => onHover(null)}
            >
              <title>{`${arc.label}：${arc.value.toLocaleString('zh-CN')} 次（${arc.sharePercent.toFixed(1)}%）`}</title>
            </circle>
          )
        })}
      </svg>
      <div className="pointer-events-none absolute inset-0 flex flex-col items-center justify-center text-center num-tabular">
        <span className="text-[14px] leading-none font-semibold tracking-tight text-[var(--foreground)]">
          {hoveredSeg ? `${hoveredSeg.sharePercent.toFixed(1)}%` : centerValue}
        </span>
        <span className="mt-1 max-w-[56px] truncate text-[10px] leading-none text-[var(--muted-foreground)]">
          {hoveredSeg ? hoveredSeg.label : centerLabel}
        </span>
      </div>
    </div>
  )
}

function getSuccessRateToneClass(rate: number | null): string {
  if (rate === null) return 'text-[var(--subtle-foreground)]'
  if (rate >= 90) return 'text-[var(--status-normal)]'
  if (rate >= 80) return 'text-[var(--status-limited)]'
  return 'text-[var(--status-abnormal)]'
}

export function DerivedOverviewCharts({
  stats,
  channelCatalogMap,
  chartShape,
  onChartShapeChange,
  onDrilldownAccounts,
}: DerivedOverviewChartsProps) {
  const prefersReducedMotion = usePrefersReducedMotion()
  const [view, setView] = useState<DerivedTrendView>('calls')
  const [breakdownMode, setBreakdownMode] = useState<BreakdownMode>('models')
  const [hoveredKey, setHoveredKey] = useState<string | null>(null)
  const [solo, setSolo] = useState<string | null>(null)
  const gradientPrefix = useId().replace(/:/g, '')

  const { buckets, totals, coverage, channels, models, modelSeries } = stats
  const uncoveredCount = useMemo(
    () => buckets.filter((b) => !b.covered).length,
    [buckets],
  )
  const isInvalidated = coverage.status === 'invalidated'
  const allUncovered =
    isInvalidated || (buckets.length > 0 && uncoveredCount === buckets.length)
  const hasPartialCoverageBanner =
    uncoveredCount > 0 || !coverage.complete || coverage.status !== 'ready'
  const hasUnknownStatus = totals.unknown > 0

  const channelSeries = useMemo<ChannelSeriesMeta[]>(() => {
    const out: ChannelSeriesMeta[] = []
    const seen = new Set<string>()
    channels.forEach((ch, idx) => {
      const key = ch.present ? ch.channelId.trim() : ''
      if (seen.has(key)) return
      seen.add(key)
      out.push({
        dataKey: `ch_${idx}`,
        channelKey: key,
        present: ch.present,
        label: formatStatsChannelLabel(ch, channelCatalogMap),
        color: ch.present
          ? getChannelColor(ch.channelId, idx)
          : 'var(--status-disabled-bar)',
        total: ch.total,
      })
    })
    return out
  }, [channels, channelCatalogMap])

  const normalizedModelSeries = useMemo<ModelSeriesMeta[]>(
    () =>
      modelSeries.map((s, idx) => ({
        dataKey: `m_${idx}`,
        label: formatStatsModelLabel(s),
        present: s.present,
        isOther: s.isOther,
        color: getStatsModelColor(s, idx),
        total: s.total,
      })),
    [modelSeries],
  )

  // 严格将未覆盖桶（covered===false）、空调用桶（成功率）与零耗时样本桶（平均耗时）映射为 null，杜绝绘制假 0。
  const chartData = useMemo<ChartDatum[]>(() => {
    return buckets.map((bucket, bi) => {
      const covered = bucket.covered
      const datum: ChartDatum = {
        label: bucket.label,
        bucket,
        success: covered ? bucket.success : null,
        failed: covered ? bucket.failed : null,
        limited: covered ? bucket.limited : null,
        unknown: covered ? bucket.unknown : null,
        successRate:
          covered && bucket.total > 0 && bucket.successRate !== null
            ? bucket.successRate
            : null,
        avgDurationMs:
          covered &&
          bucket.durationSampleCount > 0 &&
          bucket.avgDurationMs !== null
            ? bucket.avgDurationMs
            : null,
      }
      for (const ch of channelSeries) {
        datum[ch.dataKey] = covered ? (bucket.byChannel[ch.channelKey] ?? 0) : null
      }
      for (let si = 0; si < modelSeries.length; si += 1) {
        const series = modelSeries[si]!
        datum[`m_${si}`] = covered ? (series.points[bi] ?? 0) : null
      }
      return datum
    })
  }, [buckets, channelSeries, modelSeries])

  const hasSuccessRatePoint = useMemo(
    () => chartData.some((d) => d.successRate !== null),
    [chartData],
  )
  const hasDurationPoint = useMemo(
    () => chartData.some((d) => d.avgDurationMs !== null),
    [chartData],
  )

  const activeSolo = useMemo(() => {
    if (!solo) return null
    if (view === 'calls') {
      return ['success', 'failed', 'limited', 'unknown'].includes(solo)
        ? solo
        : null
    }
    if (view === 'channels') {
      return channelSeries.some((s) => s.dataKey === solo) ? solo : null
    }
    if (view === 'models') {
      return normalizedModelSeries.some((s) => s.dataKey === solo) ? solo : null
    }
    return null
  }, [solo, view, channelSeries, normalizedModelSeries])

  const showDots = buckets.length <= 31
  const pointDot = showDots
    ? { r: 2.5, fill: 'var(--card)', strokeWidth: 1.75 }
    : false
  const coverageBadge = getCoverageBadgeMeta(coverage)

  const topModel = models[0]
  const topChannel = channels[0]
  const hasOtherModel = models.some((m) => m.isOther)
  const namedChannelCount = channels.filter((c) => c.present && c.total > 0).length

  const emptyChartState: { title: string; description?: string } | null = (() => {
    if (allUncovered) {
      return isInvalidated
        ? {
            title: '历史统计正在重建',
            description: coverage.notice || '重建完成后将自动展示趋势曲线。',
          }
        : {
            title: '所选区间尚在回填中',
            description: coverage.notice || '未覆盖时段已留白，待回填后展示。',
          }
    }
    if (buckets.length === 0) {
      return { title: '当前区间暂无趋势数据' }
    }
    if (view === 'success_rate' && !hasSuccessRatePoint) {
      return {
        title: '当前区间暂无调用记录',
        description: '暂无有效成功率样本。',
      }
    }
    if (view === 'avg_duration' && !hasDurationPoint) {
      return {
        title: '当前区间暂无耗时样本',
        description: '暂无可统计的响应耗时数据。',
      }
    }
    if (view === 'channels' && channelSeries.length === 0) {
      return { title: '当前区间暂无渠道调用数据' }
    }
    if (view === 'models' && normalizedModelSeries.length === 0) {
      return { title: '当前区间暂无模型调用数据' }
    }
    return null
  })()

  const chartAriaLabel = (() => {
    const modeLabel = chartShape === 'bar' ? '柱状图' : '面积图'
    if (view === 'calls') {
      return `${stats.chartRangeLabel}调用趋势${modeLabel}，已记录 ${totals.total} 次，成功 ${totals.success} 次，失败 ${totals.failed} 次，限流 ${totals.limited} 次`
    }
    if (view === 'success_rate') {
      return `${stats.chartRangeLabel}成功率趋势图，区间加权成功率 ${formatRatePercent(totals.successRate)}`
    }
    if (view === 'avg_duration') {
      return `${stats.chartRangeLabel}平均响应时间趋势图，区间加权均耗 ${formatDurationMs(totals.avgDurationMs, totals.durationSampleCount)}`
    }
    if (view === 'channels') {
      return `${stats.chartRangeLabel}分渠道调用趋势${modeLabel}，覆盖 ${channelSeries.length} 个渠道维度`
    }
    return `${stats.chartRangeLabel}模型请求分布${modeLabel}，覆盖 ${normalizedModelSeries.length} 条模型序列`
  })()

  const coveredBoundaryText =
    coverage.coveredFrom && coverage.coveredToExclusive
      ? formatUtc8WindowBoundary(
          coverage.coveredFrom,
          coverage.coveredToExclusive,
        )
      : null

  return (
    <section
      aria-label="调用趋势与模型占比"
      className="grid grid-cols-1 gap-[12px] lg:grid-cols-12"
    >
      {/* 左卡（8 列）：分析趋势图（卡头同行对齐，窄屏优雅折行） */}
      <Card className="flex min-w-0 flex-col lg:col-span-8">
        <CardHeader className="flex min-h-[50px] flex-row flex-wrap items-center justify-between gap-x-3 gap-y-2 px-4 pt-3 pb-2">
          <div className="flex min-w-0 flex-wrap items-baseline gap-2.5">
            <CardTitle className="text-section-title">
              {VIEW_TITLES[view]}
            </CardTitle>
            <span className="font-sans text-[12px] text-[var(--muted-foreground)] tabular-nums">
              {stats.chartRangeLabel} · {totals.total.toLocaleString('zh-CN')} 次
            </span>
          </div>

          <div className="ml-auto flex shrink-0 flex-wrap items-center gap-2">
            <Select
              value={view}
              onValueChange={(next) => {
                setView(next as DerivedTrendView)
                setSolo(null)
              }}
            >
              <SelectTrigger
                size="sm"
                aria-label="趋势分析维度"
                className="h-[30px] min-w-[6.5rem] rounded-lg px-2.5 text-[12px]"
              >
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {VIEW_OPTIONS.map((option) => (
                  <SelectItem key={option.value} value={option.value}>
                    {option.label}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
            <SegmentedControl
              value={chartShape}
              onValueChange={onChartShapeChange}
              options={SHAPE_OPTIONS}
              ariaLabel="调用趋势图表样式"
              size="xs"
            />
          </div>
        </CardHeader>

        <CardContent className="flex flex-1 flex-col justify-between gap-2 px-4 pt-1 pb-3">
          {hasPartialCoverageBanner && (
            <div
              role="status"
              className="flex flex-wrap items-center gap-x-2 gap-y-1 rounded-lg border border-[var(--border)] bg-[var(--background)]/75 px-3 py-1.5 text-[11.5px] text-[var(--muted-foreground)] num-tabular"
            >
              <span className="font-medium text-[var(--foreground)]">
                {coverageBadge.label}
              </span>
              <span>
                {uncoveredCount > 0
                  ? `${uncoveredCount}/${buckets.length} 个未覆盖时段已自动留白`
                  : coverage.notice || '当前区间尚未完全覆盖'}
                {coveredBoundaryText ? ` · 已覆盖 ${coveredBoundaryText}` : ''}
              </span>
            </div>
          )}

          {emptyChartState ? (
            <EmptyState
              slot="chart-empty-state"
              variant="table"
              tone="neutral"
              icon={<BarChart3 strokeWidth={1.75} />}
              title={emptyChartState.title}
              description={emptyChartState.description}
              className="min-h-[224px] py-6"
            />
          ) : (
            <div
              className="h-[224px] w-full min-w-0 num-tabular"
              role="img"
              aria-label={chartAriaLabel}
            >
              <ResponsiveContainer
                width="100%"
                height={224}
                minWidth={0}
                initialDimension={{ width: 640, height: 224 }}
              >
                {view === 'calls' && chartShape === 'bar' ? (
                  <BarChart
                    data={chartData}
                    margin={{ top: 10, right: 8, left: -12, bottom: 0 }}
                    barGap={2}
                  >
                    <CartesianGrid
                      strokeDasharray="3 3"
                      stroke="var(--chart-grid)"
                      vertical={false}
                    />
                    <XAxis
                      dataKey="label"
                      tick={{ fontSize: 11, fill: 'var(--muted-foreground)' }}
                      tickLine={false}
                      axisLine={{ stroke: 'var(--border)' }}
                      interval="preserveStartEnd"
                    />
                    <YAxis
                      tick={{ fontSize: 11, fill: 'var(--muted-foreground)' }}
                      tickLine={false}
                      axisLine={false}
                      width={46}
                    />
                    <Tooltip
                      includeHidden
                      content={(props) => (
                        <DerivedChartTooltip
                          {...props}
                          view="calls"
                          hasUnknownStatus={hasUnknownStatus}
                          channelSeries={channelSeries}
                          modelSeries={normalizedModelSeries}
                        />
                      )}
                      cursor={{ fill: 'var(--hover)', opacity: 0.65 }}
                    />
                    <Bar
                      hide={activeSolo !== null && activeSolo !== 'success'}
                      dataKey="success"
                      stackId="calls"
                      name="成功"
                      fill="var(--chart-2)"
                      maxBarSize={24}
                      isAnimationActive={!prefersReducedMotion}
                      animationDuration={300}
                    />
                    <Bar
                      hide={activeSolo !== null && activeSolo !== 'failed'}
                      dataKey="failed"
                      stackId="calls"
                      name="失败"
                      fill="var(--chart-3)"
                      maxBarSize={24}
                      isAnimationActive={!prefersReducedMotion}
                      animationDuration={300}
                    />
                    <Bar
                      hide={activeSolo !== null && activeSolo !== 'limited'}
                      dataKey="limited"
                      stackId="calls"
                      name="限流"
                      fill="var(--chart-5)"
                      maxBarSize={24}
                      isAnimationActive={!prefersReducedMotion}
                      animationDuration={300}
                    />
                    {hasUnknownStatus && (
                      <Bar
                        hide={activeSolo !== null && activeSolo !== 'unknown'}
                        dataKey="unknown"
                        stackId="calls"
                        name="未知状态"
                        fill="var(--status-disabled-bar)"
                        maxBarSize={24}
                        isAnimationActive={!prefersReducedMotion}
                        animationDuration={300}
                      />
                    )}
                  </BarChart>
                ) : view === 'calls' ? (
                  <AreaChart
                    data={chartData}
                    margin={{ top: 10, right: 8, left: -12, bottom: 0 }}
                  >
                    <defs>
                      <linearGradient
                        id={`${gradientPrefix}-success`}
                        x1="0"
                        y1="0"
                        x2="0"
                        y2="1"
                      >
                        <stop
                          offset="5%"
                          stopColor="var(--chart-2)"
                          stopOpacity={0.24}
                        />
                        <stop
                          offset="95%"
                          stopColor="var(--chart-2)"
                          stopOpacity={0.01}
                        />
                      </linearGradient>
                      <linearGradient
                        id={`${gradientPrefix}-failed`}
                        x1="0"
                        y1="0"
                        x2="0"
                        y2="1"
                      >
                        <stop
                          offset="5%"
                          stopColor="var(--chart-3)"
                          stopOpacity={0.18}
                        />
                        <stop
                          offset="95%"
                          stopColor="var(--chart-3)"
                          stopOpacity={0.01}
                        />
                      </linearGradient>
                      <linearGradient
                        id={`${gradientPrefix}-limited`}
                        x1="0"
                        y1="0"
                        x2="0"
                        y2="1"
                      >
                        <stop
                          offset="5%"
                          stopColor="var(--chart-5)"
                          stopOpacity={0.18}
                        />
                        <stop
                          offset="95%"
                          stopColor="var(--chart-5)"
                          stopOpacity={0.01}
                        />
                      </linearGradient>
                    </defs>
                    <CartesianGrid
                      strokeDasharray="3 3"
                      stroke="var(--chart-grid)"
                      vertical={false}
                    />
                    <XAxis
                      dataKey="label"
                      tick={{ fontSize: 11, fill: 'var(--muted-foreground)' }}
                      tickLine={false}
                      axisLine={{ stroke: 'var(--border)' }}
                      interval="preserveStartEnd"
                    />
                    <YAxis
                      tick={{ fontSize: 11, fill: 'var(--muted-foreground)' }}
                      tickLine={false}
                      axisLine={false}
                      width={46}
                    />
                    <Tooltip
                      includeHidden
                      content={(props) => (
                        <DerivedChartTooltip
                          {...props}
                          view="calls"
                          hasUnknownStatus={hasUnknownStatus}
                          channelSeries={channelSeries}
                          modelSeries={normalizedModelSeries}
                        />
                      )}
                      cursor={{
                        stroke: 'var(--border-strong)',
                        strokeDasharray: '3 3',
                      }}
                    />
                    <Area
                      type="monotone"
                      connectNulls={false}
                      hide={activeSolo !== null && activeSolo !== 'success'}
                      dataKey="success"
                      name="成功"
                      stroke="var(--chart-2)"
                      strokeWidth={2}
                      fill={`url(#${gradientPrefix}-success)`}
                      dot={pointDot}
                      activeDot={{ r: 4.5, strokeWidth: 2, fill: 'var(--chart-2)' }}
                      isAnimationActive={!prefersReducedMotion}
                      animationDuration={300}
                    />
                    <Area
                      type="monotone"
                      connectNulls={false}
                      hide={activeSolo !== null && activeSolo !== 'failed'}
                      dataKey="failed"
                      name="失败"
                      stroke="var(--chart-3)"
                      strokeWidth={1.75}
                      strokeDasharray="5 4"
                      fill={`url(#${gradientPrefix}-failed)`}
                      dot={pointDot}
                      activeDot={{ r: 4.5, strokeWidth: 2, fill: 'var(--chart-3)' }}
                      isAnimationActive={!prefersReducedMotion}
                      animationDuration={300}
                    />
                    <Area
                      type="monotone"
                      connectNulls={false}
                      hide={activeSolo !== null && activeSolo !== 'limited'}
                      dataKey="limited"
                      name="限流"
                      stroke="var(--chart-5)"
                      strokeWidth={1.75}
                      fill={`url(#${gradientPrefix}-limited)`}
                      dot={pointDot}
                      activeDot={{ r: 4.5, strokeWidth: 2, fill: 'var(--chart-5)' }}
                      isAnimationActive={!prefersReducedMotion}
                      animationDuration={300}
                    />
                    {hasUnknownStatus && (
                      <Area
                        type="monotone"
                        connectNulls={false}
                        hide={activeSolo !== null && activeSolo !== 'unknown'}
                        dataKey="unknown"
                        name="未知状态"
                        stroke="var(--status-disabled-bar)"
                        strokeWidth={1.5}
                        fill="transparent"
                        dot={pointDot}
                        isAnimationActive={!prefersReducedMotion}
                        animationDuration={300}
                      />
                    )}
                  </AreaChart>
                ) : view === 'success_rate' && chartShape === 'bar' ? (
                  <BarChart
                    data={chartData}
                    margin={{ top: 10, right: 8, left: -10, bottom: 0 }}
                  >
                    <CartesianGrid
                      strokeDasharray="3 3"
                      stroke="var(--chart-grid)"
                      vertical={false}
                    />
                    <XAxis
                      dataKey="label"
                      tick={{ fontSize: 11, fill: 'var(--muted-foreground)' }}
                      tickLine={false}
                      axisLine={{ stroke: 'var(--border)' }}
                      interval="preserveStartEnd"
                    />
                    <YAxis
                      domain={[0, 100]}
                      tickFormatter={(v) => `${v}%`}
                      tick={{ fontSize: 11, fill: 'var(--muted-foreground)' }}
                      tickLine={false}
                      axisLine={false}
                      width={48}
                    />
                    <Tooltip
                      includeHidden
                      content={(props) => (
                        <DerivedChartTooltip
                          {...props}
                          view="success_rate"
                          hasUnknownStatus={hasUnknownStatus}
                          channelSeries={channelSeries}
                          modelSeries={normalizedModelSeries}
                        />
                      )}
                      cursor={{ fill: 'var(--hover)', opacity: 0.65 }}
                    />
                    <Bar
                      dataKey="successRate"
                      name="成功率"
                      fill="var(--chart-2)"
                      radius={[4, 4, 0, 0]}
                      maxBarSize={24}
                      isAnimationActive={!prefersReducedMotion}
                      animationDuration={300}
                    />
                  </BarChart>
                ) : view === 'success_rate' ? (
                  <AreaChart
                    data={chartData}
                    margin={{ top: 10, right: 8, left: -10, bottom: 0 }}
                  >
                    <defs>
                      <linearGradient
                        id={`${gradientPrefix}-rate`}
                        x1="0"
                        y1="0"
                        x2="0"
                        y2="1"
                      >
                        <stop
                          offset="5%"
                          stopColor="var(--chart-2)"
                          stopOpacity={0.22}
                        />
                        <stop
                          offset="95%"
                          stopColor="var(--chart-2)"
                          stopOpacity={0.01}
                        />
                      </linearGradient>
                    </defs>
                    <CartesianGrid
                      strokeDasharray="3 3"
                      stroke="var(--chart-grid)"
                      vertical={false}
                    />
                    <XAxis
                      dataKey="label"
                      tick={{ fontSize: 11, fill: 'var(--muted-foreground)' }}
                      tickLine={false}
                      axisLine={{ stroke: 'var(--border)' }}
                      interval="preserveStartEnd"
                    />
                    <YAxis
                      domain={[0, 100]}
                      tickFormatter={(v) => `${v}%`}
                      tick={{ fontSize: 11, fill: 'var(--muted-foreground)' }}
                      tickLine={false}
                      axisLine={false}
                      width={48}
                    />
                    <Tooltip
                      includeHidden
                      content={(props) => (
                        <DerivedChartTooltip
                          {...props}
                          view="success_rate"
                          hasUnknownStatus={hasUnknownStatus}
                          channelSeries={channelSeries}
                          modelSeries={normalizedModelSeries}
                        />
                      )}
                      cursor={{
                        stroke: 'var(--border-strong)',
                        strokeDasharray: '3 3',
                      }}
                    />
                    <Area
                      type="monotone"
                      connectNulls={false}
                      dataKey="successRate"
                      name="成功率"
                      stroke="var(--chart-2)"
                      strokeWidth={2}
                      fill={`url(#${gradientPrefix}-rate)`}
                      dot={pointDot}
                      activeDot={{ r: 4.5, strokeWidth: 2, fill: 'var(--chart-2)' }}
                      isAnimationActive={!prefersReducedMotion}
                      animationDuration={300}
                    />
                  </AreaChart>
                ) : view === 'avg_duration' && chartShape === 'bar' ? (
                  <BarChart
                    data={chartData}
                    margin={{ top: 10, right: 8, left: -4, bottom: 0 }}
                  >
                    <CartesianGrid
                      strokeDasharray="3 3"
                      stroke="var(--chart-grid)"
                      vertical={false}
                    />
                    <XAxis
                      dataKey="label"
                      tick={{ fontSize: 11, fill: 'var(--muted-foreground)' }}
                      tickLine={false}
                      axisLine={{ stroke: 'var(--border)' }}
                      interval="preserveStartEnd"
                    />
                    <YAxis
                      tickFormatter={(v: number) => formatDurationMs(v)}
                      tick={{ fontSize: 11, fill: 'var(--muted-foreground)' }}
                      tickLine={false}
                      axisLine={false}
                      width={54}
                    />
                    <Tooltip
                      includeHidden
                      content={(props) => (
                        <DerivedChartTooltip
                          {...props}
                          view="avg_duration"
                          hasUnknownStatus={hasUnknownStatus}
                          channelSeries={channelSeries}
                          modelSeries={normalizedModelSeries}
                        />
                      )}
                      cursor={{ fill: 'var(--hover)', opacity: 0.65 }}
                    />
                    <Bar
                      dataKey="avgDurationMs"
                      name="平均耗时"
                      fill="var(--chart-4)"
                      radius={[4, 4, 0, 0]}
                      maxBarSize={24}
                      isAnimationActive={!prefersReducedMotion}
                      animationDuration={300}
                    />
                  </BarChart>
                ) : view === 'avg_duration' ? (
                  <AreaChart
                    data={chartData}
                    margin={{ top: 10, right: 8, left: -4, bottom: 0 }}
                  >
                    <defs>
                      <linearGradient
                        id={`${gradientPrefix}-dur`}
                        x1="0"
                        y1="0"
                        x2="0"
                        y2="1"
                      >
                        <stop
                          offset="5%"
                          stopColor="var(--chart-4)"
                          stopOpacity={0.22}
                        />
                        <stop
                          offset="95%"
                          stopColor="var(--chart-4)"
                          stopOpacity={0.01}
                        />
                      </linearGradient>
                    </defs>
                    <CartesianGrid
                      strokeDasharray="3 3"
                      stroke="var(--chart-grid)"
                      vertical={false}
                    />
                    <XAxis
                      dataKey="label"
                      tick={{ fontSize: 11, fill: 'var(--muted-foreground)' }}
                      tickLine={false}
                      axisLine={{ stroke: 'var(--border)' }}
                      interval="preserveStartEnd"
                    />
                    <YAxis
                      tickFormatter={(v: number) => formatDurationMs(v)}
                      tick={{ fontSize: 11, fill: 'var(--muted-foreground)' }}
                      tickLine={false}
                      axisLine={false}
                      width={54}
                    />
                    <Tooltip
                      includeHidden
                      content={(props) => (
                        <DerivedChartTooltip
                          {...props}
                          view="avg_duration"
                          hasUnknownStatus={hasUnknownStatus}
                          channelSeries={channelSeries}
                          modelSeries={normalizedModelSeries}
                        />
                      )}
                      cursor={{
                        stroke: 'var(--border-strong)',
                        strokeDasharray: '3 3',
                      }}
                    />
                    <Area
                      type="monotone"
                      connectNulls={false}
                      dataKey="avgDurationMs"
                      name="平均耗时"
                      stroke="var(--chart-4)"
                      strokeWidth={2}
                      fill={`url(#${gradientPrefix}-dur)`}
                      dot={pointDot}
                      activeDot={{ r: 4.5, strokeWidth: 2, fill: 'var(--chart-4)' }}
                      isAnimationActive={!prefersReducedMotion}
                      animationDuration={300}
                    />
                  </AreaChart>
                ) : view === 'channels' && chartShape === 'bar' ? (
                  <BarChart
                    data={chartData}
                    margin={{ top: 10, right: 8, left: -12, bottom: 0 }}
                  >
                    <CartesianGrid
                      strokeDasharray="3 3"
                      stroke="var(--chart-grid)"
                      vertical={false}
                    />
                    <XAxis
                      dataKey="label"
                      tick={{ fontSize: 11, fill: 'var(--muted-foreground)' }}
                      tickLine={false}
                      axisLine={{ stroke: 'var(--border)' }}
                      interval="preserveStartEnd"
                    />
                    <YAxis
                      tick={{ fontSize: 11, fill: 'var(--muted-foreground)' }}
                      tickLine={false}
                      axisLine={false}
                      width={46}
                    />
                    <Tooltip
                      includeHidden
                      content={(props) => (
                        <DerivedChartTooltip
                          {...props}
                          view="channels"
                          hasUnknownStatus={hasUnknownStatus}
                          channelSeries={channelSeries}
                          modelSeries={normalizedModelSeries}
                        />
                      )}
                      cursor={{ fill: 'var(--hover)', opacity: 0.65 }}
                    />
                    {channelSeries.map((series) => (
                      <Bar
                        key={series.dataKey}
                        hide={
                          activeSolo !== null && activeSolo !== series.dataKey
                        }
                        dataKey={series.dataKey}
                        stackId="channels"
                        name={series.label}
                        fill={series.color}
                        maxBarSize={24}
                        isAnimationActive={!prefersReducedMotion}
                        animationDuration={300}
                      />
                    ))}
                  </BarChart>
                ) : view === 'channels' ? (
                  <AreaChart
                    data={chartData}
                    margin={{ top: 10, right: 8, left: -12, bottom: 0 }}
                  >
                    <defs>
                      {channelSeries.map((series) => (
                        <linearGradient
                          key={series.dataKey}
                          id={`${gradientPrefix}-${series.dataKey}`}
                          x1="0"
                          y1="0"
                          x2="0"
                          y2="1"
                        >
                          <stop
                            offset="5%"
                            stopColor={series.color}
                            stopOpacity={0.22}
                          />
                          <stop
                            offset="95%"
                            stopColor={series.color}
                            stopOpacity={0.01}
                          />
                        </linearGradient>
                      ))}
                    </defs>
                    <CartesianGrid
                      strokeDasharray="3 3"
                      stroke="var(--chart-grid)"
                      vertical={false}
                    />
                    <XAxis
                      dataKey="label"
                      tick={{ fontSize: 11, fill: 'var(--muted-foreground)' }}
                      tickLine={false}
                      axisLine={{ stroke: 'var(--border)' }}
                      interval="preserveStartEnd"
                    />
                    <YAxis
                      tick={{ fontSize: 11, fill: 'var(--muted-foreground)' }}
                      tickLine={false}
                      axisLine={false}
                      width={46}
                    />
                    <Tooltip
                      includeHidden
                      content={(props) => (
                        <DerivedChartTooltip
                          {...props}
                          view="channels"
                          hasUnknownStatus={hasUnknownStatus}
                          channelSeries={channelSeries}
                          modelSeries={normalizedModelSeries}
                        />
                      )}
                      cursor={{
                        stroke: 'var(--border-strong)',
                        strokeDasharray: '3 3',
                      }}
                    />
                    {channelSeries.map((series) => (
                      <Area
                        key={series.dataKey}
                        type="monotone"
                        connectNulls={false}
                        hide={
                          activeSolo !== null && activeSolo !== series.dataKey
                        }
                        dataKey={series.dataKey}
                        name={series.label}
                        stroke={series.color}
                        strokeWidth={activeSolo === series.dataKey ? 2.4 : 2}
                        fill={`url(#${gradientPrefix}-${series.dataKey})`}
                        dot={pointDot}
                        activeDot={{
                          r: 4.5,
                          strokeWidth: 2,
                          fill: series.color,
                        }}
                        isAnimationActive={!prefersReducedMotion}
                        animationDuration={300}
                      />
                    ))}
                  </AreaChart>
                ) : chartShape === 'bar' ? (
                  <BarChart
                    data={chartData}
                    margin={{ top: 10, right: 8, left: -12, bottom: 0 }}
                  >
                    <CartesianGrid
                      strokeDasharray="3 3"
                      stroke="var(--chart-grid)"
                      vertical={false}
                    />
                    <XAxis
                      dataKey="label"
                      tick={{ fontSize: 11, fill: 'var(--muted-foreground)' }}
                      tickLine={false}
                      axisLine={{ stroke: 'var(--border)' }}
                      interval="preserveStartEnd"
                    />
                    <YAxis
                      tick={{ fontSize: 11, fill: 'var(--muted-foreground)' }}
                      tickLine={false}
                      axisLine={false}
                      width={46}
                    />
                    <Tooltip
                      includeHidden
                      content={(props) => (
                        <DerivedChartTooltip
                          {...props}
                          view="models"
                          hasUnknownStatus={hasUnknownStatus}
                          channelSeries={channelSeries}
                          modelSeries={normalizedModelSeries}
                        />
                      )}
                      cursor={{ fill: 'var(--hover)', opacity: 0.65 }}
                    />
                    {normalizedModelSeries.map((series) => (
                      <Bar
                        key={series.dataKey}
                        hide={
                          activeSolo !== null && activeSolo !== series.dataKey
                        }
                        dataKey={series.dataKey}
                        stackId="models"
                        name={series.label}
                        fill={series.color}
                        maxBarSize={24}
                        isAnimationActive={!prefersReducedMotion}
                        animationDuration={300}
                      />
                    ))}
                  </BarChart>
                ) : (
                  <AreaChart
                    data={chartData}
                    margin={{ top: 10, right: 8, left: -12, bottom: 0 }}
                  >
                    <CartesianGrid
                      strokeDasharray="3 3"
                      stroke="var(--chart-grid)"
                      vertical={false}
                    />
                    <XAxis
                      dataKey="label"
                      tick={{ fontSize: 11, fill: 'var(--muted-foreground)' }}
                      tickLine={false}
                      axisLine={{ stroke: 'var(--border)' }}
                      interval="preserveStartEnd"
                    />
                    <YAxis
                      tick={{ fontSize: 11, fill: 'var(--muted-foreground)' }}
                      tickLine={false}
                      axisLine={false}
                      width={46}
                    />
                    <Tooltip
                      includeHidden
                      content={(props) => (
                        <DerivedChartTooltip
                          {...props}
                          view="models"
                          hasUnknownStatus={hasUnknownStatus}
                          channelSeries={channelSeries}
                          modelSeries={normalizedModelSeries}
                        />
                      )}
                      cursor={{
                        stroke: 'var(--border-strong)',
                        strokeDasharray: '3 3',
                      }}
                    />
                    {normalizedModelSeries.map((series) => (
                      <Area
                        key={series.dataKey}
                        type="monotone"
                        connectNulls={false}
                        stackId={activeSolo ? undefined : 'models'}
                        hide={
                          activeSolo !== null && activeSolo !== series.dataKey
                        }
                        dataKey={series.dataKey}
                        name={series.label}
                        stroke={series.color}
                        strokeWidth={1.75}
                        fill={series.color}
                        fillOpacity={0.22}
                        dot={false}
                        activeDot={{
                          r: 4,
                          strokeWidth: 1.5,
                          fill: series.color,
                        }}
                        isAnimationActive={!prefersReducedMotion}
                        animationDuration={300}
                      />
                    ))}
                  </AreaChart>
                )}
              </ResponsiveContainer>
            </div>
          )}

          {/* 底部居中图例 / 汇总栏 */}
          <div className="flex flex-wrap items-center justify-center gap-1.5 border-t border-[var(--border)]/70 pt-2 text-[12px] num-tabular">
            {view === 'calls' && (
              <>
                {(
                  [
                    {
                      key: 'success',
                      label: '成功',
                      count: totals.success,
                      color: 'var(--chart-2)',
                    },
                    {
                      key: 'failed',
                      label: '失败',
                      count: totals.failed,
                      color: 'var(--chart-3)',
                    },
                    {
                      key: 'limited',
                      label: '限流',
                      count: totals.limited,
                      color: 'var(--chart-5)',
                    },
                    ...(hasUnknownStatus
                      ? [
                          {
                            key: 'unknown',
                            label: '未知',
                            count: totals.unknown,
                            color: 'var(--status-disabled-bar)',
                          },
                        ]
                      : []),
                  ] as const
                ).map((item) => {
                  const selected = activeSolo === item.key
                  return (
                    <button
                      key={item.key}
                      type="button"
                      className={cn(
                        'inline-flex h-6 cursor-pointer items-center gap-1.5 rounded-full border px-2.5 transition-all',
                        selected
                          ? 'border-[var(--border-strong)] bg-[var(--elevated)] font-medium text-[var(--foreground)]'
                          : 'border-transparent text-[var(--muted-foreground)] hover:bg-[var(--hover)] hover:text-[var(--foreground)]',
                        activeSolo && !selected && 'opacity-45',
                      )}
                      aria-pressed={selected}
                      onClick={() => setSolo(selected ? null : item.key)}
                    >
                      <span
                        className="size-2 rounded-full"
                        style={{ backgroundColor: item.color }}
                        aria-hidden="true"
                      />
                      <span>
                        {item.label} {item.count.toLocaleString('zh-CN')}
                      </span>
                    </button>
                  )
                })}
                <span className="hidden text-[11px] text-[var(--subtle-foreground)] sm:inline">
                  {activeSolo ? '· 再次点击恢复全部' : '· 点击图例可单独聚焦'}
                </span>
              </>
            )}

            {view === 'success_rate' && (
              <span className="text-[11.5px] text-[var(--muted-foreground)]">
                区间加权成功率{' '}
                <strong className="font-semibold text-[var(--foreground)]">
                  {formatRatePercent(totals.successRate)}
                </strong>
                （成功 {totals.success.toLocaleString('zh-CN')} / 总{' '}
                {totals.total.toLocaleString('zh-CN')}）· 空调用及未覆盖时段自动断开
              </span>
            )}

            {view === 'avg_duration' && (
              <span className="text-[11.5px] text-[var(--muted-foreground)]">
                区间加权均耗{' '}
                <strong className="font-semibold text-[var(--foreground)]">
                  {formatDurationMs(
                    totals.avgDurationMs,
                    totals.durationSampleCount,
                  )}
                </strong>
                （有效样本 {totals.durationSampleCount.toLocaleString('zh-CN')}{' '}
                条）· 无有效耗时样本段自动断开
              </span>
            )}

            {view === 'channels' &&
              channelSeries.map((series) => {
                const selected = activeSolo === series.dataKey
                return (
                  <button
                    key={series.dataKey}
                    type="button"
                    className={cn(
                      'inline-flex h-6 cursor-pointer items-center gap-1.5 rounded-full border px-2.5 transition-all',
                      selected
                        ? 'border-[var(--border-strong)] bg-[var(--elevated)] font-medium text-[var(--foreground)]'
                        : 'border-transparent text-[var(--muted-foreground)] hover:bg-[var(--hover)] hover:text-[var(--foreground)]',
                      activeSolo && !selected && 'opacity-45',
                    )}
                    aria-pressed={selected}
                    onClick={() => setSolo(selected ? null : series.dataKey)}
                  >
                    <span
                      className="size-2 rounded-full"
                      style={{ backgroundColor: series.color }}
                      aria-hidden="true"
                    />
                    <span>
                      {series.label} {series.total.toLocaleString('zh-CN')}
                    </span>
                  </button>
                )
              })}

            {view === 'models' &&
              normalizedModelSeries.map((series) => {
                const selected = activeSolo === series.dataKey
                return (
                  <button
                    key={series.dataKey}
                    type="button"
                    className={cn(
                      'inline-flex h-6 cursor-pointer items-center gap-1.5 rounded-full border px-2.5 transition-all',
                      selected
                        ? 'border-[var(--border-strong)] bg-[var(--elevated)] font-medium text-[var(--foreground)]'
                        : 'border-transparent text-[var(--muted-foreground)] hover:bg-[var(--hover)] hover:text-[var(--foreground)]',
                      activeSolo && !selected && 'opacity-45',
                    )}
                    aria-pressed={selected}
                    onClick={() => setSolo(selected ? null : series.dataKey)}
                  >
                    <span
                      className="size-2 rounded-full"
                      style={{ backgroundColor: series.color }}
                      aria-hidden="true"
                    />
                    <span className="max-w-[140px] truncate">{series.label}</span>
                    <span>{series.total.toLocaleString('zh-CN')}</span>
                  </button>
                )
              })}
          </div>

          {/* 仅供屏幕阅读器访问的完整时间桶语义明细表 */}
          <div className="sr-only">
            <table>
              <caption>{stats.chartRangeLabel}调用统计时间桶明细</caption>
              <thead>
                <tr>
                  <th>时间桶</th>
                  <th>覆盖状态</th>
                  <th>总调用</th>
                  <th>成功</th>
                  <th>失败</th>
                  <th>限流</th>
                  <th>成功率</th>
                  <th>平均耗时</th>
                </tr>
              </thead>
              <tbody>
                {buckets.map((bucket, idx) => (
                  <tr key={`${bucket.start}-${idx}`}>
                    <td>{bucket.label}</td>
                    <td>{bucket.covered ? '已覆盖' : '未覆盖'}</td>
                    <td>{bucket.covered ? bucket.total : '—'}</td>
                    <td>{bucket.covered ? bucket.success : '—'}</td>
                    <td>{bucket.covered ? bucket.failed : '—'}</td>
                    <td>{bucket.covered ? bucket.limited : '—'}</td>
                    <td>
                      {bucket.covered
                        ? formatRatePercent(bucket.successRate)
                        : '—'}
                    </td>
                    <td>
                      {bucket.covered
                        ? formatDurationMs(
                            bucket.avgDurationMs,
                            bucket.durationSampleCount,
                          )
                        : '—'}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </CardContent>
      </Card>

      {/* 右卡（4 列）：模型 / 渠道占比与聚合排行（卡头同行左右对齐；上半圆环占比 + 下半紧凑排行；空态双轴居中） */}
      <Card className="flex min-w-0 flex-col lg:col-span-4">
        <CardHeader className="flex min-h-[50px] flex-row items-center justify-between gap-2 px-4 pt-3 pb-2">
          <CardTitle className="text-section-title truncate">
            {breakdownMode === 'models' ? '模型调用占比' : '渠道调用占比'}
          </CardTitle>
          <SegmentedControl
            value={breakdownMode}
            onValueChange={(next) => {
              setBreakdownMode(next)
              setHoveredKey(null)
            }}
            options={BREAKDOWN_OPTIONS}
            ariaLabel="占比构成视角"
            size="xs"
            className="shrink-0"
          />
        </CardHeader>

        <CardContent className="flex flex-1 flex-col px-4 pt-1 pb-3.5">
          {allUncovered ? (
            <EmptyState
              slot="chart-empty-state"
              variant="table"
              tone="neutral"
              icon={<PieChart strokeWidth={1.75} />}
              title={isInvalidated ? '历史统计正在重建' : '等待回填覆盖'}
              description="暂无已覆盖统计数据，暂不展示占比构成。"
              className="flex min-h-[224px] flex-1 flex-col items-center justify-center py-6"
            />
          ) : breakdownMode === 'models' ? (
            models.length === 0 ? (
              <EmptyState
                slot="chart-empty-state"
                variant="table"
                tone="neutral"
                icon={<PieChart strokeWidth={1.75} />}
                title="当前区间暂无模型调用记录"
                description={`总已记录调用 ${totals.total.toLocaleString('zh-CN')} 次`}
                className="flex min-h-[224px] flex-1 flex-col items-center justify-center py-6"
              />
            ) : (
              <div className="flex flex-1 flex-col gap-3">
                {/* 上半：圆环占比 + 聚合核心指标 */}
                <div className="flex items-center gap-3.5 pt-0.5 num-tabular">
                  <DonutShareRing
                    segments={models.map((item, idx) => ({
                      key: `${item.present ? 'p' : 'u'}-${item.isOther ? 'o' : 'n'}-${item.model}`,
                      label: formatStatsModelLabel(item),
                      value: item.total,
                      sharePercent: item.sharePercent,
                      color: getStatsModelColor(item, idx),
                    }))}
                    hoveredKey={hoveredKey}
                    onHover={setHoveredKey}
                    centerValue={
                      topModel ? `${topModel.sharePercent.toFixed(1)}%` : '—'
                    }
                    centerLabel="Top 1"
                    ariaLabel={`模型调用占比圆环，展示 ${models.length} 项`}
                  />

                  <div className="min-w-0 flex-1 space-y-1">
                    <div className="flex items-baseline justify-between gap-2">
                      <span className="text-[12px] text-[var(--muted-foreground)]">
                        活跃模型
                      </span>
                      <span className="text-[14px] font-semibold text-[var(--foreground)]">
                        {totals.activeModelCount} 款
                      </span>
                    </div>
                    <div className="flex items-baseline justify-between gap-2 text-[12px]">
                      <span className="text-[var(--muted-foreground)]">
                        整体成功率
                      </span>
                      <span
                        className={cn(
                          'font-medium',
                          getSuccessRateToneClass(
                            totals.total > 0 ? totals.successRate : null,
                          ),
                        )}
                      >
                        {formatRatePercent(
                          totals.total > 0 ? totals.successRate : null,
                        )}
                      </span>
                    </div>
                    <div className="flex items-baseline justify-between gap-2 text-[12px]">
                      <span className="text-[var(--muted-foreground)]">
                        平均耗时
                      </span>
                      <span className="font-medium text-[var(--foreground)]">
                        {formatDurationMs(
                          totals.avgDurationMs,
                          totals.durationSampleCount,
                        )}
                      </span>
                    </div>
                    <p
                      className="truncate pt-0.5 text-[11px] text-[var(--subtle-foreground)]"
                      title={`共 ${totals.total.toLocaleString('zh-CN')} 次（具名 ${totals.namedModelCallsTotal.toLocaleString('zh-CN')}${totals.unnamedModelCallsTotal > 0 ? ` · 未标 ${totals.unnamedModelCallsTotal.toLocaleString('zh-CN')}` : ''}${hasOtherModel ? ' · 含其他模型' : ''}）`}
                    >
                      共 {totals.total.toLocaleString('zh-CN')} 次（具名{' '}
                      {totals.namedModelCallsTotal.toLocaleString('zh-CN')}
                      {totals.unnamedModelCallsTotal > 0
                        ? ` · 未标 ${totals.unnamedModelCallsTotal.toLocaleString('zh-CN')}`
                        : ''}
                      {hasOtherModel ? ' · 含其他模型' : ''}）
                    </p>
                  </div>
                </div>

                {/* 下半：紧凑模型排行明细（排名、调用次数、占比、成功率、平均耗时） */}
                <ul className="console-scroll max-h-[196px] flex-1 divide-y divide-[var(--border)]/60 overflow-y-auto border-t border-[var(--border)]/70 pt-1">
                  {models.map((item, idx) => {
                    const key = `${item.present ? 'p' : 'u'}-${item.isOther ? 'o' : 'n'}-${item.model}`
                    const label = formatStatsModelLabel(item)
                    const color = getStatsModelColor(item, idx)
                    const isSpecial = !item.present || item.isOther
                    const rankText = isSpecial ? '—' : `${idx + 1}`
                    const effectiveRate = item.total > 0 ? item.successRate : null
                    const dimmed = hoveredKey !== null && hoveredKey !== key
                    return (
                      <li key={key}>
                        <div
                          onMouseEnter={() => setHoveredKey(key)}
                          onMouseLeave={() => setHoveredKey(null)}
                          className={cn(
                            'flex w-full items-center justify-between gap-2 rounded-md px-1.5 py-1.5 text-left text-[12px] transition-colors',
                            hoveredKey === key && 'bg-[var(--hover)]',
                            dimmed && 'opacity-45',
                          )}
                        >
                          <div className="min-w-0 flex-1">
                            <div className="flex min-w-0 items-center gap-1.5">
                              <span className="w-4 shrink-0 text-center text-[11px] text-[var(--subtle-foreground)] num-tabular">
                                {rankText}
                              </span>
                              <span
                                className="size-2 shrink-0 rounded-full"
                                style={{ backgroundColor: color }}
                                aria-hidden="true"
                              />
                              {isSpecial ? (
                                <Badge
                                  variant="neutral"
                                  className="h-[18px] px-1.5 text-[10.5px]"
                                >
                                  {label}
                                </Badge>
                              ) : (
                                <span
                                  className="truncate font-mono-tech text-[12px] font-medium text-[var(--foreground)]"
                                  title={label}
                                >
                                  {label}
                                </span>
                              )}
                            </div>
                            <div
                              className="mt-0.5 flex flex-wrap items-center gap-x-2 pl-[26px] text-[11px] text-[var(--muted-foreground)] num-tabular"
                              title={
                                item.total > 0
                                  ? `成功 ${item.success} / 失败 ${item.failed} / 限流 ${item.limited}${item.unknown > 0 ? ` / 未知 ${item.unknown}` : ''}`
                                  : undefined
                              }
                            >
                              <span>
                                成功率{' '}
                                <span
                                  className={cn(
                                    'font-medium',
                                    getSuccessRateToneClass(effectiveRate),
                                  )}
                                >
                                  {formatRatePercent(effectiveRate)}
                                </span>
                              </span>
                              <span>·</span>
                              <span>
                                均耗{' '}
                                {formatDurationMs(
                                  item.avgDurationMs,
                                  item.durationSampleCount,
                                )}
                              </span>
                            </div>
                          </div>
                          <div className="flex shrink-0 flex-col items-end num-tabular">
                            <span className="font-semibold text-[var(--foreground)]">
                              {item.total.toLocaleString('zh-CN')} 次
                            </span>
                            <span className="text-[11px] text-[var(--muted-foreground)]">
                              {item.sharePercent.toFixed(1)}%
                            </span>
                          </div>
                        </div>
                      </li>
                    )
                  })}
                </ul>
              </div>
            )
          ) : channels.length === 0 ? (
            <EmptyState
              slot="chart-empty-state"
              variant="table"
              tone="neutral"
              icon={<PieChart strokeWidth={1.75} />}
              title="当前区间暂无渠道调用记录"
              className="flex min-h-[224px] flex-1 flex-col items-center justify-center py-6"
            />
          ) : (
            <div className="flex flex-1 flex-col gap-3">
              {/* 上半：渠道圆环占比 + 汇总指标 */}
              <div className="flex items-center gap-3.5 pt-0.5 num-tabular">
                <DonutShareRing
                  segments={channels.map((ch, idx) => ({
                    key: `${ch.present ? 'p' : 'u'}-${ch.channelId}`,
                    label: formatStatsChannelLabel(ch, channelCatalogMap),
                    value: ch.total,
                    sharePercent: ch.sharePercent,
                    color: ch.present
                      ? getChannelColor(ch.channelId, idx)
                      : 'var(--status-disabled-bar)',
                  }))}
                  hoveredKey={hoveredKey}
                  onHover={setHoveredKey}
                  centerValue={
                    topChannel ? `${topChannel.sharePercent.toFixed(1)}%` : '—'
                  }
                  centerLabel="主力渠道"
                  ariaLabel={`渠道调用占比圆环，共 ${channels.length} 项`}
                />

                <div className="min-w-0 flex-1 space-y-1">
                  <div className="flex items-baseline justify-between gap-2">
                    <span className="text-[12px] text-[var(--muted-foreground)]">
                      活跃渠道
                    </span>
                    <span className="text-[14px] font-semibold text-[var(--foreground)]">
                      {namedChannelCount} 个
                    </span>
                  </div>
                  <div className="flex items-baseline justify-between gap-2 text-[12px]">
                    <span className="text-[var(--muted-foreground)]">
                      整体成功率
                    </span>
                    <span
                      className={cn(
                        'font-medium',
                        getSuccessRateToneClass(
                          totals.total > 0 ? totals.successRate : null,
                        ),
                      )}
                    >
                      {formatRatePercent(
                        totals.total > 0 ? totals.successRate : null,
                      )}
                    </span>
                  </div>
                  <div className="flex items-baseline justify-between gap-2 text-[12px]">
                    <span className="text-[var(--muted-foreground)]">
                      平均耗时
                    </span>
                    <span className="font-medium text-[var(--foreground)]">
                      {formatDurationMs(
                        totals.avgDurationMs,
                        totals.durationSampleCount,
                      )}
                    </span>
                  </div>
                  <p className="truncate pt-0.5 text-[11px] text-[var(--subtle-foreground)]">
                    共 {totals.total.toLocaleString('zh-CN')} 次
                    {totals.unnamedChannelCallsTotal > 0
                      ? `（具名 ${totals.namedChannelCallsTotal.toLocaleString('zh-CN')} · 未标 ${totals.unnamedChannelCallsTotal.toLocaleString('zh-CN')}）`
                      : ''}
                  </p>
                </div>
              </div>

              {/* 下半：紧凑渠道排行明细（调用次数、占比、成功率、平均耗时 + 可下钻） */}
              <ul className="console-scroll max-h-[196px] flex-1 divide-y divide-[var(--border)]/60 overflow-y-auto border-t border-[var(--border)]/70 pt-1">
                {channels.map((ch, idx) => {
                  const key = `${ch.present ? 'p' : 'u'}-${ch.channelId}`
                  const label = formatStatsChannelLabel(ch, channelCatalogMap)
                  const color = ch.present
                    ? getChannelColor(ch.channelId, idx)
                    : 'var(--status-disabled-bar)'
                  const drilldownChannel =
                    ch.present && isRetainedAccountChannel(ch.channelId)
                      ? ch.channelId
                      : null
                  const rankText = ch.present ? `${idx + 1}` : '—'
                  const effectiveRate = ch.total > 0 ? ch.successRate : null
                  const failedAndLimited = ch.failed + ch.limited
                  const dimmed = hoveredKey !== null && hoveredKey !== key
                  const rowInner = (
                    <>
                      <div className="min-w-0 flex-1">
                        <div className="flex min-w-0 items-center gap-1.5">
                          <span className="w-4 shrink-0 text-center text-[11px] text-[var(--subtle-foreground)] num-tabular">
                            {rankText}
                          </span>
                          <span
                            className="size-2 shrink-0 rounded-full"
                            style={{ backgroundColor: color }}
                            aria-hidden="true"
                          />
                          {!ch.present ? (
                            <Badge
                              variant="neutral"
                              className="h-[18px] px-1.5 text-[10.5px]"
                            >
                              {label}
                            </Badge>
                          ) : (
                            <span className="truncate font-medium text-[var(--foreground)]">
                              {label}
                            </span>
                          )}
                        </div>
                        <div
                          className="mt-0.5 flex flex-wrap items-center gap-x-2 pl-[26px] text-[11px] text-[var(--muted-foreground)] num-tabular"
                          title={
                            ch.total > 0
                              ? `成功 ${ch.success} / 失败 ${ch.failed} / 限流 ${ch.limited}${ch.unknown > 0 ? ` / 未知 ${ch.unknown}` : ''}`
                              : undefined
                          }
                        >
                          <span>
                            成功率{' '}
                            <span
                              className={cn(
                                'font-medium',
                                getSuccessRateToneClass(effectiveRate),
                              )}
                            >
                              {formatRatePercent(effectiveRate)}
                            </span>
                          </span>
                          <span>·</span>
                          <span>
                            均耗{' '}
                            {formatDurationMs(
                              ch.avgDurationMs,
                              ch.durationSampleCount,
                            )}
                          </span>
                          {failedAndLimited > 0 && (
                            <>
                              <span>·</span>
                              <span className="text-[var(--status-abnormal)]">
                                异常 {failedAndLimited}
                              </span>
                            </>
                          )}
                        </div>
                      </div>
                      <div className="flex shrink-0 flex-col items-end num-tabular">
                        <span className="font-semibold text-[var(--foreground)]">
                          {ch.total.toLocaleString('zh-CN')} 次
                        </span>
                        <span className="text-[11px] text-[var(--muted-foreground)]">
                          {ch.sharePercent.toFixed(1)}%
                        </span>
                      </div>
                    </>
                  )

                  return (
                    <li key={key}>
                      {drilldownChannel ? (
                        <button
                          type="button"
                          onMouseEnter={() => setHoveredKey(key)}
                          onMouseLeave={() => setHoveredKey(null)}
                          onClick={() =>
                            onDrilldownAccounts?.({ channel: drilldownChannel })
                          }
                          className={cn(
                            'flex w-full cursor-pointer items-center justify-between gap-2 rounded-md px-1.5 py-1.5 text-left text-[12px] transition-colors',
                            hoveredKey === key && 'bg-[var(--hover)]',
                            dimmed && 'opacity-45',
                          )}
                        >
                          {rowInner}
                        </button>
                      ) : (
                        <div
                          onMouseEnter={() => setHoveredKey(key)}
                          onMouseLeave={() => setHoveredKey(null)}
                          className={cn(
                            'flex w-full items-center justify-between gap-2 rounded-md px-1.5 py-1.5 text-left text-[12px] transition-colors',
                            hoveredKey === key && 'bg-[var(--hover)]',
                            dimmed && 'opacity-45',
                          )}
                        >
                          {rowInner}
                        </div>
                      )}
                    </li>
                  )
                })}
              </ul>
            </div>
          )}
        </CardContent>
      </Card>
    </section>
  )
}
