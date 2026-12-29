import { Suspense, lazy, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import {
  AlertTriangle,
  ArrowRight,
  CircleCheck,
  Clock,
  HeartPulse,
} from 'lucide-react'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { RefreshButton } from '@/components/ui/refresh-button'
import type {
  ChannelOverviewItem,
  ChartRange,
  OverviewSnapshot,
} from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import { useDelayedLoading } from '@/hooks/useDelayedLoading'
import type { AccountChannel, AccountEffectiveStatus } from '@/lib/routes'
import { cn } from '@/lib/utils'
import { ChannelDetails } from './ChannelDetails'
import { DateRangePicker, formatRangeLabel } from './DateRangePicker'
import { OverviewMetrics } from './OverviewMetrics'
import type { TrendChartStyle } from './OverviewCharts'

const OverviewCharts = lazy(() => import('./OverviewCharts'))

export interface OverviewPageProps {
  onDrilldownAccounts: (params: {
    channel?: AccountChannel
    status?: AccountEffectiveStatus
  }) => void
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
  if (item.counts.abnormal > 0) {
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
  if (item.counts.limited > 0) {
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
  snapshot,
  onDrilldownAccounts,
}: {
  snapshot: OverviewSnapshot
  onDrilldownAccounts: OverviewPageProps['onDrilldownAccounts']
}) {
  const attentionChannels = snapshot.channels.filter(
    (item) => item.healthStatus !== 'healthy',
  )
  const hasAbnormal = snapshot.channels.some(
    (item) => item.healthStatus === 'attention',
  )
  const hasDegraded = attentionChannels.length > 0

  // 渠道超过 6 个时仅展露需关注渠道并折叠健康汇总，避免细带膨胀换行。
  const visibleChannels =
    snapshot.channels.length <= 6
      ? snapshot.channels
      : attentionChannels.slice(0, 4)
  const hiddenHealthyCount =
    snapshot.channels.length > 6
      ? snapshot.channels.length - visibleChannels.length
      : 0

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
                : 'text-[var(--status-normal-bar)]',
          )}
          aria-hidden="true"
        />
        <span>渠道健康</span>
      </span>

      <span className="h-3.5 w-px bg-[var(--border)]" aria-hidden="true" />

      <Badge
        variant={hasAbnormal ? 'abnormal' : hasDegraded ? 'limited' : 'normal'}
        className="h-6 rounded-full px-2.5 text-[11.5px]"
      >
        {hasDegraded ? (
          <AlertTriangle size={12} aria-hidden="true" />
        ) : (
          <CircleCheck size={12} aria-hidden="true" />
        )}
        <span>
          {hasDegraded
            ? `${attentionChannels.length}/${snapshot.channels.length} 渠道需关注`
            : `${snapshot.channels.length} 个渠道运行健康`}
        </span>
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
        {hiddenHealthyCount > 0 && (
          <span className="inline-flex h-6 items-center rounded-full border border-[var(--border)] bg-[var(--canvas)]/70 px-2.5 text-[11.5px] text-[var(--muted-foreground)]">
            其余 {hiddenHealthyCount} 个渠道健康
          </span>
        )}
      </div>

      <span
        className="ml-auto inline-flex items-center gap-1 text-[11.5px] text-[var(--muted-foreground)]"
        title={`号池快照 · ${snapshot.snapshotAt}`}
      >
        <Clock size={12} aria-hidden="true" />
        <span>号池快照 · {snapshot.snapshotAt.split(' ').at(-1)}</span>
      </span>
    </Card>
  )
}

