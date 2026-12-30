import { useMemo, useState } from 'react'
import {
  Ban,
  CircleAlert,
  CircleCheck,
  CircleMinus,
  Clock,
  HelpCircle,
  Infinity as InfinityIcon,
  Search,
  Server,
  Wallet,
} from 'lucide-react'
import { Badge, type BadgeProps } from '@/components/ui/badge'
import { Card } from '@/components/ui/card'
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

interface ChannelDetailsProps extends OverviewPageProps {
  mode?: 'real' | 'demo'
  channels: ChannelOverviewItem[]
  stats?: OverviewStatsSnapshot
  calls?: OverviewCallsSnapshot
}

const HEALTH_META: Record<
  ChannelOverviewItem['healthStatus'],
  {
    label: string
    variant: NonNullable<BadgeProps['variant']>
    icon: typeof CircleCheck
  }
> = {
  healthy: { label: '运行健康', variant: 'normal', icon: CircleCheck },
  degraded: { label: '部分限流', variant: 'limited', icon: Clock },
  attention: { label: '需关注', variant: 'abnormal', icon: CircleAlert },
  empty: { label: '无账号', variant: 'neutral', icon: CircleMinus },
  disabled: { label: '全部禁用', variant: 'disabled', icon: Ban },
}

const heading =
  'sticky top-0 z-10 h-[34px] border-b bg-[var(--card)] text-[12px] font-medium text-[var(--muted-foreground)]'
const title =
  'flex h-[46px] shrink-0 items-center gap-2 border-b px-[14px] text-[14px] font-semibold'
const scroll = 'console-scroll max-h-[280px] overflow-auto scroll-pt-[34px]'

