import { Suspense, lazy, useCallback, useMemo, useRef, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { AlertTriangle, ArrowRight, Info } from 'lucide-react'
import { ClearFiltersButton } from '@/components/console/ClearFiltersButton'
import { RefreshIconButton } from '@/components/console/RefreshIconButton'
import type { ConsoleNavPath } from '@/components/layout/ConsoleShell'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from '@/components/ui/tooltip'
import type {
  ChannelOverviewItem,
  ChartRange,
  OverviewStatsRange,
} from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import { useDelayedLoading } from '@/hooks/useDelayedLoading'
import { useConsoleReturnRestore } from '@/lib/consoleHandoff'
import type { AccountChannel, AccountEffectiveStatus } from '@/lib/routes'
import { ChannelDetails } from './ChannelDetails'
import {
  DateRangePicker,
  formatRangeLabel,
  getUtc8TodayDay,
} from './DateRangePicker'
import type { TrendChartStyle } from './OverviewCharts'
import { OverviewMetrics } from './OverviewMetrics'
import { OVERVIEW_RECENT_OPS_QUERY_ROOT } from './RecentOpsCard'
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
  /** 可选控制台路由导航回调（用于「近期异常与待核验」快捷入口直达） */
  onNavigate?: (to: ConsoleNavPath) => void
  /** 仅测试注入固定 UTC+8 当日；生产环境默认动态计算 UTC+8 当日 */
  todayDay?: string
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
      className="grid grid-cols-1 gap-3 lg:grid-cols-12"
      aria-busy="true"
      aria-label="正在加载图表"
    >
      <Card className="console-skeleton h-[312px] lg:col-span-8" />
      <Card className="console-skeleton h-[312px] lg:col-span-4" />
    </div>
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
      className="flex items-center gap-3 border-[var(--status-limited-border)] px-3.5 py-2.5"
    >
      <AlertTriangle
        className="size-4 shrink-0 text-[var(--status-limited)]"
        strokeWidth={1.75}
        aria-hidden="true"
      />
      <div className="min-w-0 flex-1 text-[13px]">
        <h2 className="font-medium text-[var(--foreground)]">{heading}</h2>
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

/**
 * 概览数据看板（对齐 JoverReg 四段式标准骨架）：
 * - 第一段：单行紧凑控制条（DateRangePicker + 动态重置 + ⓘ 口径说明 | RefreshIconButton + 账号管理）；
 * - 第二段：严格 5 列等宽 KPI 整条 + 账号健康胶囊细带；
 * - 第三段：8:4 调用趋势与聚合模型/渠道圆环占比排行卡；
 * - 第四段：1:1 渠道状态（账号/余额切换）与「近期异常与待核验」运维快捷卡。
 */
export function OverviewPage({
  onDrilldownAccounts,
  onNavigate,
  todayDay,
}: OverviewPageProps) {
  const { dataSource } = useConsoleServices()
  const session = useAuthSession()
  const queryClient = useQueryClient()
  const rangeTriggerRef = useRef<HTMLButtonElement | null>(null)

  const useDerivedStats = typeof dataSource.getOverviewStats === 'function'
  const resolvedTodayDay = todayDay ?? getUtc8TodayDay()
  const defaultRange: OverviewStatsRange = useDerivedStats
    ? '24h'
    : { start: resolvedTodayDay, end: resolvedTodayDay }

  const rangeKey = ['overview-range', session.sessionEpoch] as const
  const [chartRange, setChartRange] = useState<OverviewStatsRange>(() => {
    const cached = queryClient.getQueryData<OverviewStatsRange>(rangeKey)
    if (!cached) return defaultRange
    if (!useDerivedStats && cached === '24h') {
      return defaultRange
    }
    return cached
  })
  const [chartStyle, setChartStyle] = useState<TrendChartStyle>('area')

  const effectiveRange: OverviewStatsRange =
    !useDerivedStats && chartRange === '24h' ? defaultRange : chartRange
  const rangeCacheKey = serializeOverviewStatsRangeKey(effectiveRange)
  const defaultRangeKey = serializeOverviewStatsRangeKey(defaultRange)
  const isNonDefaultRange = rangeCacheKey !== defaultRangeKey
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

  const hasRecentOpsCapability =
    typeof dataSource.getMonitorRealtime === 'function' ||
    typeof dataSource.listImageTasks === 'function'
  const [recentOpsSettledEpoch, setRecentOpsSettledEpoch] = useState<
    number | null
  >(null)
  const handleRecentOpsSettled = useCallback(() => {
    setRecentOpsSettledEpoch(session.sessionEpoch)
  }, [session.sessionEpoch])
  const recentOpsReady =
    !hasRecentOpsCapability || recentOpsSettledEpoch === session.sessionEpoch
  const overviewReturnDomReady =
    !poolQuery.isPending &&
    !activeAnalyticsQuery.isPending &&
    (!pool || recentOpsReady)

  useConsoleReturnRestore('/', {
    sessionEpoch: session.sessionEpoch,
    ready: session.authenticated,
    domReady: overviewReturnDomReady,
  })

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
  const isRefreshStale =
    (poolQuery.isError && Boolean(pool)) ||
    (activeAnalyticsQuery.isError && hasAnalyticsData)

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

  const activeRangeLabel = formatRangeLabel(effectiveRange, {
    todayDay: resolvedTodayDay,
    supportsRolling24h: useDerivedStats,
  })

  const statsBoundaryText = stats
    ? formatUtc8WindowBoundary(stats.from, stats.toExclusive)
    : null
  const statsCutoffTimestamp =
    stats?.coverage.watermarkAt ?? stats?.asOf ?? null
  const showDegradedCoveragePill = Boolean(
    stats && (stats.coverage.status !== 'ready' || !stats.coverage.complete),
  )
  const degradedCoverageBadge = showDegradedCoveragePill && stats
    ? getCoverageBadgeMeta(stats.coverage)
    : null
  const hasQueueLossWarning = Boolean(
    stats &&
      (stats.coverage.logDroppedCount > 0 ||
        stats.coverage.logUncertainCount > 0),
  )

  const scopeInfoLines = useMemo(() => {
    const lines: string[] = []
    if (stats) {
      if (statsBoundaryText && statsBoundaryText !== '—') {
        lines.push(`统计窗口：${statsBoundaryText}`)
      }
      if (statsCutoffTimestamp) {
        const prefix = stats.coverage.watermarkAt ? '统计截止' : '统计刷新'
        lines.push(
          `${prefix}：${formatUtc8DateTime(statsCutoffTimestamp, { includeSeconds: true })} (UTC+8)`,
        )
      }
      lines.push('口径：按已记录调用聚合，未覆盖时段断开不补零')
    } else if (calls) {
      if (calls.chartWindowDescription) {
        lines.push(`统计窗口：${calls.chartWindowDescription}`)
      }
      if (calls.fetchedAt) {
        lines.push(`最近刷新：${formatUtc8ShortTime(calls.fetchedAt)} (UTC+8)`)
      }
    }
    return lines
  }, [stats, statsBoundaryText, statsCutoffTimestamp, calls])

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
    <div className="flex w-full min-w-0 flex-col gap-3">
      {/* 第一段：单行紧凑控制条（时间范围 + 动态恢复默认 + ⓘ 口径说明 | 棘轮刷新 + 账号管理） */}
      <div
        data-slot="overview-control-bar"
        className="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-[var(--border)] bg-[var(--card)] px-3 py-2 shadow-[var(--elevation-sm)]"
      >
        <div className="flex min-w-0 flex-wrap items-center gap-2">
          <DateRangePicker
            triggerRef={rangeTriggerRef}
            todayDay={resolvedTodayDay}
            supportsRolling24h={useDerivedStats}
            value={effectiveRange}
            onChange={(range) => {
              queryClient.setQueryData(rangeKey, range)
              setChartRange(range)
            }}
          />

          <ClearFiltersButton
            visible={isNonDefaultRange}
            dataSlot="overview-filter-reset"
            label="恢复默认时间范围"
            focusAfterClearRef={rangeTriggerRef}
            onClear={() => {
              queryClient.setQueryData(rangeKey, defaultRange)
              setChartRange(defaultRange)
            }}
          />

          {degradedCoverageBadge && (
            <Badge
              variant={degradedCoverageBadge.variant}
              className="h-6 rounded-full px-2.5 text-[11px]"
            >
              {degradedCoverageBadge.label}
            </Badge>
          )}

          {scopeInfoLines.length > 0 && (
            <Tooltip>
              <TooltipTrigger asChild>
                <button
                  type="button"
                  aria-label="统计口径说明"
                  className="inline-flex size-7 shrink-0 cursor-pointer items-center justify-center rounded-md text-[var(--muted-foreground)] transition-colors outline-none hover:bg-[var(--elevated)] hover:text-[var(--foreground)] focus-visible:ring-2 focus-visible:ring-[var(--focus-ring)]"
                >
                  <Info
                    className="size-3.5"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                </button>
              </TooltipTrigger>
              <TooltipContent
                side="bottom"
                align="start"
                className="max-w-xs space-y-1 py-2 text-[11.5px] leading-relaxed font-normal num-tabular"
              >
                {scopeInfoLines.map((line) => (
                  <div key={line}>{line}</div>
                ))}
              </TooltipContent>
            </Tooltip>
          )}
        </div>

        <div className="ml-auto flex items-center gap-2">
          <RefreshIconButton
            fetching={isAnyFetching}
            stale={isRefreshStale}
            label="刷新概览"
            disabled={!session.authenticated}
            onRefresh={async () => {
              const results = await Promise.allSettled([
                poolQuery.refetch(),
                channelsQuery.refetch(),
                activeAnalyticsQuery.refetch(),
              ])
              void queryClient.invalidateQueries({
                queryKey: [
                  OVERVIEW_RECENT_OPS_QUERY_ROOT,
                  session.sessionEpoch,
                ],
              })
              return results
            }}
          />
          <Button
            size="sm"
            variant="primary"
            className="h-8 gap-1.5 rounded-lg px-3 text-[12.5px]"
            onClick={() => onDrilldownAccounts({})}
          >
            <span>账号池管理</span>
            <ArrowRight
              className="size-3.5"
              strokeWidth={1.75}
              aria-hidden="true"
            />
          </Button>
        </div>
      </div>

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
            className="space-y-3"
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
          {/* 第二段：严格 5 列等宽 KPI 整条 + 账号健康胶囊细带 */}
          <OverviewMetrics
            pool={pool}
            poolFailed={poolQuery.isError && !pool}
            channels={mergedChannels}
            stats={stats}
            calls={calls}
            onDrilldownAccounts={onDrilldownAccounts}
          />

          {analyticsErrorAlert}

          {hasQueueLossWarning && stats && (
            <Card
              role="status"
              className="flex items-start gap-2.5 border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/30 px-3.5 py-2.5 text-[12px] num-tabular"
            >
              <Info
                className="mt-0.5 size-3.5 shrink-0 text-[var(--status-limited)]"
                strokeWidth={1.75}
                aria-hidden="true"
              />
              <p className="leading-relaxed text-[var(--foreground)]">
                日志记录提示：所选区间内检测到{' '}
                <strong>
                  {stats.coverage.logDroppedCount.toLocaleString('zh-CN')}
                </strong>{' '}
                条记录未能完整入库
                {stats.coverage.logUncertainCount > 0
                  ? `（含 ${stats.coverage.logUncertainCount.toLocaleString('zh-CN')} 条状态未确认）`
                  : ''}
                ，概览统计仅反映已记录调用。
              </p>
            </Card>
          )}

          {/* 第三段：8:4 调用趋势与模型/渠道占比 */}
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

          {/* 第四段：1:1 渠道状态（账号/余额切换）与「近期异常与待核验」运维快捷卡 */}
          {pool && (
            <ChannelDetails
              channels={mergedChannels}
              stats={stats}
              calls={calls}
              onDrilldownAccounts={onDrilldownAccounts}
              onNavigate={onNavigate}
              onRecentOpsSettled={handleRecentOpsSettled}
            />
          )}
        </>
      )}
    </div>
  )
}