export function OverviewPage({ onDrilldownAccounts }: OverviewPageProps) {
  const { dataSource } = useConsoleServices()
  const session = useAuthSession()
  const queryClient = useQueryClient()
  const rangeKey = ['overview-range', session.sessionEpoch] as const
  const [chartRange, setChartRange] = useState<ChartRange>(
    () => queryClient.getQueryData<ChartRange>(rangeKey) ?? '24h',
  )
  const [chartStyle, setChartStyle] = useState<TrendChartStyle>('area')
  const scope = ['overview', session.sessionEpoch] as const
  const { data, error, isPending, isFetching, isError, refetch } = useQuery({
    queryKey: [...scope, chartRange],
    queryFn: ({ signal }) => dataSource.getOverviewSnapshot(chartRange, signal),
    enabled: session.authenticated,
    retry: false,
    staleTime: 60_000,
  })

  // 同一会话下号池不受日期范围影响，切换到任意区间都保留最近一次成功快照。
  const snapshot = queryClient
    .getQueriesData<OverviewSnapshot>({ queryKey: scope })
    .reduce<OverviewSnapshot | undefined>(
      (latest, [, item]) =>
        item && (!latest || item.snapshotAt > latest.snapshotAt)
          ? item
          : latest,
      data,
    )
  const showSkeleton = useDelayedLoading(session.authenticated && isPending, 150)

  return (
    <div className="space-y-[12px]">
      {/* 第一段：DawmUI 单行紧凑控制条 */}
      <Card className="flex flex-wrap items-center justify-between gap-2 px-3 py-2">
        <div className="flex min-w-0 flex-wrap items-center gap-2.5">
          <DateRangePicker
            value={chartRange}
            onChange={(range) => {
              queryClient.setQueryData(rangeKey, range)
              setChartRange(range)
            }}
          />
          {data?.chartWindowDescription && (
            <span className="hidden truncate text-[12px] text-[var(--muted-foreground)] num-tabular xl:inline">
              {data.chartWindowDescription}
            </span>
          )}
        </div>

        <div className="ml-auto flex items-center gap-2">
          <RefreshButton
            label="刷新概览"
            disabled={isFetching || !session.authenticated}
            onRefresh={() => refetch()}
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

      {isError && (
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
            <h2 className="font-medium">
              {data
                ? '刷新失败，当前展示为上次缓存快照（可能已过期）'
                : snapshot
                  ? `${formatRangeLabel(chartRange)}图表数据读取失败`
                  : '概览快照读取失败'}
            </h2>
            <p className="text-[12px] text-[var(--muted-foreground)]">
              {error.message}
            </p>
          </div>
          <Button
            size="sm"
            variant="secondary"
            onClick={() => void refetch()}
            disabled={isFetching}
          >
            重试
          </Button>
        </Card>
      )}

      {!snapshot &&
        isPending &&
        (showSkeleton ? (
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

      {snapshot && (
        <>
          {/* 第二段：无缝 5 列 KPI 整条 + 紧贴渠道健康胶囊细带 */}
          <div className="space-y-[10px]">
            <OverviewMetrics
              snapshot={snapshot}
              period={data}
              onDrilldownAccounts={onDrilldownAccounts}
            />
            <HealthRibbon
              snapshot={snapshot}
              onDrilldownAccounts={onDrilldownAccounts}
            />
          </div>

          {/* 第三段：8:4 调用趋势与模型/渠道占比 */}
          {data ? (
            <Suspense fallback={<ChartSkeleton />}>
              <OverviewCharts
                chartRangeLabel={data.chartRangeLabel}
                chartStyle={chartStyle}
                onChartStyleChange={setChartStyle}
                totalCallsInRange={data.totalCallsInRange}
                callTrend={data.callTrend}
                modelShares={data.modelShares}
                onDrilldownAccounts={onDrilldownAccounts}
              />
            </Suspense>
          ) : (
            isPending &&
            (showSkeleton ? (
              <ChartSkeleton />
            ) : (
              <div className="min-h-[312px]" aria-busy="true" />
            ))
          )}

          {/* 第四段：1:1 渠道账号与渠道余额吸顶双栏明细 */}
          <ChannelDetails
            channels={snapshot.channels}
            modelShares={data?.modelShares}
            totalCallsInRange={data?.totalCallsInRange}
            onDrilldownAccounts={onDrilldownAccounts}
          />
        </>
      )}
    </div>
  )
}
