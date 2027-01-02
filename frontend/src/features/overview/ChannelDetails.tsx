import { useMemo, useState } from 'react'
import { Search } from 'lucide-react'
import { EmptyState } from '@/components/console/EmptyState'
import { Card } from '@/components/ui/card'
import { SegmentedControl } from '@/components/ui/segmented-control'
import type {
  ChannelOverviewItem,
  OverviewCallsSnapshot,
  OverviewStatsSnapshot,
} from '@/contracts/console'
import { formatAccountStatusLabel } from '@/lib/formatters'
import { ACCOUNT_STATUSES } from '@/lib/routes'
import { cn } from '@/lib/utils'
import { getChannelColor } from './channelColors'
import type { OverviewPageProps } from './OverviewPage'
import { RecentOpsCard } from './RecentOpsCard'

type ChannelStatusTab = 'accounts' | 'balance'

const CHANNEL_TAB_OPTIONS: readonly {
  value: ChannelStatusTab
  label: string
}[] = [
  { value: 'accounts', label: '账号' },
  { value: 'balance', label: '余额' },
]

interface ChannelDetailsProps extends OverviewPageProps {
  channels: ChannelOverviewItem[]
  stats?: OverviewStatsSnapshot
  calls?: OverviewCallsSnapshot
  onRecentOpsSettled?: () => void
}

const HEALTH_META: Record<
  ChannelOverviewItem['healthStatus'],
  {
    label: string
    dotClass: string
    textClass: string
  }
> = {
  healthy: {
    label: '运行健康',
    dotClass: 'bg-[var(--status-normal-bar)]',
    textClass: 'text-[var(--status-normal)]',
  },
  degraded: {
    label: '部分限流',
    dotClass: 'bg-[var(--status-limited-bar)]',
    textClass: 'text-[var(--status-limited)]',
  },
  attention: {
    label: '需关注',
    dotClass: 'bg-[var(--status-abnormal-bar)]',
    textClass: 'text-[var(--status-abnormal)]',
  },
  empty: {
    label: '无账号',
    dotClass: 'bg-[var(--status-disabled-bar)]',
    textClass: 'text-[var(--muted-foreground)]',
  },
  disabled: {
    label: '全部禁用',
    dotClass: 'bg-[var(--status-disabled-bar)]',
    textClass: 'text-[var(--muted-foreground)]',
  },
}

const heading =
  'sticky top-0 z-10 h-[32px] border-b border-[var(--border)] bg-[var(--card)] text-[12px] font-medium text-[var(--muted-foreground)]'
const scroll =
  'console-scroll min-h-0 flex-1 overflow-auto scroll-pt-[32px]'

/**
 * 底部 1:1 运维明细区：
 * - 左半：合并后的「渠道状态」卡（卡头右侧 [账号 | 余额] 分段切换，严格保持图片额度与积分独立核算）；
 * - 右半：「近期异常与待核验」运维快捷卡（异常/待核验直达 + 零异常绿灯健康态与 3 个快捷业务入口）。
 */
