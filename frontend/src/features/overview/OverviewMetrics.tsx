import {
  Activity,
  AlertCircle,
  AlertTriangle,
  Ban,
  CheckCircle2,
  CircleCheck,
  CircleMinus,
  HeartPulse,
  Layers,
  Users,
} from 'lucide-react'
import { Badge, type BadgeProps } from '@/components/ui/badge'
import type {
  ChannelOverviewItem,
  OverviewCallsSnapshot,
  OverviewPoolSnapshot,
  OverviewStatsSnapshot,
} from '@/contracts/console'
import { formatAccountStatusLabel } from '@/lib/formatters'
import { ACCOUNT_STATUSES, type AccountChannel, type AccountEffectiveStatus } from '@/lib/routes'
import { cn } from '@/lib/utils'
import { formatDurationMs, formatUtc8ShortTime } from './overviewFormat'
import type { OverviewPageProps } from './OverviewPage'

interface MetricsProps extends OverviewPageProps {
  pool?: OverviewPoolSnapshot
  poolFailed?: boolean
  channels?: ChannelOverviewItem[]
  stats?: OverviewStatsSnapshot
  calls?: OverviewCallsSnapshot
}

const KPI_CELL_CLASS =
  'flex min-w-0 flex-col gap-1 px-4 py-3 text-left transition-colors hover:bg-[var(--hover)]/60'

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
        'border-[var(--border)] bg-[var(--background)]/75 text-[var(--muted-foreground)] hover:border-[var(--border-strong)] hover:bg-[var(--hover)]',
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
      'border-[var(--border)] bg-[var(--background)]/75 text-[var(--foreground)] hover:border-[var(--border-strong)] hover:bg-[var(--hover)]',
  }
}

function OverviewHealthRibbon({
  pool,
  snapshotAt,
  channels,
  onDrilldownAccounts,
}: {
  pool: OverviewPoolSnapshot['pool']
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
                text: `${channels.length} 个渠道正常`,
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
    <div
      data-slot="overview-health-ribbon"
      className="flex flex-wrap items-center gap-2 rounded-xl border border-[var(--border)] bg-[var(--card)] px-3.5 py-2 text-[12px] shadow-[var(--elevation-sm)] num-tabular"
    >
      <span className="inline-flex items-center gap-1.5 pr-0.5 text-[12.5px] font-medium text-[var(--foreground)]">
        <HeartPulse
          className={cn(
            'size-3.5 shrink-0',
            hasAbnormal
              ? 'text-[var(--status-abnormal)]'
              : hasDegraded
                ? 'text-[var(--status-limited)]'
                : allDisabled || allInactive
                  ? 'text-[var(--status-disabled)]'
                  : 'text-[var(--status-normal-bar)]',
          )}
          strokeWidth={1.75}
          aria-hidden="true"
        />
        <span>账号健康</span>
      </span>

      <span className="h-3.5 w-px bg-[var(--border)]" aria-hidden="true" />

      <Badge
        variant={summaryBadge.variant}
        className="h-6 rounded-full px-2.5 text-[11.5px]"
      >
        <SummaryIcon className="size-3" strokeWidth={1.75} aria-hidden="true" />
        <span>{summaryBadge.text}</span>
      </Badge>

      {/* 四态快速下钻胶囊：支持一键跳转对应账号状态筛选 */}
      <div className="flex flex-wrap items-center gap-1.5">
        {ACCOUNT_STATUSES.map((status) => {
          const label = formatAccountStatusLabel(status)
          const count = pool[status]
          const highlightAbnormal = count > 0 && status === 'abnormal'
          const highlightLimited = count > 0 && status === 'limited'
          return (
            <button
              key={status}
              type="button"
              aria-label={`筛选${label}状态账号，共 ${count} 个`}
              onClick={() => onDrilldownAccounts({ status })}
              className={cn(
                'inline-flex h-6 cursor-pointer items-center gap-1.5 rounded-full border px-2.5 text-[11.5px] leading-none transition-colors focus-visible:ring-2 focus-visible:ring-[var(--focus-ring)] focus-visible:outline-none',
                highlightAbnormal
                  ? 'border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/55 text-[var(--foreground)] hover:bg-[var(--status-abnormal-bg)]'
                  : highlightLimited
                    ? 'border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/55 text-[var(--foreground)] hover:bg-[var(--status-limited-bg)]'
                    : 'border-[var(--border)] bg-[var(--background)]/75 text-[var(--foreground)] hover:border-[var(--border-strong)] hover:bg-[var(--hover)]',
              )}
            >
              <span
                className="size-1.5 shrink-0 rounded-full"
                style={{ backgroundColor: `var(--status-${status}-bar)` }}
                aria-hidden="true"
              />
              <span className="text-[var(--muted-foreground)]">{label}</span>
              <span
                className="font-semibold"
                style={{
                  color: count
                    ? `var(--status-${status})`
                    : 'var(--subtle-foreground)',
                }}
              >
                {count}
              </span>
            </button>
          )
        })}
      </div>

      {visibleChannels.length > 0 && (
        <>
          <span
            className="hidden h-3.5 w-px bg-[var(--border)] sm:inline-block"
            aria-hidden="true"
          />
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
                    'inline-flex h-6 cursor-pointer items-center gap-1.5 rounded-full border px-2.5 text-[11.5px] leading-none transition-colors focus-visible:ring-2 focus-visible:ring-[var(--focus-ring)] focus-visible:outline-none',
                    meta.chipClass,
                  )}
                >
                  <span
                    className={cn(
                      'size-1.5 shrink-0 rounded-full',
                      meta.dotClass,
                    )}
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
              <span className="inline-flex h-6 items-center rounded-full border border-[var(--border)] bg-[var(--background)]/75 px-2.5 text-[11.5px] text-[var(--muted-foreground)]">
                {hiddenAllHealthy
                  ? `其余 ${hiddenCount} 个渠道正常`
                  : `其余 ${hiddenCount} 个渠道`}
              </span>
            )}
          </div>
        </>
      )}

      <span
        className="ml-auto text-[11.5px] text-[var(--muted-foreground)]"
        title={`号池快照 · ${snapshotAt}`}
      >
        更新于 {formatUtc8ShortTime(snapshotAt)}
      </span>
    </div>
  )
}