export function ChannelDetails({
  mode,
  channels,
  stats,
  calls,
  onDrilldownAccounts,
}: ChannelDetailsProps) {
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
    <p className="grid min-h-28 place-items-center text-[var(--muted-foreground)]">
      {filter ? '没有匹配的渠道' : '暂无渠道'}
    </p>
  )

  return (
    <section
      aria-label="渠道状态与单位余额"
      className="grid min-w-0 gap-[12px] text-[13px] num-tabular xl:grid-cols-2"
    >
      {/* 左卡：渠道账号健康与状态分布 */}
      <Card className="min-w-0 overflow-hidden">
        <div className={title}>
          <Server
            size={15}
            className="shrink-0 text-[var(--primary)]"
            aria-hidden="true"
          />
          <h2>渠道账号</h2>
          {searchable ? (
            <label className="ml-auto flex min-w-0 items-center gap-1.5 rounded-lg border bg-[var(--canvas)]/60 px-2 text-[12px] font-normal">
              <Search
                size={13}
                className="shrink-0 text-[var(--muted-foreground)]"
                aria-hidden="true"
              />
              <input
                type="search"
                placeholder="搜索渠道"
                aria-label="搜索渠道"
                value={search}
                onChange={(e) => setSearch(e.target.value)}
                className="h-[28px] w-[124px] min-w-0 bg-transparent outline-none"
              />
            </label>
          ) : (
            <span className="ml-auto text-[11.5px] font-normal text-[var(--muted-foreground)]">
              {rows.length} 个渠道 · {totalAccounts} 账号
            </span>
          )}
        </div>

        {rows.length ? (
          <div className={scroll}>
            <table className="w-full min-w-[500px] table-fixed border-separate border-spacing-0 text-center">
              <thead>
                <tr>
                  <th className={`${heading} w-[29%] pl-3.5 text-left`}>渠道</th>
                  <th className={`${heading} w-[19%] text-left`}>健康</th>
                  <th className={`${heading} w-[10%]`}>总数</th>
                  {ACCOUNT_STATUSES.map((status) => (
                    <th key={status} className={`${heading} w-[10.5%]`}>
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
                    const HealthIcon = health.icon
                    const dotColor = getChannelColor(channel, idx)
                    return (
                      <tr
                        className="h-[52px] transition-colors hover:bg-[var(--hover)] [&>td]:border-t [&>th]:border-t first:[&>td]:border-t-0 first:[&>th]:border-t-0"
                        key={channel}
                      >
                        <th
                          scope="row"
                          aria-label={label}
                          className="pl-3.5 pr-2 text-left font-medium"
                          title={`${label} · ${routesLabel}`}
                        >
                          <div className="flex items-center gap-2">
                            <span
                              className="size-2 shrink-0 rounded-full"
                              style={{ backgroundColor: dotColor }}
                              aria-hidden="true"
                            />
                            <span className="truncate font-semibold text-[var(--foreground)]">
                              {label}
                            </span>
                          </div>
                          <span
                            aria-hidden="true"
                            className="mt-0.5 block truncate pl-4 text-[11px] font-normal text-[var(--subtle-foreground)]"
                          >
                            {routesLabel}
                          </span>
                        </th>
                        <td className="text-left">
                          <Badge
                            variant={health.variant}
                            className="h-[21px] px-1.5 text-[11px]"
                          >
                            <HealthIcon size={11} aria-hidden="true" />
                            <span>{health.label}</span>
                          </Badge>
                        </td>
                        <td>
                          <button
                            type="button"
                            className="inline-flex min-h-[28px] min-w-[30px] cursor-pointer items-center justify-center rounded-md px-1.5 font-semibold text-[var(--foreground)] transition-colors hover:bg-[var(--elevated)] hover:text-[var(--primary-text)] focus-visible:-outline-offset-2"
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
                                  'inline-flex min-h-[26px] min-w-[28px] cursor-pointer items-center justify-center rounded-md px-1.5 font-medium transition-colors focus-visible:-outline-offset-2',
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
          empty
        )}
      </Card>

      {/* 右卡：渠道余额与单位隔离明细 */}
      <Card className="min-w-0 overflow-hidden">
        <div className={title}>
          <Wallet
            size={15}
            className="shrink-0 text-[var(--chart-2)]"
            aria-hidden="true"
          />
          <h2>渠道余额</h2>
          <span className="ml-auto text-[11.5px] font-normal text-[var(--muted-foreground)]">
            按单位独立核算
          </span>
        </div>

        {rows.length ? (
          <div className={scroll}>
            <table className="w-full min-w-[500px] table-fixed border-separate border-spacing-0 text-left">
              <thead>
                <tr>
                  <th className={`${heading} w-[21%] pl-3.5`}>渠道</th>
                  <th className={`${heading} w-[21%] text-right`}>可用余额</th>
                  <th className={`${heading} w-[17%] text-right`}>选期调用</th>
                  <th className={`${heading} w-[41%] pr-3.5 text-right`}>
                    特殊额度账号
                  </th>
                </tr>
              </thead>
              <tbody>
                {rows.map((item, idx) => {
                  const { balance, channel, label, counts } = item
                  const images = balance.unit === 'images_per_day'
                  const unlimitedCount = balance.unlimitedCount ?? 0
                  const isRealModeBalance =
                    mode !== undefined ? mode === 'real' : balance.zeroCount === null
                  const isAllDisabled =
                    counts.total > 0 && counts.disabled === counts.total
                  // 真实后端 SummarizeAccounts 剔除禁用账号，计次基数同样排除 disabled，避免禁用+无限或全禁用误显 0
                  const activeBaseCount = isRealModeBalance
                    ? Math.max(0, counts.total - counts.disabled)
                    : counts.total
                  const numericAccountCount = Math.max(
                    0,
                    activeBaseCount - balance.unknownCount - unlimitedCount,
                  )
                  const showNumericBalance =
                    balance.numericTotal !== null &&
                    counts.total > 0 &&
                    !isAllDisabled &&
                    (numericAccountCount > 0 || balance.numericTotal > 0)
                  const balanceSubtext =
                    balance.numericTotal === null
                      ? '暂无数值汇总'
                      : counts.total === 0
                        ? '无账号'
                        : isAllDisabled
                          ? '全部已禁用'
                          : !showNumericBalance
                            ? '无数值账户'
                            : numericAccountCount > 0
                              ? `${numericAccountCount} 个计次号`
                              : images
                                ? '图片配额合计'
                                : '积分余额合计'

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
                  const hasSpecial = hasUnlimited || hasUnknown || hasZero

                  return (
                    <tr
                      key={channel}
                      className="h-[52px] transition-colors hover:bg-[var(--hover)] [&>td]:border-t [&>th]:border-t first:[&>td]:border-t-0 first:[&>th]:border-t-0"
                    >
                      <th
                        scope="row"
                        aria-label={label}
                        title={label}
                        className="pl-3.5 pr-2 font-medium"
                      >
                        <div className="flex items-center gap-2">
                          <span
                            className="size-2 shrink-0 rounded-full"
                            style={{ backgroundColor: dotColor }}
                            aria-hidden="true"
                          />
                          <button
                            type="button"
                            className="cursor-pointer truncate font-semibold text-[var(--foreground)] transition-colors hover:text-[var(--primary-text)] hover:underline"
                            onClick={() => onDrilldownAccounts({ channel })}
                          >
                            {label}
                          </button>
                        </div>
                        <span className="mt-0.5 block pl-4">
                          <Badge
                            variant={images ? 'primary' : 'info'}
                            className="h-[17px] px-1.5 text-[10px]"
                          >
                            {images ? '图片额度' : '可用积分'}
                          </Badge>
                        </span>
                      </th>

                      <td className="text-right">
                        <div className="font-semibold text-[var(--foreground)]">
                          {showNumericBalance
                            ? `${balance.numericTotal!.toLocaleString('zh-CN')} ${images ? '张/日' : '积分'}`
                            : '—'}
                        </div>
                        <div className="text-[11px] text-[var(--subtle-foreground)]">
                          {balanceSubtext}
                        </div>
                      </td>

                      <td className="text-right">
                        {channelCalls !== undefined ? (
                          <>
                            <div className="font-medium text-[var(--foreground)]">
                              {channelCalls.toLocaleString('zh-CN')} 次
                            </div>
                            <div className="text-[11px] text-[var(--subtle-foreground)]">
                              {callShare ? `占比 ${callShare}%` : '—'}
                            </div>
                          </>
                        ) : stats && !statsHasCoveredBuckets ? (
                          <>
                            <div className="text-[var(--subtle-foreground)]">
                              —
                            </div>
                            <div className="text-[11px] text-[var(--subtle-foreground)]">
                              {stats.coverage.status === 'invalidated'
                                ? '重建中'
                                : '等待覆盖'}
                            </div>
                          </>
                        ) : (
                          <span className="text-[var(--subtle-foreground)]">
                            —
                          </span>
                        )}
                      </td>

                      <td className="pl-2 pr-3.5 text-right">
                        {hasSpecial ? (
                          <div className="flex flex-wrap justify-end gap-1">
                            {hasUnlimited && (
                              <Badge
                                variant="info"
                                className="h-[20px] px-1.5 text-[11px]"
                              >
                                <InfinityIcon size={11} aria-hidden="true" />
                                <span>无限 {balance.unlimitedCount}</span>
                              </Badge>
                            )}
                            {hasUnknown && (
                              <Badge
                                variant="neutral"
                                className="h-[20px] px-1.5 text-[11px]"
                              >
                                <HelpCircle size={11} aria-hidden="true" />
                                <span>未知 {balance.unknownCount}</span>
                              </Badge>
                            )}
                            {hasZero && (
                              <Badge
                                variant="limited"
                                className="h-[20px] px-1.5 text-[11px]"
                              >
                                <Ban size={11} aria-hidden="true" />
                                <span>零额 {balance.zeroCount}</span>
                              </Badge>
                            )}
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
        ) : (
          empty
        )}
      </Card>
    </section>
  )
}
