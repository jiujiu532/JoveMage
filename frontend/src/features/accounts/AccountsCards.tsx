import { useRef } from 'react'
import { Eye } from 'lucide-react'
import type { AccountQuota, AccountRecord } from '@/contracts/console'
import {
  formatChannelLabel,
  formatRouteLineLabel,
  formatUtc8DateTime,
} from '@/lib/formatters'
import type { CardDensity } from '@/lib/preferences'
import { cn } from '@/lib/utils'
import { MicroCopyButton } from '@/components/console/CollapsibleErrorBar'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { AccountStatusBadge } from '@/components/ui/status-badge'

export interface AccountsCardsProps {
  items: readonly AccountRecord[]
  selectedIds: ReadonlySet<string>
  cardDensity: CardDensity
  isInitialLoading: boolean
  showSkeleton: boolean
  privacyMasked?: boolean
  onToggleRow: (id: string, checked: boolean, shiftKey: boolean) => void
  onOpenDetail: (id: string) => void
}

function formatChannelRoute(item: AccountRecord): string {
  if (item.channel === 'chatgpt') {
    return `${formatChannelLabel(item.channel)} · ${formatRouteLineLabel(item.routeLine)}`
  }
  return formatChannelLabel(item.channel)
}

function CardQuotaDisplay({ quota }: { quota: AccountQuota }) {
  if (quota.kind === 'unlimited') {
    return (
      <span className="inline-flex h-[22px] items-center rounded-[6px] bg-[var(--primary-soft)] px-2 text-[12px] font-medium text-[var(--primary-text)]">
        {quota.label}
      </span>
    )
  }
  if (quota.kind === 'unknown') {
    return (
      <span className="inline-flex h-[22px] items-center rounded-[6px] bg-[var(--status-disabled-bg)] px-2 text-[12px] text-[var(--status-disabled)]">
        {quota.label}
      </span>
    )
  }
  const isZero = (quota.remaining ?? 0) === 0
  return (
    <span
      className={cn(
        'text-[13px] num-tabular',
        isZero
          ? 'font-semibold text-[var(--status-limited)]'
          : 'font-medium text-[var(--foreground)]',
      )}
    >
      {quota.label}
    </span>
  )
}

