import { Suspense, lazy, useMemo, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import {
  AlertTriangle,
  ArrowRight,
  Ban,
  CircleCheck,
  CircleMinus,
  Clock,
  HeartPulse,
  Info,
} from 'lucide-react'
import { Badge, type BadgeProps } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { RefreshButton } from '@/components/ui/refresh-button'
import type {
  ChannelOverviewItem,
  ChartRange,
  OverviewCallsScope,
  OverviewStatsRange,
} from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import { useDelayedLoading } from '@/hooks/useDelayedLoading'
import type { AccountChannel, AccountEffectiveStatus } from '@/lib/routes'
import { cn } from '@/lib/utils'
import { ChannelDetails } from './ChannelDetails'
import {
  DateRangePicker,
  formatRangeLabel,
  getUtc8TodayDay,
} from './DateRangePicker'
import { OverviewAnalysisTables } from './OverviewAnalysisTables'
import type { TrendChartStyle } from './OverviewCharts'
import { OverviewMetrics } from './OverviewMetrics'
import {
  formatUtc8DateTime,
  formatUtc8ShortTime,
  formatUtc8WindowBoundary,
  getCoverageBadgeMeta,
  serializeOverviewStatsRangeKey,
} from './overviewFormat'

const OverviewCharts = lazy(() => import('./OverviewCharts'))

export interface OverviewPageProps {
  onDrilldownAccounts: (params: {
    channel?: AccountChannel
    status?: AccountEffectiveStatus
  }) => void
  /** 仅测试注入固定 UTC+8 当日；生产环境默认动态计算 UTC+8 当日 */
  todayDay?: string
}

function getTopBarScopeBadge(scope: OverviewCallsScope): {
  label: string
  variant: NonNullable<BadgeProps['variant']>
} | null {
  switch (scope) {
    case 'sql':
      return { label: 'SQL 汇总', variant: 'info' }
    case 'window':
      return { label: '窗口样本（非全区间）', variant: 'limited' }
    case 'unavailable':
      return { label: '口径不可用', variant: 'abnormal' }
    case 'demo':
      return null
  }
}

function toLegacyChartRange(
  range: OverviewStatsRange,
  todayDay: string | undefined,
): ChartRange {
  if (typeof range !== 'string') return range
  if (range === '24h' || range === '7d') return range
  const base = todayDay ?? getUtc8TodayDay()
  if (range === 'today') return { start: base, end: base }
  const dayMs = 86_400_000
  const shift = (days: number) =>
    new Date(Date.parse(`${base}T00:00:00Z`) + days * dayMs)
      .toISOString()
      .slice(0, 10)
  if (range === '30d') return { start: shift(-29), end: base }
  if (range === '90d') return { start: shift(-89), end: base }
  return { start: `${base.slice(0, 7)}-01`, end: base }
}

function ChartSkeleton() {
  return (
    <div
      className="grid grid-cols-1 gap-[12px] lg:grid-cols-12"
      aria-busy="true"
      aria-label="正在加载图表"
    >
      <Card className="console-skeleton h-[312px] lg:col-span-8" />
      <Card className="console-skeleton h-[312px] lg:col-span-4" />
    </div>
  )
}

function channelRibbonSummary(item: ChannelOverviewItem): {
  detail: string
  targetStatus?: AccountEffectiveStatus
  dotClass: string
  chipClass: string
} {
  if (item.healthStatus === 'empty' || item.counts.total === 0) {
    return {
      detail: '无账号',
      dotClass: 'bg-[var(--status-disabled-bar)]',
      chipClass:
        'border-[var(--border)] bg-[var(--canvas)]/70 text-[var(--muted-foreground)] hover:border-[var(--border-strong)] hover:bg-[var(--hover)]',
    }
  }
  if (item.healthStatus === 'disabled') {
    return {
      detail: '全部禁用',
      targetStatus: 'disabled',
      dotClass: 'bg-[var(--status-disabled-bar)]',
      chipClass:
        'border-[var(--status-disabled-border)] bg-[var(--status-disabled-bg)]/55 text-[var(--muted-foreground)] hover:bg-[var(--status-disabled-bg)]',
    }
  }
  if (item.counts.abnormal > 0 || item.healthStatus === 'attention') {
    const parts = [`${item.counts.abnormal} 异常`]
    if (item.counts.limited > 0) parts.push(`${item.counts.limited} 限流`)
    return {
      detail: parts.join(' · '),
      targetStatus: 'abnormal',
      dotClass: 'bg-[var(--status-abnormal-bar)]',
      chipClass:
        'border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/55 text-[var(--foreground)] hover:bg-[var(--status-abnormal-bg)]',
    }
  }
  if (item.counts.limited > 0 || item.healthStatus === 'degraded') {
    return {
      detail: `${item.counts.limited} 限流`,
      targetStatus: 'limited',
      dotClass: 'bg-[var(--status-limited-bar)]',
      chipClass:
        'border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/55 text-[var(--foreground)] hover:bg-[var(--status-limited-bg)]',
    }
  }
  return {
    detail: `${item.counts.normal}/${item.counts.total} 可用`,
    dotClass: 'bg-[var(--status-normal-bar)]',
    chipClass:
      'border-[var(--border)] bg-[var(--canvas)]/70 text-[var(--foreground)] hover:border-[var(--border-strong)] hover:bg-[var(--hover)]',
  }
}

function HealthRibbon({
  snapshotAt,
  channels,
  onDrilldownAccounts,
}: {
  snapshotAt: string
  channels: ChannelOverviewItem[]
  onDrilldownAccounts: OverviewPageProps['onDrilldownAccounts']
}) {
  const problemChannels = channels.filter(
    (item) =>
      item.healthStatus === 'attention' || item.healthStatus === 'degraded',
  )
  const healthyChannels = channels.filter(
    (item) => item.healthStatus === 'healthy',
  )
  const hasAbnormal = channels.some((item) => item.healthStatus === 'attention')
  const hasDegraded = problemChannels.length > 0
  const allDisabled =
    channels.length > 0 &&
    channels.every((item) => item.healthStatus === 'disabled')
  const allInactive =
    channels.length === 0 ||
    channels.every(
      (item) =>
        item.healthStatus === 'empty' || item.healthStatus === 'disabled',
    )

  const summaryBadge: {
    variant: NonNullable<BadgeProps['variant']>
    icon: typeof CircleCheck
    text: string
  } = hasAbnormal
    ? {
        variant: 'abnormal',
        icon: AlertTriangle,
        text: `${problemChannels.length}/${channels.length} 渠道需关注`,
      }
    : hasDegraded
      ? {
          variant: 'limited',
          icon: AlertTriangle,
          text: `${problemChannels.length}/${channels.length} 渠道需关注`,
        }
      : allDisabled
        ? {
            variant: 'disabled',
            icon: Ban,
            text: '全部已禁用',
          }
        : allInactive
          ? {
              variant: 'neutral',
              icon: CircleMinus,
              text: '暂无活跃账号',
            }
          : healthyChannels.length < channels.length
            ? {
                variant: 'normal',
                icon: CircleCheck,
                text: `${healthyChannels.length}/${channels.length} 渠道可用`,
              }
            : {
                variant: 'normal',
                icon: CircleCheck,
                text: `${channels.length} 个渠道运行健康`,
              }

  const SummaryIcon = summaryBadge.icon

  // 渠道超过 6 个时仅展露需关注渠道并折叠其余汇总，避免细带膨胀换行。
  const visibleChannels =
    channels.length <= 6
      ? channels
      : (problemChannels.length > 0 ? problemChannels : channels).slice(0, 4)
  const visibleSet = new Set(visibleChannels.map((item) => item.channel))
  const hiddenChannels =
    channels.length > 6
      ? channels.filter((item) => !visibleSet.has(item.channel))
      : []
  const hiddenCount = hiddenChannels.length
  const hiddenAllHealthy =
    hiddenCount > 0 &&
    hiddenChannels.every((item) => item.healthStatus === 'healthy')

  return (
    <Card className="flex flex-wrap items-center gap-2 px-3.5 py-2 text-[12px] num-tabular">
      <span className="inline-flex items-center gap-1.5 font-medium text-[var(--foreground)]">
        <HeartPulse
          size={14}
          className={cn(
            'shrink-0',
            hasAbnormal
              ? 'text-[var(--status-abnormal)]'
              : hasDegraded
                ? 'text-[var(--status-limited)]'
                : allDisabled || allInactive
                  ? 'text-[var(--status-disabled)]'
                  : 'text-[var(--status-normal-bar)]',
          )}
          aria-hidden="true"
        />
        <span>渠道健康</span>
      </span>

      <span className="h-3.5 w-px bg-[var(--border)]" aria-hidden="true" />

      <Badge
        variant={summaryBadge.variant}
        className="h-6 rounded-full px-2.5 text-[11.5px]"
      >
        <SummaryIcon size={12} aria-hidden="true" />
        <span>{summaryBadge.text}</span>
      </Badge>

      <div className="flex flex-wrap items-center gap-1.5">
        {visibleChannels.map((item) => {
          const meta = channelRibbonSummary(item)
          return (
            <button
              key={item.channel}
              type="button"
              aria-label={`健康摘要：${item.label} ${meta.detail}`}
              onClick={() =>
                onDrilldownAccounts(
                  meta.targetStatus
                    ? { channel: item.channel, status: meta.targetStatus }
                    : { channel: item.channel },
                )
              }
              className={cn(
                'inline-flex h-6 cursor-pointer items-center gap-1.5 rounded-full border px-2.5 text-[11.5px] leading-none transition-colors',
                meta.chipClass,
              )}
            >
              <span
                className={cn('size-1.5 shrink-0 rounded-full', meta.dotClass)}
                aria-hidden="true"
              />
              <span className="font-medium">{item.label}</span>
              <span className="text-[var(--muted-foreground)]">
                {meta.detail}
              </span>
            </button>
          )
        })}
        {hiddenCount > 0 && (
          <span className="inline-flex h-6 items-center rounded-full border border-[var(--border)] bg-[var(--canvas)]/70 px-2.5 text-[11.5px] text-[var(--muted-foreground)]">
            {hiddenAllHealthy
              ? `其余 ${hiddenCount} 个渠道健康`
              : `其余 ${hiddenCount} 个渠道`}
          </span>
        )}
      </div>

      <span
        className="ml-auto inline-flex items-center gap-1 text-[11.5px] text-[var(--muted-foreground)]"
        title={`号池快照 · ${snapshotAt}`}
      >
        <Clock size={12} aria-hidden="true" />
        <span>号池快照 · {formatUtc8ShortTime(snapshotAt)}</span>
      </span>
    </Card>
  )
}

function QueryErrorAlert({
  heading,
  message,
  retrying,
  onRetry,
}: {
  heading: string
  message: string
  retrying: boolean
  onRetry: () => void
}) {
  return (
    <Card
      role="alert"
      className="flex items-center gap-3 border-[var(--status-limited-border)] p-3"
    >
      <AlertTriangle
        size={16}
        className="shrink-0 text-[var(--status-limited)]"
        aria-hidden="true"
      />
      <div className="min-w-0 flex-1 text-[13px]">
        <h2 className="font-medium">{heading}</h2>
        <p className="text-[12px] text-[var(--muted-foreground)]">{message}</p>
      </div>
      <Button
        size="sm"
        variant="secondary"
        onClick={onRetry}
        disabled={retrying}
      >
        重试
      </Button>
    </Card>
  )
}

export function OverviewPage({
  onDrilldownAccounts,
  todayDay,
}: OverviewPageProps) {
  const { dataSource } = useConsoleServices()
  const session = useAuthSession()
  const queryClient = useQueryClient()

  const pickerMode = dataSource.mode === 'real' ? 'real' : 'demo'
  // 真实模式下具备 getOverviewStats 时一律走 F2 派生聚合统计；
  // 演示模式（__DEMO_MODE__）或仅注入旧 getOverviewCalls 的兼容单测走旧读取通道。
  const useDerivedStats =
    pickerMode === 'real' && typeof dataSource.getOverviewStats === 'function'
  const resolvedTodayDay =
    todayDay ?? (pickerMode === 'real' ? getUtc8TodayDay() : undefined)
  const defaultRange: OverviewStatsRange = useDerivedStats
    ? '24h'
    : pickerMode === 'real'
      ? { start: resolvedTodayDay!, end: resolvedTodayDay! }
      : '24h'

  const rangeKey = ['overview-range', session.sessionEpoch] as const
  const [chartRange, setChartRange] = useState<OverviewStatsRange>(() => {
    const cached = queryClient.getQueryData<OverviewStatsRange>(rangeKey)
    if (!cached) return defaultRange
    if (pickerMode === 'real' && !useDerivedStats && cached === '24h') {
      return defaultRange
    }
    return cached
  })
  const [chartStyle, setChartStyle] = useState<TrendChartStyle>('area')

  const effectiveRange: OverviewStatsRange =
    pickerMode === 'real' && !useDerivedStats && chartRange === '24h'
      ? defaultRange
      : chartRange
  const rangeCacheKey = serializeOverviewStatsRangeKey(effectiveRange)
  const legacyChartRange = useMemo(
    () => toLegacyChartRange(effectiveRange, resolvedTodayDay),
    [effectiveRange, resolvedTodayDay],
  )

  // 三路独立查询：日期切换仅变更 stats/calls 缓存键，不重发也不卸载号池与渠道快照。
  const poolQuery = useQuery({
    queryKey: ['overview', session.sessionEpoch, 'pool'] as const,
    queryFn: ({ signal }) => dataSource.getAccountPoolSummary(signal),
    enabled: session.authenticated,
    retry: false,
    staleTime: 60_000,
  })

  const channelsQuery = useQuery({
    queryKey: ['overview', session.sessionEpoch, 'channels'] as const,
    queryFn: ({ signal }) => dataSource.getChannelCatalog(signal),
    enabled: session.authenticated,
    retry: false,
    staleTime: 60_000,
  })

  const statsQuery = useQuery({
    queryKey: [
      'overview',
      session.sessionEpoch,
      'stats',
      rangeCacheKey,
    ] as const,
    queryFn: ({ signal }) =>
      dataSource.getOverviewStats!(effectiveRange, signal),
    enabled: session.authenticated && useDerivedStats,
    retry: false,
    staleTime: 60_000,
  })

  const callsQuery = useQuery({
    queryKey: [
      'overview',
      session.sessionEpoch,
      'calls',
      rangeCacheKey,
    ] as const,
    queryFn: ({ signal }) =>
      dataSource.getOverviewCalls(legacyChartRange, signal),
    enabled: session.authenticated && !useDerivedStats,
    retry: false,
    staleTime: 60_000,
  })

  const pool = poolQuery.data
  // 禁止跨键借值：异键切换读取中或失败时必为 undefined；同键刷新失败保留同键缓存。
  const stats = useDerivedStats ? statsQuery.data : undefined
  const calls = !useDerivedStats ? callsQuery.data : undefined

  const activeAnalyticsQuery = useDerivedStats ? statsQuery : callsQuery
  const hasAnalyticsData = Boolean(stats || calls)

  const mergedChannels = useMemo<ChannelOverviewItem[]>(() => {
    if (!pool) return []
    const catalogById = new Map(
      (channelsQuery.data?.channels ?? []).map((entry) => [entry.id, entry]),
    )
    return pool.channels.map((item) => {
      const catalog = catalogById.get(item.channel)
      if (!catalog) return item
      return {
        ...item,
        label: catalog.name.trim() || item.label,
        routesLabel: catalog.routesLabel.trim() || item.routesLabel,
      }
    })
  }, [pool, channelsQuery.data])

  const channelCatalogMap = useMemo(() => {
    const map = new Map<string, string>()
    for (const item of mergedChannels) {
      map.set(item.channel, item.label)
    }
    for (const entry of channelsQuery.data?.channels ?? []) {
      if (!map.has(entry.id) && entry.name.trim()) {
        map.set(entry.id, entry.name.trim())
      }
    }
    return map
  }, [mergedChannels, channelsQuery.data])

  const hasAnyData = Boolean(pool || hasAnalyticsData)
  const isAnyFetching =
    poolQuery.isFetching ||
    channelsQuery.isFetching ||
    activeAnalyticsQuery.isFetching

  const showInitialSkeleton = useDelayedLoading(
    session.authenticated &&
      !hasAnyData &&
      (poolQuery.isPending || activeAnalyticsQuery.isPending),
    150,
  )
  const showAnalyticsSkeleton = useDelayedLoading(
    session.authenticated &&
      Boolean(pool) &&
      !hasAnalyticsData &&
      activeAnalyticsQuery.isPending,
    150,
  )

  const topCoverageBadge = stats ? getCoverageBadgeMeta(stats.coverage) : null
  const topLegacyScopeBadge =
    !useDerivedStats && calls ? getTopBarScopeBadge(calls.scope) : null
  const activeRangeLabel = formatRangeLabel(effectiveRange, {
    mode: pickerMode,
    todayDay: resolvedTodayDay,
    supportsRolling24h: useDerivedStats || pickerMode === 'demo',
  })

  const statsBoundaryText = stats
    ? formatUtc8WindowBoundary(stats.from, stats.toExclusive)
    : null
  const statsCutoffTimestamp =
    stats?.coverage.watermarkAt ?? stats?.asOf ?? null
  const hasQueueLossWarning = Boolean(
    stats &&
      (stats.coverage.logDroppedCount > 0 ||
        stats.coverage.logUncertainCount > 0),
  )

  const analyticsErrorAlert = activeAnalyticsQuery.isError ? (
    <QueryErrorAlert
      heading={
        hasAnalyticsData
          ? '调用统计刷新失败，当前展示为上次缓存数据（可能已过期）'
          : `${activeRangeLabel}调用统计读取失败`
      }
      message={
        activeAnalyticsQuery.error instanceof Error
          ? activeAnalyticsQuery.error.message
          : '调用统计读取失败'
      }
      retrying={activeAnalyticsQuery.isFetching}
      onRetry={() => void activeAnalyticsQuery.refetch()}
    />
  ) : null

  return (
    <div className="space-y-[12px]">
      {/* 第一段：DawmUI 单行紧凑控制条 */}
      <Card className="flex flex-wrap items-center justify-between gap-2 px-3 py-2">
        <div className="flex min-w-0 flex-wrap items-center gap-2">
          <DateRangePicker
            mode={pickerMode}
            todayDay={resolvedTodayDay}
            supportsRolling24h={useDerivedStats || pickerMode === 'demo'}
            value={effectiveRange}
            onChange={(range) => {
              queryClient.setQueryData(rangeKey, range)
              setChartRange(range)
            }}
          />

          {topCoverageBadge && (
            <Badge
              variant={topCoverageBadge.variant}
              className="h-6 rounded-full px-2.5 text-[11px]"
            >
              {topCoverageBadge.label}
            </Badge>
          )}
          {topLegacyScopeBadge && (
            <Badge
              variant={topLegacyScopeBadge.variant}
              className="h-6 rounded-full px-2.5 text-[11px]"
            >
              {topLegacyScopeBadge.label}
            </Badge>
          )}

          {statsBoundaryText && (
            <span
              className="truncate text-[12px] text-[var(--muted-foreground)] num-tabular"
              title={`统计窗口（左闭右开）：${statsBoundaryText}`}
            >
              {statsBoundaryText}
            </span>
          )}
          {!stats && calls?.chartWindowDescription && (
            <span className="hidden truncate text-[12px] text-[var(--muted-foreground)] num-tabular xl:inline">
              {calls.chartWindowDescription}
            </span>
          )}

          {stats && statsCutoffTimestamp && (
            <span
              className="inline-flex items-center gap-1 text-[11.5px] text-[var(--muted-foreground)] num-tabular"
              title={
                stats.coverage.watermarkAt
                  ? `统计截止 · ${formatUtc8DateTime(stats.coverage.watermarkAt, { includeSeconds: true })} (UTC+8)｜查询时间 · ${formatUtc8DateTime(stats.asOf, { includeSeconds: true })} (UTC+8)`
                  : `统计水位未就绪｜查询时间 · ${formatUtc8DateTime(stats.asOf, { includeSeconds: true })} (UTC+8)`
              }
            >
              <Clock size={12} aria-hidden="true" />
              <span>
                {stats.coverage.watermarkAt ? '统计截止' : '统计刷新'} ·{' '}
                {formatUtc8ShortTime(statsCutoffTimestamp)}
              </span>
            </span>
          )}
          {!stats && calls?.fetchedAt && (
            <span
              className="inline-flex items-center gap-1 text-[11.5px] text-[var(--muted-foreground)] num-tabular"
              title={`调用统计 · ${calls.fetchedAt}`}
            >
              <Clock size={12} aria-hidden="true" />
              <span>调用统计 · {formatUtc8ShortTime(calls.fetchedAt)}</span>
            </span>
          )}
        </div>

        <div className="ml-auto flex items-center gap-2">
          <RefreshButton
            label="刷新概览"
            disabled={isAnyFetching || !session.authenticated}
            onRefresh={() =>
              Promise.allSettled([
                poolQuery.refetch(),
                channelsQuery.refetch(),
                activeAnalyticsQuery.refetch(),
              ])
            }
          />
          <Button
            size="sm"
            variant="primary"
            className="h-9 gap-1.5 px-3 text-[12.5px]"
            onClick={() => onDrilldownAccounts({})}
          >
            <span>账号池管理</span>
            <ArrowRight size={13} aria-hidden="true" />
          </Button>
        </div>
      </Card>

      {poolQuery.isError && (
        <QueryErrorAlert
          heading={
            pool
              ? '号池快照刷新失败，当前展示为上次缓存快照（可能已过期）'
              : '号池快照读取失败'
          }
          message={
            poolQuery.error instanceof Error
              ? poolQuery.error.message
              : '号池快照读取失败'
          }
          retrying={poolQuery.isFetching || channelsQuery.isFetching}
          onRetry={() => {
            void poolQuery.refetch()
            if (channelsQuery.isError) {
              void channelsQuery.refetch()
            }
          }}
        />
      )}

      {!hasAnyData && analyticsErrorAlert}

      {!hasAnyData &&
        (poolQuery.isPending || activeAnalyticsQuery.isPending) &&
        (showInitialSkeleton ? (
          <div
            data-testid="overview-skeleton"
            aria-busy="true"
            className="space-y-[12px]"
          >
            <Card className="console-skeleton h-[92px]" />
            <Card className="console-skeleton h-[42px]" />
            <ChartSkeleton />
          </div>
        ) : (
          <div
            className="min-h-[460px]"
            aria-busy="true"
            aria-label="正在读取概览快照"
          />
        ))}

      {hasAnyData && (
        <>
          {/* 第二段：无缝 5 列 KPI 整条 + 紧贴渠道健康胶囊细带 */}
          <div className="space-y-[10px]">
            <OverviewMetrics
              pool={pool}
              poolFailed={poolQuery.isError && !pool}
              channels={mergedChannels}
              stats={stats}
              calls={calls}
              onDrilldownAccounts={onDrilldownAccounts}
            />
            {pool && (
              <HealthRibbon
                snapshotAt={pool.snapshotAt}
                channels={mergedChannels}
                onDrilldownAccounts={onDrilldownAccounts}
              />
            )}
          </div>

          {analyticsErrorAlert}

          {hasQueueLossWarning && stats && (
            <Card
              role="status"
              className="flex items-start gap-2.5 border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/30 px-3.5 py-2.5 text-[12px] num-tabular"
            >
              <Info
                size={15}
                className="mt-0.5 shrink-0 text-[var(--status-limited)]"
                aria-hidden="true"
              />
              <p className="leading-relaxed text-[var(--foreground)]">
                异步日志队列提示：当前统计周期内检测到日志队列丢弃{' '}
                <strong>
                  {stats.coverage.logDroppedCount.toLocaleString('zh-CN')}
                </strong>{' '}
                条
                {stats.coverage.logUncertainCount > 0
                  ? `、提交状态不明 ${stats.coverage.logUncertainCount.toLocaleString('zh-CN')} 条`
                  : ''}
                ；概览数值反映已落库的<strong>已记录调用</strong>
                ，不等同于无损全量流水或计费账本。
              </p>
            </Card>
          )}

          {/* 第三段：8:4 调用趋势与模型占比 */}
          {hasAnalyticsData ? (
            <Suspense fallback={<ChartSkeleton />}>
              <OverviewCharts
                stats={stats}
                calls={calls}
                channelCatalogMap={channelCatalogMap}
                chartStyle={chartStyle}
                onChartStyleChange={setChartStyle}
                onDrilldownAccounts={onDrilldownAccounts}
              />
            </Suspense>
          ) : (
            activeAnalyticsQuery.isPending &&
            (showAnalyticsSkeleton ? (
              <ChartSkeleton />
            ) : (
              <div className="min-h-[312px]" aria-busy="true" />
            ))
          )}

          {/* 第四段：模型排行与分渠道调用分析（紧随趋势区，不挤占首屏 8:4 重心） */}
          {stats && (
            <OverviewAnalysisTables
              stats={stats}
              channelCatalogMap={channelCatalogMap}
              onDrilldownAccounts={onDrilldownAccounts}
            />
          )}

          {/* 第五段：1:1 渠道账号与渠道余额吸顶双栏明细 */}
          {pool && (
            <ChannelDetails
              mode={pickerMode}
              channels={mergedChannels}
              stats={stats}
              calls={calls}
              onDrilldownAccounts={onDrilldownAccounts}
            />
          )}
        </>
      )}
    </div>
  )
}