export function ChannelDetails({
  channels,
  stats,
  calls,
  onDrilldownAccounts,
  onNavigate,
  onRecentOpsSettled,
}: ChannelDetailsProps) {
  const [activeTab, setActiveTab] = useState<ChannelStatusTab>('accounts')
  const [search, setSearch] = useState('')
  const searchable = channels.length >= 8
  const filter = searchable ? search.trim().toLowerCase() : ''
  const rows = channels.filter(({ label }) =>
    label.toLowerCase().includes(filter),
  )

  const totalAccounts = useMemo(
    () => rows.reduce((sum, item) => sum + item.counts.total, 0),
    [rows],
  )

  const statsHasCoveredBuckets = Boolean(
    stats &&
      stats.coverage.status !== 'invalidated' &&
      (stats.coverage.complete ||
        stats.buckets.length === 0 ||
        stats.buckets.some((bucket) => bucket.covered)),
  )

  const statsChannelById = useMemo(() => {
    const map = new Map<string, { total: number; sharePercent: number }>()
    if (!stats || !statsHasCoveredBuckets) return map
    for (const item of stats.channels) {
      if (!item.present) continue
      const id = item.channelId.trim()
      if (!id) continue
      map.set(id, { total: item.total, sharePercent: item.sharePercent })
    }
    return map
  }, [stats, statsHasCoveredBuckets])

  const supportsLegacyChannelBreakdown = Boolean(
    !stats &&
      calls &&
      calls.scope !== 'unavailable' &&
      calls.supportsChannelBreakdown &&
      calls.modelShares,
  )

  const legacyCallsByChannel = useMemo(() => {
    const map = new Map<string, number>()
    if (!supportsLegacyChannelBreakdown || !calls?.modelShares) return map
    for (const item of calls.modelShares) {
      if (!item.channel) continue
      map.set(item.channel, (map.get(item.channel) ?? 0) + item.calls)
    }
    return map
  }, [supportsLegacyChannelBreakdown, calls])

  const legacyTotalCallsInRange =
    supportsLegacyChannelBreakdown && calls?.totalCalls !== null
      ? calls?.totalCalls
      : undefined

  const empty = (
    <EmptyState
      variant="table"
      tone="neutral"
      title={filter ? '没有匹配的渠道' : '暂无渠道数据'}
      className="flex min-h-36 flex-1 flex-col items-center justify-center py-6"
    />
  )

  return (
    <section
      aria-label="渠道状态与近期运维"
      className="grid min-w-0 gap-3 text-[12.5px] num-tabular xl:grid-cols-2"
    >
      {/* 左卡：合并后的「渠道状态」卡（固定窗口高度，内部表格独立滚动，不限制整页滑动） */}
      <Card
        data-slot="overview-channel-status-card"
        className="flex h-[320px] min-w-0 flex-col overflow-hidden"
      >
        <div className="flex min-h-[46px] shrink-0 flex-wrap items-center justify-between gap-2 border-b border-[var(--border)]/70 px-3.5 py-2">
          <div className="flex min-w-0 items-baseline gap-2">
            <h2 className="text-section-title shrink-0 text-[var(--foreground)]">
              渠道状态
            </h2>
            <span className="truncate text-[11.5px] text-[var(--muted-foreground)]">
              {activeTab === 'accounts'
                ? `${rows.length} 个渠道 · ${totalAccounts} 账号`
                : '图片额度与积分独立核算'}
            </span>
          </div>

          <div className="ml-auto flex items-center gap-2">
            {searchable && (
              <label className="flex min-w-0 items-center gap-1.5 rounded-lg border border-[var(--border)] bg-[var(--background)]/65 px-2 text-[12px] font-normal transition-colors focus-within:border-[var(--primary)]">
                <Search
                  className="size-3.5 shrink-0 text-[var(--muted-foreground)]"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
                <input
                  type="search"
                  placeholder="搜索渠道"
                  aria-label="搜索渠道"
                  value={search}
                  onChange={(e) => setSearch(e.target.value)}
                  className="h-[26px] w-[112px] min-w-0 bg-transparent text-[var(--foreground)] outline-none placeholder:text-[var(--subtle-foreground)]"
                />
              </label>
            )}
            <SegmentedControl
              value={activeTab}
              onValueChange={setActiveTab}
              options={CHANNEL_TAB_OPTIONS}
              ariaLabel="渠道状态视图"
              size="xs"
            />
          </div>
        </div>

        {!rows.length ? (
          empty
        ) : activeTab === 'accounts' ? (
          <div className={scroll}>
            <table className="w-full min-w-[480px] table-fixed border-separate border-spacing-0 text-center">
              <thead>
                <tr>
                  <th className={`${heading} w-[28%] pl-3.5 text-left`}>渠道</th>
                  <th className={`${heading} w-[18%] text-left`}>健康</th>
                  <th className={`${heading} w-[10%]`}>总数</th>
                  {ACCOUNT_STATUSES.map((status) => (
                    <th key={status} className={`${heading} w-[11%]`}>
                      {formatAccountStatusLabel(status)}
                    </th>
                  ))}
                </tr>
              </thead>
              <tbody>
                {rows.map(
                  (
                    { channel, label, counts, routesLabel, healthStatus },
                    idx,
                  ) => {
                    const health = HEALTH_META[healthStatus]
                    const dotColor = getChannelColor(channel, idx)
                    return (
                      <tr
                        className="h-[38px] transition-colors hover:bg-[var(--hover)] [&>td]:border-t [&>td]:border-[var(--border)]/60 [&>th]:border-t [&>th]:border-[var(--border)]/60 first:[&>td]:border-t-0 first:[&>th]:border-t-0"
                        key={channel}
                      >
                        <th
                          scope="row"
                          aria-label={label}
                          className="pl-3.5 pr-2 text-left font-medium"
                          title={routesLabel ? `${label} · ${routesLabel}` : label}
                        >
                          <div className="flex min-w-0 items-center gap-2">
                            <span
                              className="size-2 shrink-0 rounded-full"
                              style={{ backgroundColor: dotColor }}
                              aria-hidden="true"
                            />
                            <span className="truncate font-medium text-[var(--foreground)]">
                              {label}
                            </span>
                          </div>
                        </th>
                        <td className="text-left">
                          <span
                            className={cn(
                              'inline-flex items-center gap-1.5 text-[12px] font-medium whitespace-nowrap',
                              health.textClass,
                            )}
                          >
                            <span
                              className={cn(
                                'size-1.5 shrink-0 rounded-full',
                                health.dotClass,
                              )}
                              aria-hidden="true"
                            />
                            <span>{health.label}</span>
                          </span>
                        </td>
                        <td>
                          <button
                            type="button"
                            className="inline-flex h-[26px] min-w-[28px] cursor-pointer items-center justify-center rounded-md px-1.5 font-semibold text-[var(--foreground)] transition-colors hover:bg-[var(--elevated)] hover:text-[var(--primary-text)] focus-visible:-outline-offset-2"
                            aria-label={`查看 ${label} 渠道全部账号，共 ${counts.total} 个`}
                            onClick={() => onDrilldownAccounts({ channel })}
                          >
                            {counts.total}
                          </button>
                        </td>
                        {ACCOUNT_STATUSES.map((status) => {
                          const count = counts[status]
                          const isAlert =
                            count > 0 &&
                            (status === 'limited' || status === 'abnormal')
                          return (
                            <td key={status}>
                              <button
                                type="button"
                                className={cn(
                                  'inline-flex h-[24px] min-w-[26px] cursor-pointer items-center justify-center rounded-md px-1.5 font-medium transition-colors focus-visible:-outline-offset-2',
                                  isAlert &&
                                    status === 'limited' &&
                                    'bg-[var(--status-limited-bg)] font-semibold hover:brightness-95',
                                  isAlert &&
                                    status === 'abnormal' &&
                                    'bg-[var(--status-abnormal-bg)] font-semibold hover:brightness-95',
                                  !isAlert &&
                                    count > 0 &&
                                    'font-semibold hover:bg-[var(--hover)]',
                                  count === 0 &&
                                    'font-normal hover:bg-[var(--hover)]',
                                )}
                                style={{
                                  color: count
                                    ? `var(--status-${status})`
                                    : 'var(--subtle-foreground)',
                                  opacity: count ? 1 : 0.55,
                                }}
                                aria-label={`${label} · ${formatAccountStatusLabel(status)} ${count}`}
                                onClick={() =>
                                  onDrilldownAccounts({ channel, status })
                                }
                              >
                                {count}
                              </button>
                            </td>
                          )
                        })}
                      </tr>
                    )
                  },
                )}
              </tbody>
            </table>
          </div>
        ) : (
          <div className={scroll}>
            <table className="w-full min-w-[480px] table-fixed border-separate border-spacing-0 text-left">
              <thead>
                <tr>
                  <th className={`${heading} w-[22%] pl-3.5`}>渠道</th>
                  <th className={`${heading} w-[25%] text-right`}>可用余额</th>
                  <th className={`${heading} w-[20%] text-right`}>选期调用</th>
                  <th className={`${heading} w-[33%] pr-3.5 text-right`}>
                    特殊额度
                  </th>
                </tr>
              </thead>
              <tbody>
                {rows.map((item, idx) => {
                  const { balance, channel, label, counts } = item
                  const images = balance.unit === 'images_per_day'
                  const unitLabel = images ? '图片额度' : '可用积分'
                  const unlimitedCount = balance.unlimitedCount ?? 0
                  const isAllDisabled =
                    counts.total > 0 && counts.disabled === counts.total
                  // 后端 SummarizeAccounts 剔除禁用账号，计次基数同样排除 disabled，避免禁用+无限或全禁用误显 0
                  const activeBaseCount = Math.max(
                    0,
                    counts.total - counts.disabled,
                  )
                  const numericAccountCount = Math.max(
                    0,
                    activeBaseCount - balance.unknownCount - unlimitedCount,
                  )
                  const showNumericBalance =
                    balance.numericTotal !== null &&
                    counts.total > 0 &&
                    !isAllDisabled &&
                    (numericAccountCount > 0 || balance.numericTotal > 0)
                  const balanceFallbackText =
                    balance.numericTotal === null
                      ? '暂无数值汇总'
                      : counts.total === 0
                        ? '无账号'
                        : isAllDisabled
                          ? '全部已禁用'
                          : '无数值账户'
                  const balanceTitle = showNumericBalance
                    ? `${unitLabel} · ${numericAccountCount > 0 ? `${numericAccountCount} 个计次号` : images ? '图片配额合计' : '积分余额合计'}`
                    : `${unitLabel} · ${balanceFallbackText}`

                  const dotColor = getChannelColor(channel, idx)
                  let channelCalls: number | undefined
                  let callShare: string | null = null
                  if (stats && statsHasCoveredBuckets) {
                    const matched = statsChannelById.get(channel)
                    channelCalls = matched?.total ?? 0
                    callShare = matched
                      ? matched.sharePercent.toFixed(1)
                      : stats.totals.total > 0
                        ? '0.0'
                        : null
                  } else if (supportsLegacyChannelBreakdown) {
                    channelCalls = legacyCallsByChannel.get(channel)
                    callShare =
                      channelCalls !== undefined &&
                      legacyTotalCallsInRange !== undefined &&
                      legacyTotalCallsInRange > 0
                        ? ((channelCalls / legacyTotalCallsInRange) * 100).toFixed(1)
                        : null
                  }

                  const hasUnlimited =
                    balance.unlimitedCount !== null &&
                    balance.unlimitedCount > 0
                  const hasUnknown = balance.unknownCount > 0
                  const hasZero =
                    balance.zeroCount !== null && balance.zeroCount > 0
                  const specialItems: Array<{ text: string; tone?: string }> = []
                  if (hasUnlimited) {
                    specialItems.push({
                      text: `无限 ${balance.unlimitedCount}`,
                      tone: 'text-[var(--status-info)]',
                    })
                  }
                  if (hasUnknown) {
                    specialItems.push({
                      text: `未知 ${balance.unknownCount}`,
                      tone: 'text-[var(--muted-foreground)]',
                    })
                  }
                  if (hasZero) {
                    specialItems.push({
                      text: `零额 ${balance.zeroCount}`,
                      tone: 'text-[var(--status-limited)]',
                    })
                  }

                  return (
                    <tr
                      key={channel}
                      className="h-[38px] transition-colors hover:bg-[var(--hover)] [&>td]:border-t [&>td]:border-[var(--border)]/60 [&>th]:border-t [&>th]:border-[var(--border)]/60 first:[&>td]:border-t-0 first:[&>th]:border-t-0"
                    >
                      <th
                        scope="row"
                        aria-label={label}
                        title={`${label}（${unitLabel}）`}
                        className="pl-3.5 pr-2 font-medium"
                      >
                        <div className="flex min-w-0 items-center gap-2">
                          <span
                            className="size-2 shrink-0 rounded-full"
                            style={{ backgroundColor: dotColor }}
                            aria-hidden="true"
                          />
                          <button
                            type="button"
                            className="cursor-pointer truncate font-medium text-[var(--foreground)] transition-colors hover:text-[var(--primary-text)] hover:underline"
                            onClick={() => onDrilldownAccounts({ channel })}
                          >
                            {label}
                          </button>
                        </div>
                      </th>

                      <td className="text-right" title={balanceTitle}>
                        {showNumericBalance ? (
                          <span className="font-semibold text-[var(--foreground)]">
                            {balance.numericTotal!.toLocaleString('zh-CN')}{' '}
                            {images ? '张/日' : '积分'}
                          </span>
                        ) : (
                          <span className="text-[12px] text-[var(--muted-foreground)]">
                            {balanceFallbackText}
                          </span>
                        )}
                      </td>

                      <td className="text-right">
                        {channelCalls !== undefined ? (
                          <span className="inline-flex items-baseline justify-end gap-1.5">
                            <span className="font-medium text-[var(--foreground)]">
                              {channelCalls.toLocaleString('zh-CN')} 次
                            </span>
                            {callShare ? (
                              <span className="text-[11px] text-[var(--muted-foreground)]">
                                {callShare}%
                              </span>
                            ) : null}
                          </span>
                        ) : stats && !statsHasCoveredBuckets ? (
                          <span className="text-[11.5px] text-[var(--subtle-foreground)]">
                            {stats.coverage.status === 'invalidated'
                              ? '重建中'
                              : '等待覆盖'}
                          </span>
                        ) : (
                          <span className="text-[var(--subtle-foreground)]">
                            —
                          </span>
                        )}
                      </td>

                      <td className="pl-2 pr-3.5 text-right">
                        {specialItems.length > 0 ? (
                          <div className="flex flex-wrap justify-end gap-x-2 gap-y-0.5 text-[11.5px]">
                            {specialItems.map((entry) => (
                              <span
                                key={entry.text}
                                className={cn('font-medium', entry.tone)}
                              >
                                {entry.text}
                              </span>
                            ))}
                          </div>
                        ) : (
                          <span className="text-[12px] text-[var(--subtle-foreground)]">
                            —
                          </span>
                        )}
                      </td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}
      </Card>

      {/* 右卡：近期异常与待核验运维快捷卡 */}
      <RecentOpsCard
        onNavigate={onNavigate}
        onDrilldownAccounts={onDrilldownAccounts}
        onSettled={onRecentOpsSettled}
      />
    </section>
  )
}
