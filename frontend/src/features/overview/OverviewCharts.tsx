import { useId, useMemo, useState } from 'react'
import {
  AlertTriangle,
  BarChart3,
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
import { Badge, type BadgeProps } from '@/components/ui/badge'
import {
  Card,
  CardContent,
  CardHeader,
  CardTitle,
} from '@/components/ui/card'
import { SegmentedControl } from '@/components/ui/segmented-control'
import type {
  OverviewCallsSnapshot,
  OverviewStatsSnapshot,
} from '@/contracts/console'
import { usePrefersReducedMotion } from '@/hooks/useMediaQuery'
import { formatChannelLabel } from '@/lib/formatters'
import type { AccountChannel, AccountEffectiveStatus } from '@/lib/routes'
import { cn } from '@/lib/utils'
import { getChannelBadgeVariant, getChannelColor } from './channelColors'
import {
  DerivedOverviewCharts,
  type DerivedChartShape,
} from './DerivedOverviewCharts'

export type TrendChartStyle = 'area' | 'bar' | 'channels'
type BreakdownMode = 'models' | 'channels'

export interface OverviewChartsProps {
  stats?: OverviewStatsSnapshot
  calls?: OverviewCallsSnapshot
  channelCatalogMap?: ReadonlyMap<string, string>
  chartStyle: TrendChartStyle
  onChartStyleChange: (nextStyle: TrendChartStyle) => void
  onDrilldownAccounts?: (params: {
    channel?: AccountChannel
    status?: AccountEffectiveStatus
  }) => void
}

const CHART_STYLE_OPTIONS: readonly {
  value: TrendChartStyle
  label: string
  icon: typeof TrendingUp
}[] = [
  { value: 'area', label: '面积图', icon: TrendingUp },
  { value: 'bar', label: '柱状图', icon: BarChart3 },
  { value: 'channels', label: '分渠道', icon: Layers },
]

const BREAKDOWN_OPTIONS: readonly {
  value: BreakdownMode
  label: string
}[] = [
  { value: 'models', label: '模型' },
  { value: 'channels', label: '渠道' },
]

const CHANNEL_SERIES: readonly {
  key: AccountChannel
  label: string
  color: string
}[] = [
  { key: 'chatgpt', label: 'ChatGPT', color: getChannelColor('chatgpt', 0) },
  { key: 'vivify', label: 'Vivify', color: getChannelColor('vivify', 1) },
  { key: 'igly', label: 'igly', color: getChannelColor('igly', 2) },
]

const MODEL_SHARE_COLORS = [
  'var(--model-primary, var(--chart-1))',
  'var(--chart-4)',
  'var(--chart-2)',
  'var(--chart-6)',
  'var(--chart-5)',
] as const

function getScopeBadge(calls: OverviewCallsSnapshot): {
  label: string
  variant: NonNullable<BadgeProps['variant']>
} {
  switch (calls.scope) {
    case 'sql':
      return { label: 'SQL 汇总', variant: 'info' }
    case 'window':
      return { label: '窗口样本（非全区间）', variant: 'limited' }
    case 'unavailable':
      return { label: '口径不可用', variant: 'abnormal' }
    case 'demo':
      return {
        label: calls.scopeLabel || (__DEMO_MODE__ ? '本地合成样本' : '概览样本'),
        variant: 'neutral',
      }
  }
}

function CallTrendTooltip({
  active,
  label,
  payload,
  mode,
}: {
  active?: boolean
  label?: string | number
  payload?: ReadonlyArray<{ dataKey?: unknown; value?: unknown }>
  mode: TrendChartStyle
}) {
  if (!active || !payload || payload.length === 0) return null

  if (mode === 'channels') {
    const rows = CHANNEL_SERIES.map((series) => {
      const entry = payload.find((p) => p.dataKey === `ch_${series.key}`)
      return {
        ...series,
        value: Number(entry?.value ?? 0),
      }
    })
    const totalVal = rows.reduce((sum, r) => sum + r.value, 0)
    return (
      <div className="min-w-[168px] rounded-xl border border-[var(--border-strong)] bg-[var(--popover)] px-3 py-2 text-[12px] text-[var(--foreground)] shadow-[var(--shadow-md)]">
        <div className="mb-1.5 font-medium text-[var(--foreground)] num-tabular">
          {String(label ?? '')}
        </div>
        <div className="space-y-1">
          {rows.map((row) => (
            <div
              key={row.key}
              className="flex items-center justify-between gap-4"
            >
              <span className="inline-flex items-center gap-1.5 text-[var(--muted-foreground)]">
                <span
                  className="h-2 w-2 rounded-full"
                  style={{ backgroundColor: row.color }}
                />
                {row.label}
              </span>
              <span className="font-semibold text-[var(--foreground)] num-tabular">
                {row.value.toLocaleString('zh-CN')} 次
              </span>
            </div>
          ))}
          <div className="mt-1 flex items-center justify-between gap-4 border-t border-[var(--border)] pt-1">
            <span className="text-[var(--muted-foreground)]">时段合计</span>
            <span className="font-semibold text-[var(--foreground)] num-tabular">
              {totalVal.toLocaleString('zh-CN')} 次
            </span>
          </div>
        </div>
      </div>
    )
  }

  const successEntry = payload.find((p) => p.dataKey === 'success')
  const failedEntry = payload.find((p) => p.dataKey === 'failedOrLimited')
  const successVal = Number(successEntry?.value ?? 0)
  const failedVal = Number(failedEntry?.value ?? 0)
  const totalVal = successVal + failedVal

  return (
    <div className="min-w-[164px] rounded-xl border border-[var(--border-strong)] bg-[var(--popover)] px-3 py-2 text-[12px] text-[var(--foreground)] shadow-[var(--shadow-md)]">
      <div className="mb-1.5 font-medium text-[var(--foreground)] num-tabular">
        {String(label ?? '')}
      </div>
      <div className="space-y-1">
        <div className="flex items-center justify-between gap-4">
          <span className="inline-flex items-center gap-1.5 text-[var(--muted-foreground)]">
            <span
              className="h-2 w-2 rounded-full"
              style={{ backgroundColor: 'var(--chart-2)' }}
            />
            成功调用
          </span>
          <span className="font-semibold text-[var(--foreground)] num-tabular">
            {successVal.toLocaleString('zh-CN')} 次
          </span>
        </div>
        <div className="flex items-center justify-between gap-4">
          <span className="inline-flex items-center gap-1.5 text-[var(--muted-foreground)]">
            <span
              className="h-2 w-2 rounded-full"
              style={{ backgroundColor: 'var(--chart-3)' }}
            />
            失败 / 限流
          </span>
          <span className="font-semibold text-[var(--foreground)] num-tabular">
            {failedVal.toLocaleString('zh-CN')} 次
          </span>
        </div>
        <div className="mt-1 flex items-center justify-between gap-4 border-t border-[var(--border)] pt-1">
          <span className="text-[var(--muted-foreground)]">时段合计</span>
          <span className="font-semibold text-[var(--foreground)] num-tabular">
            {totalVal.toLocaleString('zh-CN')} 次
          </span>
        </div>
      </div>
    </div>
  )
}

export default function OverviewCharts({
  stats,
  calls,
  channelCatalogMap,
  chartStyle,
  onChartStyleChange,
  onDrilldownAccounts,
}: OverviewChartsProps) {
  if (stats) {
    const derivedShape: DerivedChartShape = chartStyle === 'bar' ? 'bar' : 'area'
    return (
      <DerivedOverviewCharts
        stats={stats}
        channelCatalogMap={channelCatalogMap}
        chartShape={derivedShape}
        onChartShapeChange={(next) => onChartStyleChange(next)}
        onDrilldownAccounts={onDrilldownAccounts}
      />
    )
  }

  if (!calls) return null

  return (
    <LegacyOverviewCharts
      calls={calls}
      chartStyle={chartStyle}
      onChartStyleChange={onChartStyleChange}
      onDrilldownAccounts={onDrilldownAccounts}
    />
  )
}

function LegacyOverviewCharts({
  calls,
  chartStyle,
  onChartStyleChange,
  onDrilldownAccounts,
}: {
  calls: OverviewCallsSnapshot
  chartStyle: TrendChartStyle
  onChartStyleChange: (nextStyle: TrendChartStyle) => void
  onDrilldownAccounts?: OverviewChartsProps['onDrilldownAccounts']
}) {
  const prefersReducedMotion = usePrefersReducedMotion()
  const [breakdownMode, setBreakdownMode] = useState<BreakdownMode>('models')
  const [hoveredKey, setHoveredKey] = useState<string | null>(null)
  const [solo, setSolo] = useState<string | null>(null)
  const gradientPrefix = useId().replace(/:/g, '')
  const successGradientId = `${gradientPrefix}-success`
  const failedGradientId = `${gradientPrefix}-failed`

  const isScopeUnavailable = calls.scope === 'unavailable'
  const callTrend = !isScopeUnavailable ? calls.callTrend : null
  const hasTrend = callTrend !== null
  const canShowChannelBreakdown =
    calls.supportsChannelBreakdown && !isScopeUnavailable
  const effectiveBreakdownMode: BreakdownMode = canShowChannelBreakdown
    ? breakdownMode
    : 'models'

  const validModelShares = useMemo(
    () =>
      (calls.modelShares ?? []).filter(
        (item) => item.model.trim().length > 0 && item.calls > 0,
      ),
    [calls.modelShares],
  )

  const totalCallsInRange =
    !isScopeUnavailable && calls.totalCalls !== null ? calls.totalCalls : 0
  const totalSuccess = callTrend
    ? callTrend.reduce((sum, p) => sum + p.success, 0)
    : 0
  const totalFailed = callTrend
    ? callTrend.reduce((sum, p) => sum + p.failedOrLimited, 0)
    : 0

  const chartData = useMemo(
    () =>
      (callTrend ?? []).map((point) => ({
        ...point,
        ch_chatgpt: point.channels.chatgpt,
        ch_vivify: point.channels.vivify,
        ch_igly: point.channels.igly,
      })),
    [callTrend],
  )

  const channelTotals = useMemo(() => {
    if (!canShowChannelBreakdown) return []
    const map = new Map<AccountChannel, number>()
    for (const item of validModelShares) {
      if (!item.channel) continue
      map.set(item.channel, (map.get(item.channel) ?? 0) + item.calls)
    }
    return CHANNEL_SERIES.map((series) => {
      const count = map.get(series.key) ?? 0
      const sharePercent =
        totalCallsInRange > 0
          ? Math.round((count / totalCallsInRange) * 1000) / 10
          : 0
      return { ...series, calls: count, sharePercent }
    }).sort((a, b) => b.calls - a.calls)
  }, [canShowChannelBreakdown, validModelShares, totalCallsInRange])

  const showDots = (callTrend?.length ?? 0) <= 31
  const pointDot = showDots
    ? { r: 2.5, fill: 'var(--card)', strokeWidth: 1.75 }
    : false

  const activeSolo =
    chartStyle === 'channels'
      ? CHANNEL_SERIES.some((s) => s.key === solo)
        ? solo
        : null
      : solo === 'success' || solo === 'failedOrLimited'
        ? solo
        : null

  const topModel = validModelShares[0]
  const topChannel = channelTotals[0]
  const scopeBadge = getScopeBadge(calls)

  const namedModelCallsTotal =
    calls.namedModelCallsTotal ??
    validModelShares.reduce((sum, item) => sum + item.calls, 0)
  const hasDenominatorMismatch =
    !isScopeUnavailable &&
    calls.totalCalls !== null &&
    namedModelCallsTotal !== calls.totalCalls

  const realSummaryChips = [
    {
      label: '总调用',
      value:
        !isScopeUnavailable && calls.totalCalls !== null
          ? calls.totalCalls.toLocaleString('zh-CN')
          : '—',
      tone: 'text-[var(--foreground)]',
    },
    {
      label: '成功',
      value:
        !isScopeUnavailable && calls.successCalls !== null
          ? calls.successCalls.toLocaleString('zh-CN')
          : '—',
      tone: 'text-[var(--status-normal)]',
    },
    {
      label: '失败',
      value:
        !isScopeUnavailable && calls.failedCalls !== null
          ? calls.failedCalls.toLocaleString('zh-CN')
          : '—',
      tone:
        !isScopeUnavailable && calls.failedCalls !== null && calls.failedCalls > 0
          ? 'text-[var(--status-abnormal)]'
          : 'text-[var(--foreground)]',
    },
    {
      label: '限流',
      value:
        !isScopeUnavailable && calls.limitedCalls !== null
          ? calls.limitedCalls.toLocaleString('zh-CN')
          : '—',
      tone:
        !isScopeUnavailable &&
        calls.limitedCalls !== null &&
        calls.limitedCalls > 0
          ? 'text-[var(--status-limited)]'
          : 'text-[var(--foreground)]',
    },
  ]

  return (
    <section
      aria-label="调用趋势与模型占比"
      className="grid grid-cols-1 gap-[12px] lg:grid-cols-12"
    >
      {/* 左卡（8 列）：F0 演示展示趋势图；F1 真实模式展示状态说明面板，不画空零线 */}
      <Card className="flex min-w-0 flex-col lg:col-span-8">
        <CardHeader className="flex-row flex-wrap items-center justify-between gap-x-3 gap-y-2 pb-2 pt-3.5">
          <div className="flex min-w-0 flex-wrap items-center gap-2">
            <TrendingUp
              size={15}
              className="shrink-0 text-[var(--primary)]"
              aria-hidden="true"
            />
            <CardTitle>调用趋势</CardTitle>
            <span className="rounded-md bg-[var(--elevated)] px-1.5 py-0.5 text-[11px] font-medium text-[var(--muted-foreground)] num-tabular">
              {calls.chartRangeLabel}
            </span>
          </div>

          {hasTrend ? (
            <SegmentedControl
              value={chartStyle}
              onValueChange={(next) => {
                onChartStyleChange(next)
                setSolo(null)
              }}
              options={CHART_STYLE_OPTIONS}
              ariaLabel="调用趋势图表样式"
              size="xs"
            />
          ) : (
            <Badge
              variant={scopeBadge.variant}
              className="h-[22px] rounded-full px-2.5 text-[11px]"
            >
              {scopeBadge.label}
            </Badge>
          )}
        </CardHeader>

        <CardContent className="flex flex-1 flex-col justify-between gap-2 pt-1 pb-3">
          {hasTrend ? (
            <>
              <div
                className="h-[224px] w-full min-w-0 num-tabular"
                role="img"
                aria-label={`${calls.chartRangeLabel}调用趋势${chartStyle === 'area' ? '面积图' : chartStyle === 'bar' ? '柱状图' : '分渠道曲线图'}，累计 ${totalCallsInRange} 次，其中成功 ${totalSuccess} 次，失败或限流 ${totalFailed} 次`}
              >
                <ResponsiveContainer
                  width="100%"
                  height={224}
                  minWidth={0}
                  initialDimension={{ width: 640, height: 224 }}
                >
                  {chartStyle === 'bar' ? (
                    <BarChart
                      data={chartData}
                      margin={{ top: 10, right: 8, left: -14, bottom: 0 }}
                      barGap={3}
                    >
                      <CartesianGrid
                        strokeDasharray="3 3"
                        stroke="var(--chart-grid)"
                        vertical={false}
                      />
                      <XAxis
                        dataKey="bucket"
                        tick={{
                          fontSize: 11,
                          fill: 'var(--muted-foreground)',
                        }}
                        tickLine={false}
                        axisLine={{ stroke: 'var(--border)' }}
                        interval="preserveStartEnd"
                      />
                      <YAxis
                        tick={{
                          fontSize: 11,
                          fill: 'var(--muted-foreground)',
                        }}
                        tickLine={false}
                        axisLine={false}
                        width={46}
                      />
                      <Tooltip
                        includeHidden
                        content={(props) => (
                          <CallTrendTooltip {...props} mode={chartStyle} />
                        )}
                        cursor={{ fill: 'var(--hover)', opacity: 0.65 }}
                      />
                      <Bar
                        hide={activeSolo === 'failedOrLimited'}
                        dataKey="success"
                        name="成功调用"
                        fill="var(--chart-2)"
                        radius={[4, 4, 0, 0]}
                        maxBarSize={22}
                        isAnimationActive={!prefersReducedMotion}
                        animationDuration={320}
                      />
                      <Bar
                        hide={activeSolo === 'success'}
                        dataKey="failedOrLimited"
                        name="失败 / 限流"
                        fill="var(--chart-3)"
                        radius={[4, 4, 0, 0]}
                        maxBarSize={22}
                        isAnimationActive={!prefersReducedMotion}
                        animationDuration={320}
                      />
                    </BarChart>
                  ) : chartStyle === 'channels' ? (
                    <AreaChart
                      data={chartData}
                      margin={{ top: 10, right: 8, left: -14, bottom: 0 }}
                    >
                      <defs>
                        {CHANNEL_SERIES.map((series) => (
                          <linearGradient
                            key={series.key}
                            id={`${gradientPrefix}-ch-${series.key}`}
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
                        dataKey="bucket"
                        tick={{
                          fontSize: 11,
                          fill: 'var(--muted-foreground)',
                        }}
                        tickLine={false}
                        axisLine={{ stroke: 'var(--border)' }}
                        interval="preserveStartEnd"
                      />
                      <YAxis
                        tick={{
                          fontSize: 11,
                          fill: 'var(--muted-foreground)',
                        }}
                        tickLine={false}
                        axisLine={false}
                        width={46}
                      />
                      <Tooltip
                        includeHidden
                        content={(props) => (
                          <CallTrendTooltip {...props} mode="channels" />
                        )}
                        cursor={{
                          stroke: 'var(--border-strong)',
                          strokeDasharray: '3 3',
                        }}
                      />
                      {CHANNEL_SERIES.map((series) => (
                        <Area
                          key={series.key}
                          type="monotone"
                          hide={
                            activeSolo !== null && activeSolo !== series.key
                          }
                          dataKey={`ch_${series.key}`}
                          name={series.label}
                          stroke={series.color}
                          strokeWidth={activeSolo === series.key ? 2.4 : 2}
                          fill={`url(#${gradientPrefix}-ch-${series.key})`}
                          dot={pointDot}
                          activeDot={{
                            r: 4.5,
                            strokeWidth: 2,
                            fill: series.color,
                          }}
                          isAnimationActive={!prefersReducedMotion}
                          animationDuration={320}
                        />
                      ))}
                    </AreaChart>
                  ) : (
                    <AreaChart
                      data={chartData}
                      margin={{ top: 10, right: 8, left: -14, bottom: 0 }}
                    >
                      <defs>
                        <linearGradient
                          id={successGradientId}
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
                          id={failedGradientId}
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
                      </defs>
                      <CartesianGrid
                        strokeDasharray="3 3"
                        stroke="var(--chart-grid)"
                        vertical={false}
                      />
                      <XAxis
                        dataKey="bucket"
                        tick={{
                          fontSize: 11,
                          fill: 'var(--muted-foreground)',
                        }}
                        tickLine={false}
                        axisLine={{ stroke: 'var(--border)' }}
                        interval="preserveStartEnd"
                      />
                      <YAxis
                        tick={{
                          fontSize: 11,
                          fill: 'var(--muted-foreground)',
                        }}
                        tickLine={false}
                        axisLine={false}
                        width={46}
                      />
                      <Tooltip
                        includeHidden
                        content={(props) => (
                          <CallTrendTooltip {...props} mode="area" />
                        )}
                        cursor={{
                          stroke: 'var(--border-strong)',
                          strokeDasharray: '3 3',
                        }}
                      />
                      <Area
                        type="monotone"
                        hide={activeSolo === 'failedOrLimited'}
                        dataKey="success"
                        name="成功调用"
                        stroke="var(--chart-2)"
                        strokeWidth={2}
                        fill={`url(#${successGradientId})`}
                        dot={pointDot}
                        activeDot={{
                          r: 4.5,
                          strokeWidth: 2,
                          fill: 'var(--chart-2)',
                        }}
                        isAnimationActive={!prefersReducedMotion}
                        animationDuration={320}
                      />
                      <Area
                        type="monotone"
                        hide={activeSolo === 'success'}
                        dataKey="failedOrLimited"
                        name="失败 / 限流"
                        stroke="var(--chart-3)"
                        strokeWidth={1.75}
                        strokeDasharray="5 4"
                        fill={`url(#${failedGradientId})`}
                        dot={pointDot}
                        activeDot={{
                          r: 4.5,
                          strokeWidth: 2,
                          fill: 'var(--chart-3)',
                        }}
                        isAnimationActive={!prefersReducedMotion}
                        animationDuration={320}
                      />
                    </AreaChart>
                  )}
                </ResponsiveContainer>
              </div>

              {/* 底部居中可点 Solo 图例（支持单独聚焦某一序列） */}
              <div className="flex flex-wrap items-center justify-center gap-2 border-t border-[var(--border)]/70 pt-2 text-[12px] num-tabular">
                {chartStyle === 'channels'
                  ? channelTotals.map((series) => {
                      const selected = activeSolo === series.key
                      return (
                        <button
                          key={series.key}
                          type="button"
                          className={cn(
                            'inline-flex h-6 cursor-pointer items-center gap-1.5 rounded-full border px-2.5 transition-all',
                            selected
                              ? 'border-[var(--border-strong)] bg-[var(--elevated)] font-medium text-[var(--foreground)]'
                              : 'border-transparent text-[var(--muted-foreground)] hover:bg-[var(--hover)] hover:text-[var(--foreground)]',
                            activeSolo && !selected && 'opacity-45',
                          )}
                          aria-pressed={selected}
                          title={
                            selected ? '显示全部渠道' : `只看 ${series.label}`
                          }
                          onClick={() => setSolo(selected ? null : series.key)}
                        >
                          <span
                            className="size-2 rounded-full"
                            style={{ backgroundColor: series.color }}
                            aria-hidden="true"
                          />
                          <span>
                            {series.label}{' '}
                            {series.calls.toLocaleString('zh-CN')}
                          </span>
                        </button>
                      )
                    })
                  : (['success', 'failedOrLimited'] as const).map((series) => {
                      const isSuccess = series === 'success'
                      const label = isSuccess ? '成功' : '失败 / 限流'
                      const count = isSuccess ? totalSuccess : totalFailed
                      const selected = activeSolo === series
                      return (
                        <button
                          key={series}
                          type="button"
                          className={cn(
                            'inline-flex h-6 cursor-pointer items-center gap-1.5 rounded-full border px-2.5 transition-all',
                            selected
                              ? 'border-[var(--border-strong)] bg-[var(--elevated)] font-medium text-[var(--foreground)]'
                              : 'border-transparent text-[var(--muted-foreground)] hover:bg-[var(--hover)] hover:text-[var(--foreground)]',
                            activeSolo && !selected && 'opacity-45',
                          )}
                          aria-pressed={selected}
                          title={selected ? '显示全部序列' : `只看${label}`}
                          onClick={() => setSolo(selected ? null : series)}
                        >
                          <span
                            className="size-2 rounded-full"
                            style={{
                              backgroundColor: isSuccess
                                ? 'var(--chart-2)'
                                : 'var(--chart-3)',
                            }}
                            aria-hidden="true"
                          />
                          <span>
                            {label} {count.toLocaleString('zh-CN')}
                          </span>
                        </button>
                      )
                    })}
                <span className="hidden text-[11px] text-[var(--subtle-foreground)] sm:inline">
                  {activeSolo ? '· 再次点击恢复全部' : '· 点击图例可单独聚焦'}
                </span>
              </div>

              {/* 仅供屏幕阅读器访问的语义数据表（视觉零冗余） */}
              <div className="sr-only">
                <table>
                  <caption>{calls.chartRangeLabel}调用趋势数值明细</caption>
                  <thead>
                    <tr>
                      <th>时间段</th>
                      <th>成功（次）</th>
                      <th>失败或限流（次）</th>
                      <th>合计（次）</th>
                    </tr>
                  </thead>
                  <tbody>
                    {callTrend.map((point) => (
                      <tr key={point.bucket}>
                        <td>{point.bucket}</td>
                        <td>{point.success}</td>
                        <td>{point.failedOrLimited}</td>
                        <td>{point.total}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            </>
          ) : (
            <div className="flex flex-1 flex-col justify-between gap-3 pt-1">
              <div
                className={cn(
                  'flex flex-1 flex-col justify-center gap-2 rounded-xl border border-dashed px-4 py-5',
                  isScopeUnavailable
                    ? 'border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/35'
                    : calls.scope === 'window'
                      ? 'border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/30'
                      : 'border-[var(--border-strong)] bg-[var(--canvas)]/60',
                )}
              >
                <div className="flex items-start gap-2.5">
                  {isScopeUnavailable || calls.scope === 'window' ? (
                    <AlertTriangle
                      size={16}
                      className={cn(
                        'mt-0.5 shrink-0',
                        isScopeUnavailable
                          ? 'text-[var(--status-abnormal)]'
                          : 'text-[var(--status-limited)]',
                      )}
                      aria-hidden="true"
                    />
                  ) : (
                    <Info
                      size={16}
                      className="mt-0.5 shrink-0 text-[var(--status-info)]"
                      aria-hidden="true"
                    />
                  )}
                  <div className="min-w-0 space-y-1">
                    <p className="text-[13px] font-medium text-[var(--foreground)]">
                      {isScopeUnavailable
                        ? '日志统计口径异常，指标暂不可用'
                        : '仅返回所选自然日汇总计数'}
                    </p>
                    <p className="text-[12px] leading-relaxed text-[var(--muted-foreground)]">
                      {calls.trendUnavailableReason ||
                        (isScopeUnavailable
                          ? '日志汇总、计数或模型分面的统计口径不一致，已隐藏不可靠指标，避免误判。'
                          : '兼容路径仅提供所选区间汇总与模型计数，不拉取全量明细、不补造零线序列。')}
                    </p>
                    <p className="text-[11.5px] text-[var(--subtle-foreground)] num-tabular">
                      统计窗口：{calls.chartWindowDescription}
                      {calls.scope === 'window'
                        ? ' · 当前为窗口样本，非全区间完整统计'
                        : ''}
                    </p>
                  </div>
                </div>
              </div>

              <div
                aria-label="当前区间调用摘要"
                className="grid grid-cols-2 gap-2 sm:grid-cols-4 num-tabular"
              >
                {realSummaryChips.map((chip) => (
                  <div
                    key={chip.label}
                    className="rounded-lg border border-[var(--border)] bg-[var(--canvas)]/70 px-3 py-2"
                  >
                    <div className="text-[11px] text-[var(--muted-foreground)]">
                      {chip.label}
                    </div>
                    <div
                      className={cn(
                        'mt-0.5 text-[16px] font-semibold leading-tight',
                        chip.tone,
                      )}
                    >
                      {chip.value}
                    </div>
                  </div>
                ))}
              </div>
            </div>
          )}
        </CardContent>
      </Card>

      {/* 右卡（4 列）：模型占比（支持渠道拆分时提供模型/渠道双视角切换） */}
      <Card className="flex min-w-0 flex-col lg:col-span-4">
        <CardHeader className="flex-row flex-wrap items-center justify-between gap-2 pb-2 pt-3.5">
          <div className="flex min-w-0 items-center gap-2">
            <PieChart
              size={15}
              className="shrink-0 text-[var(--chart-6)]"
              aria-hidden="true"
            />
            <CardTitle>
              {effectiveBreakdownMode === 'models'
                ? '模型调用占比'
                : '渠道调用占比'}
            </CardTitle>
          </div>
          {canShowChannelBreakdown && (
            <SegmentedControl
              value={effectiveBreakdownMode}
              onValueChange={(next) => {
                setBreakdownMode(next)
                setHoveredKey(null)
              }}
              options={BREAKDOWN_OPTIONS}
              ariaLabel="占比构成视角"
              size="xs"
            />
          )}
        </CardHeader>

        <CardContent className="flex flex-1 flex-col justify-between gap-3 pt-1 pb-3.5">
          {isScopeUnavailable ? (
            <div className="flex flex-1 flex-col items-center justify-center gap-1.5 rounded-xl border border-dashed border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/30 px-4 py-8 text-center">
              <AlertTriangle
                size={18}
                className="text-[var(--status-abnormal)]"
                aria-hidden="true"
              />
              <p className="text-[13px] font-medium text-[var(--foreground)]">
                模型分布暂不可用
              </p>
              <p className="text-[12px] text-[var(--muted-foreground)]">
                日志统计口径异常，指标暂不可用
              </p>
            </div>
          ) : effectiveBreakdownMode === 'models' ? (
            validModelShares.length === 0 ? (
              <div className="flex flex-1 flex-col items-center justify-center gap-1.5 rounded-xl border border-dashed border-[var(--border)] bg-[var(--canvas)]/50 px-4 py-8 text-center">
                <p className="text-[13px] font-medium text-[var(--foreground)]">
                  当前区间暂无模型调用记录
                </p>
                {calls.totalCalls !== null && calls.totalCalls > 0 && (
                  <p className="text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                    具名样本分母 0 次，总调用{' '}
                    {calls.totalCalls.toLocaleString('zh-CN')}{' '}
                    次（与总调用存在并发/未具名差异，不补差）
                  </p>
                )}
              </div>
            ) : (
              <div className="space-y-3">
                {/* 顶部集中度摘要行 */}
                <div className="flex items-baseline justify-between gap-2 num-tabular">
                  <div className="flex items-baseline gap-1.5">
                    <span className="text-[20px] font-semibold leading-none tracking-tight text-[var(--foreground)]">
                      {topModel ? `${topModel.sharePercent.toFixed(1)}%` : '—'}
                    </span>
                    <span className="text-[12px] text-[var(--muted-foreground)]">
                      Top 1 模型占比
                    </span>
                  </div>
                  <span className="text-[12px] text-[var(--muted-foreground)]">
                    {canShowChannelBreakdown
                      ? `${validModelShares.length} 款活跃 · ${channelTotals.length} 渠道`
                      : `具名样本分母 ${namedModelCallsTotal.toLocaleString('zh-CN')} 次`}
                  </span>
                </div>

                {!canShowChannelBreakdown && hasDenominatorMismatch && (
                  <p className="rounded-md bg-[var(--elevated)]/80 px-2.5 py-1.5 text-[11.5px] leading-snug text-[var(--muted-foreground)] num-tabular">
                    具名样本 {namedModelCallsTotal.toLocaleString('zh-CN')} 次，
                    总调用 {calls.totalCalls!.toLocaleString('zh-CN')} 次
                    （与总调用存在并发/未具名差异，不补差）
                  </p>
                )}

                <div
                  className="flex h-2.5 w-full gap-[2px] overflow-hidden rounded-full bg-[var(--elevated)]"
                  role="img"
                  aria-label={`模型调用占比分布，共 ${validModelShares.length} 款模型`}
                >
                  {validModelShares.map((item, idx) => {
                    const color =
                      MODEL_SHARE_COLORS[idx % MODEL_SHARE_COLORS.length] ??
                      'var(--subtle-foreground)'
                    const dimmed =
                      hoveredKey !== null && hoveredKey !== item.model
                    return (
                      <div
                        key={item.model}
                        onMouseEnter={() => setHoveredKey(item.model)}
                        onMouseLeave={() => setHoveredKey(null)}
                        title={`${item.model}：${item.calls} 次（${item.sharePercent.toFixed(1)}%）`}
                        className="h-full rounded-[2px] transition-opacity duration-150"
                        style={{
                          flex: `${item.calls} 1 0`,
                          backgroundColor: color,
                          opacity: dimmed ? 0.3 : 1,
                        }}
                      />
                    )
                  })}
                </div>

                <ul className="console-scroll max-h-[210px] divide-y divide-[var(--border)]/70 overflow-y-auto">
                  {validModelShares.map((item, idx) => {
                    const color =
                      MODEL_SHARE_COLORS[idx % MODEL_SHARE_COLORS.length] ??
                      'var(--subtle-foreground)'
                    const dimmed =
                      hoveredKey !== null && hoveredKey !== item.model
                    const channel = canShowChannelBreakdown
                      ? item.channel
                      : undefined
                    const rowContent = (
                      <>
                        <div className="flex min-w-0 items-center gap-2">
                          <span
                            className="h-2 w-2 shrink-0 rounded-full"
                            style={{ backgroundColor: color }}
                            aria-hidden="true"
                          />
                          <span
                            className="truncate font-mono-tech text-[12px] font-medium text-[var(--foreground)]"
                            title={item.model}
                          >
                            {item.model}
                          </span>
                          {channel && (
                            <Badge
                              variant={getChannelBadgeVariant(channel)}
                              className="inline-flex h-[18px] px-1.5 text-[10.5px] lg:hidden xl:inline-flex"
                            >
                              {formatChannelLabel(channel)}
                            </Badge>
                          )}
                        </div>
                        <div className="flex shrink-0 items-baseline gap-2 num-tabular">
                          <span className="font-medium text-[var(--foreground)]">
                            {item.calls.toLocaleString('zh-CN')} 次
                          </span>
                          <span className="w-10 text-right text-[11.5px] text-[var(--muted-foreground)]">
                            {item.sharePercent.toFixed(1)}%
                          </span>
                        </div>
                      </>
                    )

                    return (
                      <li key={item.model}>
                        {channel ? (
                          <button
                            type="button"
                            onMouseEnter={() => setHoveredKey(item.model)}
                            onMouseLeave={() => setHoveredKey(null)}
                            onClick={() => onDrilldownAccounts?.({ channel })}
                            className={cn(
                              'flex w-full cursor-pointer items-center justify-between gap-2 rounded-md px-1.5 py-[9px] text-left text-[12.5px] transition-colors',
                              hoveredKey === item.model && 'bg-[var(--hover)]',
                              dimmed && 'opacity-50',
                            )}
                          >
                            {rowContent}
                          </button>
                        ) : (
                          <div
                            onMouseEnter={() => setHoveredKey(item.model)}
                            onMouseLeave={() => setHoveredKey(null)}
                            className={cn(
                              'flex w-full items-center justify-between gap-2 rounded-md px-1.5 py-[9px] text-left text-[12.5px] transition-colors',
                              hoveredKey === item.model && 'bg-[var(--hover)]',
                              dimmed && 'opacity-50',
                            )}
                          >
                            {rowContent}
                          </div>
                        )}
                      </li>
                    )
                  })}
                </ul>
              </div>
            )
          ) : (
            <div className="space-y-3">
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
                  {channelTotals.length} 个活跃渠道
                </span>
              </div>

              <div
                className="flex h-2.5 w-full gap-[2px] overflow-hidden rounded-full bg-[var(--elevated)]"
                role="img"
                aria-label={`渠道调用占比分布，共 ${channelTotals.length} 个渠道`}
              >
                {channelTotals.map((item) => {
                  const dimmed = hoveredKey !== null && hoveredKey !== item.key
                  return (
                    <div
                      key={item.key}
                      onMouseEnter={() => setHoveredKey(item.key)}
                      onMouseLeave={() => setHoveredKey(null)}
                      title={`${item.label}：${item.calls} 次（${item.sharePercent.toFixed(1)}%）`}
                      className="h-full rounded-[2px] transition-opacity duration-150"
                      style={{
                        flex: `${Math.max(item.calls, 1)} 1 0`,
                        backgroundColor: item.color,
                        opacity: dimmed ? 0.3 : 1,
                      }}
                    />
                  )
                })}
              </div>

              <ul className="divide-y divide-[var(--border)]/70">
                {channelTotals.map((item) => {
                  const dimmed = hoveredKey !== null && hoveredKey !== item.key
                  return (
                    <li key={item.key}>
                      <button
                        type="button"
                        onMouseEnter={() => setHoveredKey(item.key)}
                        onMouseLeave={() => setHoveredKey(null)}
                        onClick={() =>
                          onDrilldownAccounts?.({ channel: item.key })
                        }
                        className={cn(
                          'flex w-full cursor-pointer items-center justify-between gap-2 rounded-md px-1.5 py-[11px] text-left text-[12.5px] transition-colors',
                          hoveredKey === item.key && 'bg-[var(--hover)]',
                          dimmed && 'opacity-50',
                        )}
                      >
                        <div className="flex min-w-0 items-center gap-2">
                          <span
                            className="h-2.5 w-2.5 shrink-0 rounded-full"
                            style={{ backgroundColor: item.color }}
                            aria-hidden="true"
                          />
                          <span className="truncate font-medium text-[var(--foreground)]">
                            {item.label}
                          </span>
                        </div>
                        <div className="flex shrink-0 items-baseline gap-2.5 num-tabular">
                          <span className="font-semibold text-[var(--foreground)]">
                            {item.calls.toLocaleString('zh-CN')} 次
                          </span>
                          <span className="w-10 text-right text-[11.5px] text-[var(--muted-foreground)]">
                            {item.sharePercent.toFixed(1)}%
                          </span>
                        </div>
                      </button>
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
