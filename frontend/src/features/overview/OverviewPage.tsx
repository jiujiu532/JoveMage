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
} from 'lucide-react'
import { Badge, type BadgeProps } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { RefreshButton } from '@/components/ui/refresh-button'
import type {
  ChannelOverviewItem,
  ChartRange,
  OverviewCallsScope,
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
import { OverviewMetrics } from './OverviewMetrics'
import type { TrendChartStyle } from './OverviewCharts'

const OverviewCharts = lazy(() => import('./OverviewCharts'))

export interface OverviewPageProps {
  onDrilldownAccounts: (params: {
    channel?: AccountChannel
    status?: AccountEffectiveStatus
  }) => void
  /** 仅测试注入固定 UTC+8 当日；生产环境默认动态计算 UTC+8 当日 */
  todayDay?: string
}

function serializeRangeKey(range: ChartRange): string {
  if (range === '24h' || range === '7d') return range
  return `${range.start}..${range.end}`
}

function formatShortTimestamp(ts: string): string {
  if (!ts) return '—'
  if (ts.includes(' ')) {
    return ts.split(' ').at(-1) ?? ts
  }
  const parsed = Date.parse(ts)
  if (!Number.isNaN(parsed)) {
    return new Date(parsed + 8 * 60 * 60 * 1000).toISOString().slice(11, 19)
  }
  return ts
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
        <span>号池快照 · {formatShortTimestamp(snapshotAt)}</span>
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
  const resolvedTodayDay =
    todayDay ?? (pickerMode === 'real' ? getUtc8TodayDay() : undefined)
  const defaultRange: ChartRange =
    pickerMode === 'real'
      ? { start: resolvedTodayDay!, end: resolvedTodayDay! }
      : '24h'

  const rangeKey = ['overview-range', session.sessionEpoch] as const
  const [chartRange, setChartRange] = useState<ChartRange>(() => {
    const cached = queryClient.getQueryData<ChartRange>(rangeKey)
    if (!cached) return defaultRange
    if (pickerMode === 'real' && cached === '24h') return defaultRange
    return cached
  })
  const [chartStyle, setChartStyle] = useState<TrendChartStyle>('area')

  const effectiveChartRange: ChartRange =
    pickerMode === 'real' && chartRange === '24h' ? defaultRange : chartRange
  const rangeCacheKey = serializeRangeKey(effectiveChartRange)

  // 三路独立查询：日期切换仅变更 calls 缓存键，不重发也不卸载号池与渠道快照。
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

  const callsQuery = useQuery({
    queryKey: [
      'overview',
      session.sessionEpoch,
      'calls',
      rangeCacheKey,
    ] as const,
    queryFn: ({ signal }) =>
      dataSource.getOverviewCalls(effectiveChartRange, signal),
    enabled: session.authenticated,
    retry: false,
    staleTime: 60_000,
  })

  const pool = poolQuery.data
  // 禁止跨键借值：异键切换读取中或失败时 calls 必为 undefined；同键刷新失败保留同键缓存。
  const calls = callsQuery.data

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

  const hasAnyData = Boolean(pool || calls)
  const isAnyFetching =
    poolQuery.isFetching || channelsQuery.isFetching || callsQuery.isFetching

  const showInitialSkeleton = useDelayedLoading(
    session.authenticated &&
      !hasAnyData &&
      (poolQuery.isPending || callsQuery.isPending),
    150,
  )
  const showCallsSkeleton = useDelayedLoading(
    session.authenticated && Boolean(pool) && !calls && callsQuery.isPending,
    150,
  )

  const topScopeBadge = calls ? getTopBarScopeBadge(calls.scope) : null
  const activeRangeLabel = formatRangeLabel(effectiveChartRange, {
    mode: pickerMode,
    todayDay: resolvedTodayDay,
  })

  const callsErrorAlert = callsQuery.isError ? (
    <QueryErrorAlert
      heading={
        calls
          ? '调用统计刷新失败，当前展示为上次缓存数据（可能已过期）'
          : `${activeRangeLabel}调用统计读取失败`
      }
      message={
        callsQuery.error instanceof Error
          ? callsQuery.error.message
          : '调用统计读取失败'
      }
      retrying={callsQuery.isFetching}
      onRetry={() => void callsQuery.refetch()}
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
            value={effectiveChartRange}
            onChange={(range) => {
              queryClient.setQueryData(rangeKey, range)
              setChartRange(range)
            }}
          />
          {topScopeBadge && (
            <Badge
              variant={topScopeBadge.variant}
              className="h-6 rounded-full px-2.5 text-[11px]"
            >
              {topScopeBadge.label}
            </Badge>
          )}
          {calls?.chartWindowDescription && (
            <span className="hidden truncate text-[12px] text-[var(--muted-foreground)] num-tabular xl:inline">
              {calls.chartWindowDescription}
            </span>
          )}
          {calls?.fetchedAt && (
            <span
              className="inline-flex items-center gap-1 text-[11.5px] text-[var(--muted-foreground)] num-tabular"
              title={`调用统计 · ${calls.fetchedAt}`}
            >
              <Clock size={12} aria-hidden="true" />
              <span>调用统计 · {formatShortTimestamp(calls.fetchedAt)}</span>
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
                callsQuery.refetch(),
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

      {!hasAnyData && callsErrorAlert}

      {!hasAnyData &&
        (poolQuery.isPending || callsQuery.isPending) &&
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

          {callsErrorAlert}

          {/* 第三段：8:4 调用趋势与模型占比 */}
          {calls ? (
            <Suspense fallback={<ChartSkeleton />}>
              <OverviewCharts
                calls={calls}
                chartStyle={chartStyle}
                onChartStyleChange={setChartStyle}
                onDrilldownAccounts={onDrilldownAccounts}
              />
            </Suspense>
          ) : (
            callsQuery.isPending &&
            (showCallsSkeleton ? (
              <ChartSkeleton />
            ) : (
              <div className="min-h-[312px]" aria-busy="true" />
            ))
          )}

          {/* 第四段：1:1 渠道账号与渠道余额吸顶双栏明细 */}
          {pool && (
            <ChannelDetails
              channels={mergedChannels}
              calls={calls}
              onDrilldownAccounts={onDrilldownAccounts}
            />
          )}
        </>
      )}
    </div>
  )
}