/**
 * 概览 5 列等宽 KPI 整条 + 紧贴账号健康胶囊细带（对齐 JoverReg OverviewKpiStrip + OverviewHealthRibbon）。
 */
export function OverviewMetrics({
  pool: poolSnapshot,
  poolFailed = false,
  channels: mergedChannels,
  stats,
  calls,
  onDrilldownAccounts,
}: MetricsProps) {
  const pool = poolSnapshot?.pool
  const channels = mergedChannels ?? poolSnapshot?.channels ?? []
  const healthyRatio =
    pool && pool.total > 0
      ? ((pool.normal / pool.total) * 100).toFixed(1)
      : null

  // F2 派生统计优先；缺省时回退至兼容 calls 快照。
  const isDerived = Boolean(stats)
  const isStatsInvalidated = stats?.coverage.status === 'invalidated'
  const hasCoveredBuckets = stats
    ? stats.coverage.complete ||
      stats.buckets.length === 0 ||
      stats.buckets.some((bucket) => bucket.covered)
    : false
  const hasUsableDerived = Boolean(
    stats && !isStatsInvalidated && hasCoveredBuckets,
  )

  const isScopeUnavailable = !isDerived && calls?.scope === 'unavailable'
  const validCalls =
    !isDerived && calls && !isScopeUnavailable ? calls : undefined

  const total = isDerived
    ? hasUsableDerived
      ? stats!.totals.total
      : null
    : (validCalls?.totalCalls ?? null)
  const success = isDerived
    ? hasUsableDerived
      ? stats!.totals.success
      : null
    : (validCalls?.successCalls ?? null)
  const failed = isDerived
    ? hasUsableDerived
      ? stats!.totals.failed
      : null
    : (validCalls?.failedCalls ?? null)
  const limited = isDerived
    ? hasUsableDerived
      ? stats!.totals.limited
      : null
    : (validCalls?.limitedCalls ?? null)
  const unknownStatusCount =
    isDerived && hasUsableDerived ? stats!.totals.unknown : 0
  const failedOrLimitedTotal =
    failed !== null && limited !== null ? failed + limited : null

  const rate = isDerived
    ? hasUsableDerived && stats!.totals.total > 0
      ? stats!.totals.successRate
      : null
    : total !== null && total > 0 && success !== null
      ? (100 * success) / total
      : null

  const avgDurationText =
    isDerived && hasUsableDerived
      ? formatDurationMs(
          stats!.totals.avgDurationMs,
          stats!.totals.durationSampleCount,
        )
      : null

  const trend = validCalls?.callTrend ?? null
  const bucketCount = trend?.length ?? 0
  const avgPerBucket =
    total !== null && bucketCount > 0 ? Math.round(total / bucketCount) : null
  const bucketUnit = validCalls?.chartRange === '24h' ? '时段' : '日'

  const peakFailed =
    trend?.reduce<{ bucket: string; count: number } | null>(
      (peak, point) =>
        point.failedOrLimited > (peak?.count ?? 0)
          ? { bucket: point.bucket, count: point.failedOrLimited }
          : peak,
      null,
    ) ?? null

  const activeModelsLegacy =
    validCalls?.modelShares?.filter(
      (item) => item.model.trim().length > 0 && item.calls > 0,
    ) ?? null

  const activeModelCount = isDerived
    ? hasUsableDerived
      ? stats!.totals.activeModelCount
      : null
    : validCalls && validCalls.activeModelCount !== null
      ? validCalls.activeModelCount
      : activeModelsLegacy
        ? new Set(activeModelsLegacy.map((item) => item.model.trim())).size
        : null

  const activeChannelCount = isDerived
    ? hasUsableDerived
      ? stats!.channels.filter((ch) => ch.present && ch.total > 0).length
      : null
    : validCalls?.supportsChannelBreakdown && activeModelsLegacy
      ? new Set(
          activeModelsLegacy
            .map((item) => item.channel)
            .filter((ch): ch is AccountChannel => Boolean(ch)),
        ).size
      : null

  const topDerivedModel =
    isDerived && hasUsableDerived
      ? stats!.models.find((m) => m.present && !m.isOther && m.total > 0)
      : undefined
  const topLegacyModel = activeModelsLegacy
    ? [...activeModelsLegacy].sort((a, b) => b.calls - a.calls)[0]
    : undefined

  const callsSubtext = (() => {
    if (isDerived) {
      if (isStatsInvalidated) return '统计重建中，暂不展示旧值'
      if (!hasUsableDerived) return '当前区间尚无已覆盖段'
      if (total === 0) return `暂无调用记录 · 均耗 ${avgDurationText}`
      const prefix = !stats!.coverage.complete
        ? `已覆盖成功 ${success!.toLocaleString('zh-CN')}`
        : `成功 ${success!.toLocaleString('zh-CN')}`
      return `${prefix} · 均耗 ${avgDurationText}`
    }
    if (isScopeUnavailable) return '统计暂不可用'
    if (!validCalls || total === null) return '—'
    if (trend !== null && success !== null && avgPerBucket !== null) {
      return `成功 ${success.toLocaleString('zh-CN')} · 均 ${avgPerBucket.toLocaleString('zh-CN')}/${bucketUnit}`
    }
    if (total === 0) return '当前区间暂无记录'
    if (success !== null) {
      return `成功 ${success.toLocaleString('zh-CN')}`
    }
    return '—'
  })()

  const failedSubtext = (() => {
    if (isDerived) {
      if (!hasUsableDerived) return isStatsInvalidated ? '统计重建中' : '等待覆盖'
      if (failedOrLimitedTotal === null || failed === null || limited === null) {
        return '—'
      }
      if (failedOrLimitedTotal === 0) {
        return unknownStatusCount > 0
          ? `未知状态 ${unknownStatusCount.toLocaleString('zh-CN')}`
          : '当前区间零异常'
      }
      const base = `失败 ${failed.toLocaleString('zh-CN')} · 限流 ${limited.toLocaleString('zh-CN')}`
      return unknownStatusCount > 0
        ? `${base} · 未知 ${unknownStatusCount.toLocaleString('zh-CN')}`
        : base
    }
    if (isScopeUnavailable) return '统计暂不可用'
    if (failedOrLimitedTotal === null || failed === null || limited === null) {
      return '—'
    }
    if (trend !== null) {
      return peakFailed
        ? `峰值 ${peakFailed.count} 次 · ${peakFailed.bucket}`
        : '当前区间零异常'
    }
    if (failedOrLimitedTotal === 0) return '当前区间零异常'
    return `失败 ${failed.toLocaleString('zh-CN')} · 限流 ${limited.toLocaleString('zh-CN')}`
  })()

  const activeModelSubtext = (() => {
    if (isDerived) {
      if (!hasUsableDerived) return isStatsInvalidated ? '统计重建中' : '等待覆盖'
      if (topDerivedModel) {
        return `主力 ${topDerivedModel.model} · ${topDerivedModel.sharePercent.toFixed(1)}%`
      }
      if (stats!.totals.unnamedModelCallsTotal > 0) {
        return `未标模型 ${stats!.totals.unnamedModelCallsTotal.toLocaleString('zh-CN')} 次`
      }
      return '暂无模型调用'
    }
    if (isScopeUnavailable) return '统计暂不可用'
    if (topLegacyModel) {
      return `主力 ${topLegacyModel.model} · ${topLegacyModel.sharePercent.toFixed(1)}%`
    }
    if (activeModelCount === 0) return '暂无模型调用'
    return activeChannelCount ? `${activeChannelCount} 个活跃渠道` : '—'
  })()

  const activeModelTitle = isDerived
    ? topDerivedModel
      ? `主力模型 ${topDerivedModel.model}（占比 ${topDerivedModel.sharePercent.toFixed(1)}%）${activeChannelCount ? ` · 覆盖 ${activeChannelCount} 个渠道` : ''}`
      : undefined
    : topLegacyModel
      ? `主力模型 ${topLegacyModel.model}（占比 ${topLegacyModel.sharePercent.toFixed(1)}%）`
      : undefined

  return (
    <section aria-label="号池账号统计" className="flex flex-col gap-2.5">
      <div
        data-slot="overview-kpi-strip"
        className="grid grid-cols-2 divide-y divide-[var(--border)]/70 overflow-hidden rounded-xl border border-[var(--border)] bg-[var(--card)] shadow-[var(--elevation-sm)] sm:grid-cols-3 sm:divide-x lg:grid-cols-5 lg:divide-y-0"
      >
        {/* 第 1 格：账号总数（可点下钻全部账号） */}
        {pool ? (
          <button
            type="button"
            data-kpi="accounts"
            aria-label={`查看全部账号，共 ${pool.total} 个`}
            onClick={() => onDrilldownAccounts({})}
            className={cn(
              KPI_CELL_CLASS,
              'group cursor-pointer focus-visible:ring-2 focus-visible:ring-[var(--focus-ring)] focus-visible:outline-none',
            )}
          >
            <span className="inline-flex items-center gap-1.5 text-[12px] text-[var(--muted-foreground)] transition-colors group-hover:text-[var(--foreground)]">
              <Users
                className="size-3.5 shrink-0 text-[var(--primary)]"
                strokeWidth={1.75}
                aria-hidden="true"
              />
              <span>账号总数</span>
            </span>
            <span className="font-sans text-[22px] leading-tight font-semibold tracking-tight text-[var(--foreground)] tabular-nums transition-colors group-hover:text-[var(--primary-text)]">
              {pool.total.toLocaleString('zh-CN')}
            </span>
            <span className="truncate font-sans text-[11.5px] text-[var(--muted-foreground)] tabular-nums">
              {healthyRatio !== null
                ? `可用率 ${healthyRatio}% · ${channels.length} 个渠道`
                : `${channels.length} 个渠道`}
            </span>
          </button>
        ) : (
          <div data-kpi="accounts" className={KPI_CELL_CLASS}>
            <span className="inline-flex items-center gap-1.5 text-[12px] text-[var(--muted-foreground)]">
              <Users
                className="size-3.5 shrink-0 text-[var(--primary)]"
                strokeWidth={1.75}
                aria-hidden="true"
              />
              <span>账号总数</span>
            </span>
            <span className="font-sans text-[22px] leading-tight font-semibold tracking-tight text-[var(--foreground)] tabular-nums">
              —
            </span>
            <span className="truncate font-sans text-[11.5px] text-[var(--muted-foreground)]">
              {poolFailed ? '号池快照暂不可用' : '正在读取号池…'}
            </span>
          </div>
        )}

        {/* 第 2 格：调用次数 */}
        <div data-kpi="calls" className={KPI_CELL_CLASS}>
          <span className="inline-flex items-center gap-1.5 text-[12px] text-[var(--muted-foreground)]">
            <Activity
              className="size-3.5 shrink-0 text-[var(--status-info-bar)]"
              strokeWidth={1.75}
              aria-hidden="true"
            />
            <span>{isDerived ? '已记录调用' : '调用次数'}</span>
          </span>
          <span className="font-sans text-[22px] leading-tight font-semibold tracking-tight text-[var(--foreground)] tabular-nums">
            {total !== null ? total.toLocaleString('zh-CN') : '—'}
          </span>
          <span
            className="truncate font-sans text-[11.5px] text-[var(--muted-foreground)] tabular-nums"
            title={
              isDerived && hasUsableDerived
                ? `${callsSubtext}（耗时样本 ${stats!.totals.durationSampleCount.toLocaleString('zh-CN')} 条）`
                : callsSubtext !== '—'
                  ? callsSubtext
                  : undefined
            }
          >
            {callsSubtext}
          </span>
        </div>

        {/* 第 3 格：成功率 */}
        <div data-kpi="rate" className={KPI_CELL_CLASS}>
          <span className="inline-flex items-center gap-1.5 text-[12px] text-[var(--muted-foreground)]">
            <CheckCircle2
              className="size-3.5 shrink-0 text-[var(--status-normal-bar)]"
              strokeWidth={1.75}
              aria-hidden="true"
            />
            <span>成功率</span>
          </span>
          <span className="font-sans text-[22px] leading-tight font-semibold tracking-tight text-[var(--foreground)] tabular-nums">
            {rate !== null ? `${rate.toFixed(1)}%` : '—'}
          </span>
          <span className="truncate font-sans text-[11.5px] text-[var(--muted-foreground)] tabular-nums">
            {isScopeUnavailable
              ? '统计暂不可用'
              : isDerived && !hasUsableDerived
                ? isStatsInvalidated
                  ? '统计重建中'
                  : '等待覆盖'
                : total !== null && success !== null
                  ? total > 0
                    ? `成功 ${success.toLocaleString('zh-CN')} / 总 ${total.toLocaleString('zh-CN')}`
                    : '暂无区间样本'
                  : '—'}
          </span>
        </div>

        {/* 第 4 格：失败 / 限流 */}
        <div data-kpi="errors" className={KPI_CELL_CLASS}>
          <span className="inline-flex items-center gap-1.5 text-[12px] text-[var(--muted-foreground)]">
            <AlertCircle
              className={cn(
                'size-3.5 shrink-0',
                failedOrLimitedTotal !== null && failedOrLimitedTotal > 0
                  ? 'text-[var(--status-abnormal-bar)]'
                  : 'text-[var(--status-normal-bar)]',
              )}
              strokeWidth={1.75}
              aria-hidden="true"
            />
            <span>失败 / 限流</span>
          </span>
          <span
            className={cn(
              'font-sans text-[22px] leading-tight font-semibold tracking-tight tabular-nums',
              failedOrLimitedTotal !== null && failedOrLimitedTotal > 0
                ? 'text-[var(--status-abnormal)]'
                : 'text-[var(--foreground)]',
            )}
          >
            {failedOrLimitedTotal !== null
              ? failedOrLimitedTotal.toLocaleString('zh-CN')
              : '—'}
          </span>
          <span
            className="truncate font-sans text-[11.5px] text-[var(--muted-foreground)] tabular-nums"
            title={failedSubtext !== '—' ? failedSubtext : undefined}
          >
            {failedSubtext}
          </span>
        </div>

        {/* 第 5 格：活跃模型 */}
        <div data-kpi="models" className={KPI_CELL_CLASS}>
          <span className="inline-flex items-center gap-1.5 text-[12px] text-[var(--muted-foreground)]">
            <Layers
              className="size-3.5 shrink-0 text-[var(--status-limited-bar)]"
              strokeWidth={1.75}
              aria-hidden="true"
            />
            <span>活跃模型</span>
          </span>
          <span className="font-sans text-[22px] leading-tight font-semibold tracking-tight text-[var(--foreground)] tabular-nums">
            {activeModelCount !== null ? activeModelCount : '—'}
          </span>
          <span
            className="truncate font-sans text-[11.5px] text-[var(--muted-foreground)] tabular-nums"
            title={activeModelTitle}
          >
            {activeModelSubtext}
          </span>
        </div>
      </div>

      {poolSnapshot && pool && (
        <OverviewHealthRibbon
          pool={pool}
          snapshotAt={poolSnapshot.snapshotAt}
          channels={channels}
          onDrilldownAccounts={onDrilldownAccounts}
        />
      )}
    </section>
  )
}
