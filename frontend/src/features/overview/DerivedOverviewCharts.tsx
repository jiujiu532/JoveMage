import { useId, useMemo, useState } from 'react'
import {
  AlertTriangle,
  BarChart3,
  Clock,
  Info,
  Layers,
  PieChart,
  TrendingUp,
} from 'lucide-react'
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
import { Badge } from '@/components/ui/badge'
import {
  Card,
  CardContent,
  CardHeader,
  CardTitle,
} from '@/components/ui/card'
import { SegmentedControl } from '@/components/ui/segmented-control'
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

  const emptyChartReason = (() => {
    if (allUncovered) {
      return isInvalidated
        ? '历史统计代次正在重建，当前区间尚无已覆盖时间桶，不绘制假 0 曲线。'
        : '历史统计回填尚未覆盖当前区间，已断开未覆盖时段，不绘制假 0 曲线。'
    }
    if (buckets.length === 0) {
      return '当前所选范围暂无可展示时间桶。'
    }
    if (view === 'success_rate' && !hasSuccessRatePoint) {
      return '当前区间暂无已记录调用，成功率无有效样本（—），不绘制假 0%。'
    }
    if (view === 'avg_duration' && !hasDurationPoint) {
      return '当前区间无有效耗时样本（平均耗时：—），不绘制假 0ms。'
    }
    if (view === 'channels' && channelSeries.length === 0) {
      return '当前区间暂无分渠道已记录调用数据。'
    }
    if (view === 'models' && normalizedModelSeries.length === 0) {
      return '当前区间暂无模型请求分布数据。'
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
      {/* 左卡（8 列）：5 视角分析趋势图 + 面积/柱状切换 */}
      <Card className="flex min-w-0 flex-col lg:col-span-8">
        <CardHeader className="flex-row flex-wrap items-center justify-between gap-x-3 gap-y-2 pb-2 pt-3.5">
          <div className="flex min-w-0 flex-wrap items-center gap-2">
            {view === 'avg_duration' ? (
              <Clock
                size={15}
                className="shrink-0 text-[var(--chart-4)]"
                aria-hidden="true"
              />
            ) : view === 'channels' || view === 'models' ? (
              <Layers
                size={15}
                className="shrink-0 text-[var(--primary)]"
                aria-hidden="true"
              />
            ) : (
              <TrendingUp
                size={15}
                className="shrink-0 text-[var(--primary)]"
                aria-hidden="true"
              />
            )}
            <CardTitle>{VIEW_TITLES[view]}</CardTitle>
            <span className="rounded-md bg-[var(--elevated)] px-1.5 py-0.5 text-[11px] font-medium text-[var(--muted-foreground)] num-tabular">
              {stats.chartRangeLabel} ·{' '}
              {stats.granularity === 'hour' ? '按小时' : '按日'}
            </span>
          </div>

          <div className="flex flex-wrap items-center gap-1.5">
            <SegmentedControl
              value={view}
              onValueChange={(next) => {
                setView(next)
                setSolo(null)
              }}
              options={VIEW_OPTIONS}
              ariaLabel="趋势分析维度"
              size="xs"
            />
            <SegmentedControl
              value={chartShape}
              onValueChange={onChartShapeChange}
              options={SHAPE_OPTIONS}
              ariaLabel="调用趋势图表样式"
              size="xs"
            />
          </div>
        </CardHeader>

        <CardContent className="flex flex-1 flex-col justify-between gap-2 pt-1 pb-3">
          {hasPartialCoverageBanner && (
            <div
              role="status"
              className={cn(
                'flex flex-wrap items-center gap-x-2 gap-y-1 rounded-lg border px-2.5 py-1.5 text-[11.5px] num-tabular',
                coverage.status === 'invalidated'
                  ? 'border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/40 text-[var(--foreground)]'
                  : coverage.status === 'building'
                    ? 'border-[var(--status-info-border)] bg-[var(--status-info-bg)]/40 text-[var(--foreground)]'
                    : 'border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/40 text-[var(--foreground)]',
              )}
            >
              <Badge
                variant={coverageBadge.variant}
                className="h-[19px] px-1.5 text-[10.5px]"
              >
                {coverageBadge.label}
              </Badge>
              <span className="text-[var(--muted-foreground)]">
                {uncoveredCount > 0
                  ? `${uncoveredCount}/${buckets.length} 个未覆盖时段已断开留白（不补零）`
                  : coverage.notice || '当前区间尚未完全覆盖'}
                {coveredBoundaryText ? ` · 已覆盖 ${coveredBoundaryText}` : ''}
              </span>
            </div>
          )}

          {emptyChartReason ? (
            <div className="flex h-[224px] flex-col items-center justify-center gap-1.5 rounded-xl border border-dashed border-[var(--border-strong)] bg-[var(--canvas)]/55 px-4 text-center">
              {isInvalidated || coverage.status === 'lagging' ? (
                <AlertTriangle
                  size={18}
                  className="text-[var(--status-limited)]"
                  aria-hidden="true"
                />
              ) : (
                <Info
                  size={18}
                  className="text-[var(--status-info)]"
                  aria-hidden="true"
                />
              )}
              <p className="text-[13px] font-medium text-[var(--foreground)]">
                {emptyChartReason}
              </p>
              {coverage.notice && (
                <p className="max-w-[520px] text-[11.5px] text-[var(--muted-foreground)]">
                  {coverage.notice}
                </p>
              )}
            </div>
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

      {/* 右卡（4 列）：模型 / 渠道占比分析（显式分母、绝不猜模型归属渠道） */}
      <Card className="flex min-w-0 flex-col lg:col-span-4">
        <CardHeader className="flex-row flex-wrap items-center justify-between gap-2 pb-2 pt-3.5">
          <div className="flex min-w-0 items-center gap-2">
            <PieChart
              size={15}
              className="shrink-0 text-[var(--chart-6)]"
              aria-hidden="true"
            />
            <CardTitle>
              {breakdownMode === 'models' ? '模型调用占比' : '渠道调用占比'}
            </CardTitle>
          </div>
          <SegmentedControl
            value={breakdownMode}
            onValueChange={(next) => {
              setBreakdownMode(next)
              setHoveredKey(null)
            }}
            options={BREAKDOWN_OPTIONS}
            ariaLabel="占比构成视角"
            size="xs"
          />
        </CardHeader>

        <CardContent className="flex flex-1 flex-col justify-between gap-3 pt-1 pb-3.5">
          {allUncovered ? (
            <div className="flex flex-1 flex-col items-center justify-center gap-1.5 rounded-xl border border-dashed border-[var(--border)] bg-[var(--canvas)]/50 px-4 py-8 text-center">
              <p className="text-[13px] font-medium text-[var(--foreground)]">
                {isInvalidated ? '统计代次重建中' : '等待回填覆盖'}
              </p>
              <p className="text-[11.5px] text-[var(--muted-foreground)]">
                尚无已覆盖时间桶，暂不展示占比构成
              </p>
            </div>
          ) : breakdownMode === 'models' ? (
            models.length === 0 ? (
              <div className="flex flex-1 flex-col items-center justify-center gap-1.5 rounded-xl border border-dashed border-[var(--border)] bg-[var(--canvas)]/50 px-4 py-8 text-center">
                <p className="text-[13px] font-medium text-[var(--foreground)]">
                  当前区间暂无模型调用记录
                </p>
                <p className="text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                  占比分母：总已记录调用 {totals.total.toLocaleString('zh-CN')}{' '}
                  次
                </p>
              </div>
            ) : (
              <div className="space-y-2.5">
                <div className="flex items-baseline justify-between gap-2 num-tabular">
                  <div className="flex items-baseline gap-1.5">
                    <span className="text-[20px] font-semibold leading-none tracking-tight text-[var(--foreground)]">
                      {topModel ? `${topModel.sharePercent.toFixed(1)}%` : '—'}
                    </span>
                    <span className="text-[12px] text-[var(--muted-foreground)]">
                      Top 1 占比
                    </span>
                  </div>
                  <span className="text-[12px] text-[var(--muted-foreground)]">
                    活跃 {totals.activeModelCount} 款模型
                  </span>
                </div>

                {/* 显式标注占比分母与构成（具名 / 未标 / 其他） */}
                <p className="rounded-md bg-[var(--elevated)]/80 px-2.5 py-1.5 text-[11px] leading-snug text-[var(--muted-foreground)] num-tabular">
                  占比分母：总已记录调用 {totals.total.toLocaleString('zh-CN')}{' '}
                  次（具名样本 {totals.namedModelCallsTotal.toLocaleString('zh-CN')}
                  {totals.unnamedModelCallsTotal > 0
                    ? ` · 未标模型 ${totals.unnamedModelCallsTotal.toLocaleString('zh-CN')}`
                    : ''}
                  {hasOtherModel ? ' · 长尾归入其他模型' : ''}）
                </p>

                <div
                  className="flex h-2.5 w-full gap-[2px] overflow-hidden rounded-full bg-[var(--elevated)]"
                  role="img"
                  aria-label={`模型调用占比分布，展示 ${models.length} 项`}
                >
                  {models.map((item, idx) => {
                    const key = `${item.present ? 'p' : 'u'}-${item.isOther ? 'o' : 'n'}-${item.model}`
                    const label = formatStatsModelLabel(item)
                    const color = getStatsModelColor(item, idx)
                    const dimmed = hoveredKey !== null && hoveredKey !== key
                    return (
                      <div
                        key={key}
                        onMouseEnter={() => setHoveredKey(key)}
                        onMouseLeave={() => setHoveredKey(null)}
                        title={`${label}：${item.total} 次（${item.sharePercent.toFixed(1)}%）`}
                        className="h-full rounded-[2px] transition-opacity duration-150"
                        style={{
                          flex: `${Math.max(item.total, 1)} 1 0`,
                          backgroundColor: color,
                          opacity: dimmed ? 0.3 : 1,
                        }}
                      />
                    )
                  })}
                </div>

                <ul className="console-scroll max-h-[210px] divide-y divide-[var(--border)]/70 overflow-y-auto">
                  {models.map((item, idx) => {
                    const key = `${item.present ? 'p' : 'u'}-${item.isOther ? 'o' : 'n'}-${item.model}`
                    const label = formatStatsModelLabel(item)
                    const color = getStatsModelColor(item, idx)
                    const isSpecial = !item.present || item.isOther
                    const dimmed = hoveredKey !== null && hoveredKey !== key
                    return (
                      <li key={key}>
                        <div
                          onMouseEnter={() => setHoveredKey(key)}
                          onMouseLeave={() => setHoveredKey(null)}
                          className={cn(
                            'flex w-full items-center justify-between gap-2 rounded-md px-1.5 py-[8px] text-left text-[12.5px] transition-colors',
                            hoveredKey === key && 'bg-[var(--hover)]',
                            dimmed && 'opacity-50',
                          )}
                        >
                          <div className="min-w-0 flex-1">
                            <div className="flex min-w-0 items-center gap-2">
                              <span
                                className="h-2 w-2 shrink-0 rounded-full"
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
                            <div className="mt-0.5 pl-4 text-[11px] text-[var(--subtle-foreground)] num-tabular">
                              成功率 {formatRatePercent(item.successRate)} · 均耗{' '}
                              {formatDurationMs(
                                item.avgDurationMs,
                                item.durationSampleCount,
                              )}
                            </div>
                          </div>
                          <div className="flex shrink-0 flex-col items-end num-tabular">
                            <span className="font-medium text-[var(--foreground)]">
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
            <div className="flex flex-1 flex-col items-center justify-center gap-1.5 rounded-xl border border-dashed border-[var(--border)] bg-[var(--canvas)]/50 px-4 py-8 text-center">
              <p className="text-[13px] font-medium text-[var(--foreground)]">
                当前区间暂无渠道调用记录
              </p>
            </div>
          ) : (
            <div className="space-y-2.5">
              <div className="flex items-baseline justify-between gap-2 num-tabular">
                <div className="flex items-baseline gap-1.5">
                  <span className="text-[20px] font-semibold leading-none tracking-tight text-[var(--foreground)]">
                    {topChannel ? `${topChannel.sharePercent.toFixed(1)}%` : '—'}
                  </span>
                  <span className="text-[12px] text-[var(--muted-foreground)]">
                    主力渠道占比
                  </span>
                </div>
                <span className="text-[12px] text-[var(--muted-foreground)]">
                  {namedChannelCount} 个活跃渠道
                </span>
              </div>

              <p className="rounded-md bg-[var(--elevated)]/80 px-2.5 py-1.5 text-[11px] leading-snug text-[var(--muted-foreground)] num-tabular">
                占比分母：总已记录调用 {totals.total.toLocaleString('zh-CN')} 次
                {totals.unnamedChannelCallsTotal > 0
                  ? `（具名渠道 ${totals.namedChannelCallsTotal.toLocaleString('zh-CN')} · 未标渠道 ${totals.unnamedChannelCallsTotal.toLocaleString('zh-CN')}）`
                  : ''}
              </p>

              <div
                className="flex h-2.5 w-full gap-[2px] overflow-hidden rounded-full bg-[var(--elevated)]"
                role="img"
                aria-label={`渠道调用占比分布，共 ${channels.length} 项`}
              >
                {channels.map((ch, idx) => {
                  const key = `${ch.present ? 'p' : 'u'}-${ch.channelId}`
                  const label = formatStatsChannelLabel(ch, channelCatalogMap)
                  const color = ch.present
                    ? getChannelColor(ch.channelId, idx)
                    : 'var(--status-disabled-bar)'
                  const dimmed = hoveredKey !== null && hoveredKey !== key
                  return (
                    <div
                      key={key}
                      onMouseEnter={() => setHoveredKey(key)}
                      onMouseLeave={() => setHoveredKey(null)}
                      title={`${label}：${ch.total} 次（${ch.sharePercent.toFixed(1)}%）`}
                      className="h-full rounded-[2px] transition-opacity duration-150"
                      style={{
                        flex: `${Math.max(ch.total, 1)} 1 0`,
                        backgroundColor: color,
                        opacity: dimmed ? 0.3 : 1,
                      }}
                    />
                  )
                })}
              </div>

              <ul className="console-scroll max-h-[210px] divide-y divide-[var(--border)]/70 overflow-y-auto">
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
                  const dimmed = hoveredKey !== null && hoveredKey !== key
                  const rowInner = (
                    <>
                      <div className="min-w-0 flex-1">
                        <div className="flex min-w-0 items-center gap-2">
                          <span
                            className="h-2.5 w-2.5 shrink-0 rounded-full"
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
                        <div className="mt-0.5 pl-4 text-[11px] text-[var(--subtle-foreground)] num-tabular">
                          成功率 {formatRatePercent(ch.successRate)} · 均耗{' '}
                          {formatDurationMs(
                            ch.avgDurationMs,
                            ch.durationSampleCount,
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
                            'flex w-full cursor-pointer items-center justify-between gap-2 rounded-md px-1.5 py-[9px] text-left text-[12.5px] transition-colors',
                            hoveredKey === key && 'bg-[var(--hover)]',
                            dimmed && 'opacity-50',
                          )}
                        >
                          {rowInner}
                        </button>
                      ) : (
                        <div
                          onMouseEnter={() => setHoveredKey(key)}
                          onMouseLeave={() => setHoveredKey(null)}
                          className={cn(
                            'flex w-full items-center justify-between gap-2 rounded-md px-1.5 py-[9px] text-left text-[12.5px] transition-colors',
                            hoveredKey === key && 'bg-[var(--hover)]',
                            dimmed && 'opacity-50',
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
