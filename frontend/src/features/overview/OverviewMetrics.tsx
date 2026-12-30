import { Activity, Boxes, CircleAlert, CircleCheck, Users } from 'lucide-react'
import { Badge } from '@/components/ui/badge'
import { Card } from '@/components/ui/card'
import type {
  ChannelOverviewItem,
  OverviewCallsSnapshot,
  OverviewPoolSnapshot,
  OverviewStatsSnapshot,
} from '@/contracts/console'
import { formatAccountStatusLabel } from '@/lib/formatters'
import { ACCOUNT_STATUSES, type AccountChannel } from '@/lib/routes'
import { cn } from '@/lib/utils'
import {
  formatDurationMs,
  getCoverageBadgeMeta,
} from './overviewFormat'
import type { OverviewPageProps } from './OverviewPage'

interface MetricsProps extends OverviewPageProps {
  pool?: OverviewPoolSnapshot
  poolFailed?: boolean
  channels?: ChannelOverviewItem[]
  stats?: OverviewStatsSnapshot
  calls?: OverviewCallsSnapshot
}

function getRateBadge(rate: number): {
  label: string
  variant: 'normal' | 'limited' | 'abnormal'
} {
  if (rate >= 90) return { label: '平稳', variant: 'normal' }
  if (rate >= 80) return { label: '波动', variant: 'limited' }
  return { label: '告警', variant: 'abnormal' }
}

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

  // F2 派生统计优先；缺省时回退至 F0 演示 / 兼容 calls 快照。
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
  const coverageBadge = stats ? getCoverageBadgeMeta(stats.coverage) : null

  // F0/F1 口径异常时一律按不可用呈现，绝不把异常数据或旧区间缓存冒充为当前统计。
  const isScopeUnavailable = !isDerived && calls?.scope === 'unavailable'
  const validCalls = !isDerived && calls && !isScopeUnavailable ? calls : undefined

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
  const failRate =
    total !== null && total > 0 && failedOrLimitedTotal !== null
      ? (100 * failedOrLimitedTotal) / total
      : null
  const rateBadge = rate !== null ? getRateBadge(rate) : null

  const avgDurationText =
    isDerived && hasUsableDerived
      ? formatDurationMs(
          stats!.totals.avgDurationMs,
          stats!.totals.durationSampleCount,
        )
      : null

  // 演示/兼容分支趋势辅助指标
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

  // 派生统计下从权威 stats.channels 统计活跃具名渠道数，绝不从模型名猜测归属。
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
      if (isStatsInvalidated) return '历史统计重建中，暂不展示旧值'
      if (!hasUsableDerived) return '当前区间尚无已覆盖段'
      if (total === 0) return `当前区间暂无已记录调用 · 均耗 ${avgDurationText}`
      const prefix = !stats!.coverage.complete
        ? `已覆盖成功 ${success!.toLocaleString('zh-CN')}`
        : `成功 ${success!.toLocaleString('zh-CN')}`
      return `${prefix} · 均耗 ${avgDurationText}`
    }
    if (isScopeUnavailable) return '统计口径异常，暂不可用'
    if (!validCalls || total === null) return '—'
    if (trend !== null && success !== null && avgPerBucket !== null) {
      return `成功 ${success.toLocaleString('zh-CN')} · 均 ${avgPerBucket.toLocaleString('zh-CN')}/${bucketUnit}`
    }
    if (total === 0) return '当前区间暂无记录'
    if (success !== null) {
      const scopeHint =
        validCalls.scope === 'window'
          ? '窗口样本'
          : validCalls.scope === 'sql'
            ? 'SQL 汇总'
            : validCalls.scopeLabel || 'SQL 汇总'
      return `成功 ${success.toLocaleString('zh-CN')} · ${scopeHint}`
    }
    return validCalls.scopeLabel || '—'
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
    if (isScopeUnavailable) return '口径不可用'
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
      return '当前区间暂无模型记录'
    }
    if (isScopeUnavailable) return '口径不可用'
    if (topLegacyModel) {
      return `主力 ${topLegacyModel.model} · ${topLegacyModel.sharePercent.toFixed(1)}%`
    }
    if (activeModelCount === 0) return '当前区间暂无模型记录'
    return '—'
  })()

  const activeModelTitle = isDerived
    ? topDerivedModel
      ? `主力模型 ${topDerivedModel.model}（占比 ${topDerivedModel.sharePercent.toFixed(1)}%）`
      : undefined
    : topLegacyModel
      ? `主力模型 ${topLegacyModel.model}（占比 ${topLegacyModel.sharePercent.toFixed(1)}%）`
      : undefined

  return (
    <section aria-label="号池账号统计">
      <Card className="grid grid-cols-2 overflow-hidden text-[12px] num-tabular min-[1080px]:grid-cols-[minmax(288px,1.72fr)_repeat(4,minmax(0,1fr))]">
        {/* 第 1 格：账号总数与四态可点下钻 */}
        <div className="col-span-2 flex flex-wrap items-center justify-between gap-x-2 gap-y-2 px-[14px] py-[13px] min-[1080px]:col-span-1 min-[1280px]:px-[16px]">
          {pool ? (
            <>
              <button
                type="button"
                className="group cursor-pointer text-left focus-visible:rounded-md"
                aria-label={`查看全部账号，共 ${pool.total} 个`}
                onClick={() => onDrilldownAccounts({})}
              >
                <span className="flex items-center gap-1.5 text-[var(--muted-foreground)] transition-colors group-hover:text-[var(--foreground)]">
                  <Users
                    size={14}
                    className="shrink-0 text-[var(--primary)]"
                    aria-hidden="true"
                  />
                  <span>账号总数</span>
                </span>
                <span className="mt-1 block text-[22px] font-semibold leading-tight tracking-tight text-[var(--foreground)] transition-colors group-hover:text-[var(--primary-text)]">
                  {pool.total.toLocaleString('zh-CN')}
                </span>
                <span className="mt-1 block text-[11.5px] text-[var(--muted-foreground)]">
                  {healthyRatio !== null
                    ? `可用率 ${healthyRatio}% · ${channels.length} 渠道`
                    : `${channels.length} 个渠道`}
                </span>
              </button>

              <div className="grid grid-cols-2 gap-x-1.5 gap-y-1 min-[1280px]:gap-x-2.5">
                {ACCOUNT_STATUSES.map((status) => {
                  const label = formatAccountStatusLabel(status)
                  const count = pool[status]
                  return (
                    <button
                      type="button"
                      key={status}
                      className={cn(
                        'flex min-h-[26px] cursor-pointer items-center justify-between gap-1.5 rounded-md px-1.5 transition-colors hover:bg-[var(--hover)]',
                        count > 0 &&
                          status === 'abnormal' &&
                          'bg-[var(--status-abnormal-bg)]/60 hover:bg-[var(--status-abnormal-bg)]',
                        count > 0 &&
                          status === 'limited' &&
                          'bg-[var(--status-limited-bg)]/60 hover:bg-[var(--status-limited-bg)]',
                      )}
                      aria-label={`筛选${label}状态账号，共 ${count} 个`}
                      onClick={() => onDrilldownAccounts({ status })}
                    >
                      <span className="inline-flex items-center gap-1.5 text-[var(--muted-foreground)]">
                        <span
                          className="size-1.5 shrink-0 rounded-full"
                          style={{
                            backgroundColor: `var(--status-${status}-bar)`,
                          }}
                          aria-hidden="true"
                        />
                        <span>{label}</span>
                      </span>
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
            </>
          ) : (
            <div className="flex flex-col justify-between gap-1">
              <span className="flex items-center gap-1.5 text-[var(--muted-foreground)]">
                <Users
                  size={14}
                  className="shrink-0 text-[var(--primary)]"
                  aria-hidden="true"
                />
                <span>账号总数</span>
              </span>
              <span className="text-[22px] font-semibold leading-tight tracking-tight text-[var(--foreground)]">
                —
              </span>
              <span className="text-[11.5px] text-[var(--muted-foreground)]">
                {poolFailed ? '号池快照暂不可用' : '正在读取号池…'}
              </span>
            </div>
          )}
        </div>

        {/* 第 2 格：选期调用次数（辅显覆盖状态与平均耗时） */}
        <div className="flex flex-col justify-between gap-1 border-t px-[14px] py-[13px] transition-colors hover:bg-[var(--hover)]/60 odd:border-l min-[1080px]:border-t-0 min-[1080px]:border-l min-[1280px]:px-[16px]">
          <span className="flex items-center gap-1.5 text-[var(--muted-foreground)]">
            <Activity
              size={14}
              className="shrink-0 text-[var(--status-info)]"
              aria-hidden="true"
            />
            <span>{isDerived ? '已记录调用' : '调用次数'}</span>
          </span>
          <div className="flex flex-wrap items-center gap-1.5">
            <span className="text-[22px] font-semibold leading-tight tracking-tight text-[var(--foreground)]">
              {total !== null ? total.toLocaleString('zh-CN') : '—'}
            </span>
            {coverageBadge && (
              <Badge
                variant={coverageBadge.variant}
                className="h-[19px] px-1.5 text-[10.5px]"
              >
                {coverageBadge.label}
              </Badge>
            )}
          </div>
          <span
            className="truncate text-[11.5px] text-[var(--muted-foreground)]"
            title={
              isDerived && hasUsableDerived
                ? `${callsSubtext}（有效耗时样本 ${stats!.totals.durationSampleCount.toLocaleString('zh-CN')} 条）`
                : callsSubtext !== '—'
                  ? callsSubtext
                  : undefined
            }
          >
            {callsSubtext}
          </span>
        </div>

        {/* 第 3 格：选期成功率 */}
        <div className="flex flex-col justify-between gap-1 border-t px-[14px] py-[13px] transition-colors hover:bg-[var(--hover)]/60 odd:border-l min-[1080px]:border-t-0 min-[1080px]:border-l min-[1280px]:px-[16px]">
          <span className="flex items-center gap-1.5 text-[var(--muted-foreground)]">
            <CircleCheck
              size={14}
              className="shrink-0 text-[var(--status-normal-bar)]"
              aria-hidden="true"
            />
            <span>成功率</span>
          </span>
          <div className="flex items-center gap-2">
            <span className="text-[22px] font-semibold leading-tight tracking-tight text-[var(--foreground)]">
              {rate !== null ? `${rate.toFixed(1)}%` : '—'}
            </span>
            {rateBadge && (
              <Badge
                variant={rateBadge.variant}
                className="h-[19px] px-1.5 text-[10.5px]"
              >
                {rateBadge.label}
              </Badge>
            )}
          </div>
          <span className="truncate text-[11.5px] text-[var(--muted-foreground)]">
            {isScopeUnavailable
              ? '口径不可用'
              : isDerived && !hasUsableDerived
                ? isStatsInvalidated
                  ? '统计重建中'
                  : '等待覆盖'
                : total !== null && success !== null
                  ? total > 0
                    ? `成功 ${success.toLocaleString('zh-CN')} / 总 ${total.toLocaleString('zh-CN')}`
                    : '当前区间暂无记录'
                  : '—'}
          </span>
        </div>

        {/* 第 4 格：选期失败 / 限流 */}
        <div className="flex flex-col justify-between gap-1 border-t px-[14px] py-[13px] transition-colors hover:bg-[var(--hover)]/60 odd:border-l min-[1080px]:border-t-0 min-[1080px]:border-l min-[1280px]:px-[16px]">
          <span className="flex items-center gap-1.5 text-[var(--muted-foreground)]">
            <CircleAlert
              size={14}
              className={cn(
                'shrink-0',
                failedOrLimitedTotal !== null && failedOrLimitedTotal > 0
                  ? 'text-[var(--status-abnormal)]'
                  : 'text-[var(--status-normal-bar)]',
              )}
              aria-hidden="true"
            />
            <span>失败 / 限流</span>
          </span>
          <div className="flex items-center gap-2">
            <span
              className={cn(
                'text-[22px] font-semibold leading-tight tracking-tight',
                failedOrLimitedTotal !== null && failedOrLimitedTotal > 0
                  ? 'text-[var(--status-abnormal)]'
                  : 'text-[var(--foreground)]',
              )}
            >
              {failedOrLimitedTotal !== null
                ? failedOrLimitedTotal.toLocaleString('zh-CN')
                : '—'}
            </span>
            {failRate !== null &&
              failedOrLimitedTotal !== null &&
              failedOrLimitedTotal > 0 && (
                <Badge
                  variant={failRate >= 10 ? 'abnormal' : 'limited'}
                  className="h-[19px] px-1.5 text-[10.5px]"
                >
                  {failRate.toFixed(1)}%
                </Badge>
              )}
          </div>
          <span
            className="truncate text-[11.5px] text-[var(--muted-foreground)]"
            title={failedSubtext !== '—' ? failedSubtext : undefined}
          >
            {failedSubtext}
          </span>
        </div>

        {/* 第 5 格：活跃模型 */}
        <div className="flex flex-col justify-between gap-1 border-t px-[14px] py-[13px] transition-colors hover:bg-[var(--hover)]/60 odd:border-l min-[1080px]:border-t-0 min-[1080px]:border-l min-[1280px]:px-[16px]">
          <span className="flex items-center gap-1.5 text-[var(--muted-foreground)]">
            <Boxes
              size={14}
              className="shrink-0 text-[var(--chart-6)]"
              aria-hidden="true"
            />
            <span>活跃模型</span>
          </span>
          <div className="flex items-center gap-2">
            <span className="text-[22px] font-semibold leading-tight tracking-tight text-[var(--foreground)]">
              {activeModelCount !== null ? activeModelCount : '—'}
            </span>
            {activeChannelCount !== null && activeChannelCount > 0 && (
              <Badge
                variant="neutral"
                className="h-[19px] px-1.5 text-[10.5px]"
              >
                {activeChannelCount} 渠道
              </Badge>
            )}
          </div>
          <span
            className="truncate text-[11.5px] text-[var(--muted-foreground)]"
            title={activeModelTitle}
          >
            {activeModelSubtext}
          </span>
        </div>
      </Card>
    </section>
  )
}
