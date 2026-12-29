import { useId, useMemo, useState } from 'react'
import { BarChart3, Layers, PieChart, TrendingUp } from 'lucide-react'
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
import type { CallTrendPoint, ModelShareItem } from '@/contracts/console'
import { usePrefersReducedMotion } from '@/hooks/useMediaQuery'
import { formatChannelLabel } from '@/lib/formatters'
import type { AccountChannel, AccountEffectiveStatus } from '@/lib/routes'
import { cn } from '@/lib/utils'
import { getChannelBadgeVariant, getChannelColor } from './channelColors'

export type TrendChartStyle = 'area' | 'bar' | 'channels'
type BreakdownMode = 'models' | 'channels'

export interface OverviewChartsProps {
  chartRangeLabel: string
  chartStyle: TrendChartStyle
  onChartStyleChange: (nextStyle: TrendChartStyle) => void
  totalCallsInRange: number
  callTrend: CallTrendPoint[]
  modelShares: ModelShareItem[]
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
  chartRangeLabel,
  chartStyle,
  onChartStyleChange,
  totalCallsInRange,
  callTrend,
  modelShares,
  onDrilldownAccounts,
}: OverviewChartsProps) {
  const prefersReducedMotion = usePrefersReducedMotion()
  const [breakdownMode, setBreakdownMode] = useState<BreakdownMode>('models')
  const [hoveredKey, setHoveredKey] = useState<string | null>(null)
  const [solo, setSolo] = useState<string | null>(null)
  const gradientPrefix = useId().replace(/:/g, '')
  const successGradientId = `${gradientPrefix}-success`
  const failedGradientId = `${gradientPrefix}-failed`

  const totalSuccess = callTrend.reduce((sum, p) => sum + p.success, 0)
  const totalFailed = callTrend.reduce((sum, p) => sum + p.failedOrLimited, 0)

  const chartData = useMemo(
    () =>
      callTrend.map((point) => ({
        ...point,
        ch_chatgpt: point.channels.chatgpt,
        ch_vivify: point.channels.vivify,
        ch_igly: point.channels.igly,
      })),
    [callTrend],
  )

  const channelTotals = useMemo(() => {
    const map = new Map<AccountChannel, number>()
    for (const item of modelShares) {
      map.set(item.channel, (map.get(item.channel) ?? 0) + item.calls)
    }
    return CHANNEL_SERIES.map((series) => {
      const calls = map.get(series.key) ?? 0
      const sharePercent =
        totalCallsInRange > 0
          ? Math.round((calls / totalCallsInRange) * 1000) / 10
          : 0
      return { ...series, calls, sharePercent }
    }).sort((a, b) => b.calls - a.calls)
  }, [modelShares, totalCallsInRange])

  const showDots = callTrend.length <= 31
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

  const topModel = modelShares[0]
  const topChannel = channelTotals[0]

  return (
    <section
      aria-label="调用趋势与模型占比"
      className="grid grid-cols-1 gap-[12px] lg:grid-cols-12"
    >
      {/* 左卡（8 列）：调用趋势（面积 / 柱状 / 分渠道三态切换 + 底部可点 Solo 图例） */}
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
              {chartRangeLabel}
            </span>
          </div>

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
        </CardHeader>

        <CardContent className="flex flex-1 flex-col justify-between gap-2 pt-1 pb-3">
          <div
            className="h-[224px] w-full min-w-0 num-tabular"
            role="img"
            aria-label={`${chartRangeLabel}调用趋势${chartStyle === 'area' ? '面积图' : chartStyle === 'bar' ? '柱状图' : '分渠道曲线图'}，累计 ${totalCallsInRange} 次，其中成功 ${totalSuccess} 次，失败或限流 ${totalFailed} 次`}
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
                      hide={activeSolo !== null && activeSolo !== series.key}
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
                      onClick={() =>
                        setSolo(selected ? null : series.key)
                      }
                    >
                      <span
                        className="size-2 rounded-full"
                        style={{ backgroundColor: series.color }}
                        aria-hidden="true"
                      />
                      <span>
                        {series.label} {series.calls.toLocaleString('zh-CN')}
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
              <caption>{chartRangeLabel}调用趋势数值明细</caption>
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
        </CardContent>
      </Card>

      {/* 右卡（4 列）：模型 / 渠道双视角占比构成卡 */}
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
          <div className="space-y-3">
            {/* 顶部集中度摘要行（不重复罗列下方首行名称与 KPI 总调用） */}
            <div className="flex items-baseline justify-between gap-2 num-tabular">
              <div className="flex items-baseline gap-1.5">
                <span className="text-[20px] font-semibold leading-none tracking-tight text-[var(--foreground)]">
                  {breakdownMode === 'models'
                    ? topModel
                      ? `${topModel.sharePercent.toFixed(1)}%`
                      : '—'
                    : topChannel
                      ? `${topChannel.sharePercent.toFixed(1)}%`
                      : '—'}
                </span>
                <span className="text-[12px] text-[var(--muted-foreground)]">
                  {breakdownMode === 'models' ? 'Top 1 模型占比' : '主力渠道占比'}
                </span>
              </div>
              <span className="text-[12px] text-[var(--muted-foreground)]">
                {breakdownMode === 'models'
                  ? `${modelShares.length} 款活跃 · ${channelTotals.length} 渠道`
                  : `${channelTotals.length} 个活跃渠道`}
              </span>
            </div>

            {breakdownMode === 'models' ? (
              <>
                <div
                  className="flex h-2.5 w-full gap-[2px] overflow-hidden rounded-full bg-[var(--elevated)]"
                  role="img"
                  aria-label={`模型调用占比分布，共 ${modelShares.length} 款模型`}
                >
                  {modelShares.map((item, idx) => {
                    const color =
                      MODEL_SHARE_COLORS[idx] ?? 'var(--subtle-foreground)'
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

                <ul className="divide-y divide-[var(--border)]/70">
                  {modelShares.map((item, idx) => {
                    const color =
                      MODEL_SHARE_COLORS[idx] ?? 'var(--subtle-foreground)'
                    const dimmed =
                      hoveredKey !== null && hoveredKey !== item.model
                    return (
                      <li key={item.model}>
                        <button
                          type="button"
                          onMouseEnter={() => setHoveredKey(item.model)}
                          onMouseLeave={() => setHoveredKey(null)}
                          onClick={() =>
                            onDrilldownAccounts?.({ channel: item.channel })
                          }
                          className={cn(
                            'flex w-full cursor-pointer items-center justify-between gap-2 rounded-md px-1.5 py-[9px] text-left text-[12.5px] transition-colors',
                            hoveredKey === item.model && 'bg-[var(--hover)]',
                            dimmed && 'opacity-50',
                          )}
                        >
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
                            <Badge
                              variant={getChannelBadgeVariant(item.channel)}
                              className="inline-flex h-[18px] px-1.5 text-[10.5px] lg:hidden xl:inline-flex"
                            >
                              {formatChannelLabel(item.channel)}
                            </Badge>
                          </div>
                          <div className="flex shrink-0 items-baseline gap-2 num-tabular">
                            <span className="font-medium text-[var(--foreground)]">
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
              </>
            ) : (
              <>
                <div
                  className="flex h-2.5 w-full gap-[2px] overflow-hidden rounded-full bg-[var(--elevated)]"
                  role="img"
                  aria-label={`渠道调用占比分布，共 ${channelTotals.length} 个渠道`}
                >
                  {channelTotals.map((item) => {
                    const dimmed =
                      hoveredKey !== null && hoveredKey !== item.key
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
                    const dimmed =
                      hoveredKey !== null && hoveredKey !== item.key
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
              </>
            )}
          </div>
        </CardContent>
      </Card>
    </section>
  )
}
