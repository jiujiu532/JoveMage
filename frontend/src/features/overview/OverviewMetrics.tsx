import { Activity, Boxes, CircleAlert, CircleCheck, Users } from 'lucide-react'
import { Badge } from '@/components/ui/badge'
import { Card } from '@/components/ui/card'
import type { OverviewSnapshot } from '@/contracts/console'
import { formatAccountStatusLabel } from '@/lib/formatters'
import { ACCOUNT_STATUSES } from '@/lib/routes'
import { cn } from '@/lib/utils'
import type { OverviewPageProps } from './OverviewPage'

interface MetricsProps extends OverviewPageProps {
  snapshot: OverviewSnapshot
  period?: OverviewSnapshot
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
  snapshot,
  period,
  onDrilldownAccounts,
}: MetricsProps) {
  const { pool, channels } = snapshot
  const healthyRatio =
    pool.total > 0 ? ((pool.normal / pool.total) * 100).toFixed(1) : null

  // 跨周期读取期间只沿用账号快照，不把上一周期的调用量标成新数据。
  const total = period?.totalCallsInRange
  const success = period?.callTrend.reduce((n, point) => n + point.success, 0)
  const failed = period?.callTrend.reduce(
    (n, point) => n + point.failedOrLimited,
    0,
  )
  const rate =
    total && total > 0 && success !== undefined ? (100 * success) / total : null
  const failRate =
    total && total > 0 && failed !== undefined ? (100 * failed) / total : null
  const rateBadge = rate !== null ? getRateBadge(rate) : null

  const bucketCount = period?.callTrend.length ?? 0
  const avgPerBucket =
    total !== undefined && bucketCount > 0 ? Math.round(total / bucketCount) : null
  const bucketUnit = period?.chartRange === '24h' ? '时段' : '日'

  const peakFailed = period?.callTrend.reduce<{
    bucket: string
    count: number
  } | null>(
    (peak, point) =>
      point.failedOrLimited > (peak?.count ?? 0)
        ? { bucket: point.bucket, count: point.failedOrLimited }
        : peak,
    null,
  )

  const activeModels = period?.modelShares.filter((item) => item.calls > 0)
  const activeModelCount = activeModels
    ? new Set(activeModels.map((item) => item.model)).size
    : undefined
  const activeChannelCount = activeModels
    ? new Set(activeModels.map((item) => item.channel)).size
    : undefined
  const topModel = activeModels
    ? [...activeModels].sort((a, b) => b.calls - a.calls)[0]
    : undefined

  return (
    <section aria-label="号池账号统计">
      <Card className="grid grid-cols-2 overflow-hidden text-[12px] num-tabular min-[1080px]:grid-cols-[minmax(288px,1.72fr)_repeat(4,minmax(0,1fr))]">
        {/* 第 1 格：账号总数与四态可点下钻 */}
        <div className="col-span-2 flex flex-wrap items-center justify-between gap-x-2 gap-y-2 px-[14px] py-[13px] min-[1080px]:col-span-1 min-[1280px]:px-[16px]">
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
                      style={{ backgroundColor: `var(--status-${status}-bar)` }}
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
        </div>

        {/* 第 2 格：选期调用次数 */}
        <div className="flex flex-col justify-between gap-1 border-t px-[14px] py-[13px] transition-colors hover:bg-[var(--hover)]/60 odd:border-l min-[1080px]:border-t-0 min-[1080px]:border-l min-[1280px]:px-[16px]">
          <span className="flex items-center gap-1.5 text-[var(--muted-foreground)]">
            <Activity
              size={14}
              className="shrink-0 text-[var(--status-info)]"
              aria-hidden="true"
            />
            <span>调用次数</span>
          </span>
          <div className="flex items-baseline gap-2">
            <span className="text-[22px] font-semibold leading-tight tracking-tight text-[var(--foreground)]">
              {total !== undefined ? total.toLocaleString('zh-CN') : '—'}
            </span>
          </div>
          <span className="truncate text-[11.5px] text-[var(--muted-foreground)]">
            {success !== undefined && avgPerBucket !== null
              ? `成功 ${success.toLocaleString('zh-CN')} · 均 ${avgPerBucket.toLocaleString('zh-CN')}/${bucketUnit}`
              : '—'}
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
            {total !== undefined && success !== undefined
              ? total > 0
                ? `成功 ${success.toLocaleString('zh-CN')} / 总 ${total.toLocaleString('zh-CN')}`
                : '当前区间暂无样本'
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
                failed && failed > 0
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
                failed && failed > 0
                  ? 'text-[var(--status-abnormal)]'
                  : 'text-[var(--foreground)]',
              )}
            >
              {failed !== undefined ? failed.toLocaleString('zh-CN') : '—'}
            </span>
            {failRate !== null && failed !== undefined && failed > 0 && (
              <Badge
                variant={failRate >= 10 ? 'abnormal' : 'limited'}
                className="h-[19px] px-1.5 text-[10.5px]"
              >
                {failRate.toFixed(1)}%
              </Badge>
            )}
          </div>
          <span className="truncate text-[11.5px] text-[var(--muted-foreground)]">
            {failed !== undefined
              ? peakFailed
                ? `峰值 ${peakFailed.count} 次 · ${peakFailed.bucket}`
                : '当前区间零异常'
              : '—'}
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
              {activeModelCount !== undefined ? activeModelCount : '—'}
            </span>
            {activeChannelCount !== undefined && activeChannelCount > 0 && (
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
            title={
              topModel
                ? `主力模型 ${topModel.model}（占比 ${topModel.sharePercent.toFixed(1)}%）`
                : undefined
            }
          >
            {topModel
              ? `主力 ${topModel.model} · ${topModel.sharePercent.toFixed(1)}%`
              : '—'}
          </span>
        </div>
      </Card>
    </section>
  )
}