export function AccountsCards({
  items,
  selectedIds,
  cardDensity,
  isInitialLoading,
  showSkeleton,
  privacyMasked = false,
  onToggleRow,
  onOpenDetail,
}: AccountsCardsProps) {
  const shiftKeyRef = useRef(false)

  const gridClass =
    cardDensity === 'single'
      ? 'grid shrink-0 grid-cols-1 gap-3'
      : 'grid shrink-0 grid-cols-1 gap-3 md:grid-cols-2'

  if (isInitialLoading) {
    if (!showSkeleton) {
      return <div className="min-h-[260px]" aria-busy="true" />
    }
    return (
      <div className={gridClass} aria-hidden="true">
        {Array.from({ length: 4 }).map((_, idx) => (
          <div
            key={`card-skeleton-${idx}`}
            className="space-y-3 rounded-xl border border-[var(--border)] bg-[var(--card)] p-4 shadow-[var(--shadow-sm)]"
          >
            <div className="flex items-start justify-between gap-3">
              <div className="flex items-start gap-2.5">
                <div className="console-skeleton mt-0.5 h-4 w-4 rounded-[5px]" />
                <div className="console-skeleton h-4 w-32 rounded" />
              </div>
              <div className="console-skeleton h-5 w-16 rounded-full" />
            </div>
            <div className="grid grid-cols-2 gap-2.5 pt-1">
              <div className="console-skeleton h-4 w-24 rounded" />
              <div className="console-skeleton h-4 w-20 rounded" />
              <div className="console-skeleton col-span-2 h-4 w-48 rounded" />
            </div>
            <div className="flex items-center justify-between border-t border-[var(--border)] pt-3">
              <div className="console-skeleton h-3 w-28 rounded" />
              <div className="console-skeleton h-7 w-20 rounded-md" />
            </div>
          </div>
        ))}
      </div>
    )
  }

  return (
    <div className={gridClass} data-card-density={cardDensity}>
      {items.map((item) => {
        const isSelected = selectedIds.has(item.id)
        const labelTarget = privacyMasked ? item.id : item.identifier
        return (
          <article
            key={item.id}
            data-selected={isSelected ? 'true' : undefined}
            className="dk-mob-dl-card justify-between gap-3 p-4 shadow-[var(--shadow-sm)]"
          >
            <div className="space-y-3">
              <div className="flex items-start justify-between gap-2.5">
                <div className="flex min-w-0 flex-1 items-start gap-2.5">
                  <Checkbox
                    checked={isSelected}
                    aria-label={`选择账号 ${labelTarget}`}
                    className="mt-0.5"
                    onClick={(event) => {
                      shiftKeyRef.current = event.shiftKey
                    }}
                    onCheckedChange={(checked) => {
                      const withShift = shiftKeyRef.current
                      shiftKeyRef.current = false
                      onToggleRow(item.id, checked === true, withShift)
                    }}
                  />
                  <div className="dk-copyable min-w-0 flex-1">
                    <h3
                      data-sensitive=""
                      className="min-w-0 flex-1 wrap-anywhere text-[13px] leading-snug font-semibold text-[var(--foreground)]"
                      title={privacyMasked ? undefined : item.identifier}
                    >
                      {item.identifier}
                    </h3>
                    <MicroCopyButton
                      value={item.identifier}
                      label={
                        privacyMasked
                          ? `复制账号 ${item.id}`
                          : `复制账号 ${item.identifier}`
                      }
                      copiedText="已复制账号"
                    />
                  </div>
                </div>
                <AccountStatusBadge status={item.status} className="shrink-0" />
              </div>

              <dl className="grid grid-cols-2 gap-x-3 gap-y-2 text-[12px]">
                <div className="min-w-0">
                  <dt className="text-[11px] text-[var(--muted-foreground)]">
                    渠道 / 线路
                  </dt>
                  <dd className="mt-0.5">
                    <span className="inline-flex h-[22px] items-center rounded-[6px] bg-[var(--elevated)]/80 px-2 text-[12px] font-medium text-[var(--foreground)]">
                      {formatChannelRoute(item)}
                    </span>
                  </dd>
                </div>

                <div className="min-w-0">
                  <dt className="text-[11px] text-[var(--muted-foreground)]">
                    额度 / 积分
                  </dt>
                  <dd className="mt-0.5">
                    <CardQuotaDisplay quota={item.quota} />
                  </dd>
                </div>

                <div className="col-span-2 min-w-0">
                  <dt className="text-[11px] text-[var(--muted-foreground)]">
                    分组
                  </dt>
                  <dd
                    className="mt-0.5 truncate text-[12px] text-[var(--foreground)]"
                    title={item.group}
                  >
                    {item.group}
                  </dd>
                </div>
              </dl>
            </div>

            <div className="flex items-center justify-between gap-2 border-t border-[var(--border)] pt-2.5">
              <span
                title={item.lastCheckedAt ?? '不可用'}
                className="truncate text-[11px] text-[var(--muted-foreground)] num-tabular"
              >
                上次检测{' '}
                {item.lastCheckedAt
                  ? formatUtc8DateTime(item.lastCheckedAt)
                  : '不可用'}
              </span>
              <Button
                variant="outline"
                size="sm"
                data-account-detail-trigger={item.id}
                aria-label={`查看 ${labelTarget} 详情`}
                onClick={() => onOpenDetail(item.id)}
                className="shrink-0"
              >
                <Eye className="h-3.5 w-3.5" strokeWidth={1.75} aria-hidden="true" />
                <span>查看详情</span>
              </Button>
            </div>
          </article>
        )
      })}
    </div>
  )
}
