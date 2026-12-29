import { useEffect, useRef } from 'react'
import { useQuery } from '@tanstack/react-query'
import { AlertTriangle, Clock, Info } from 'lucide-react'
import type { AccountQuota } from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import { useDelayedLoading } from '@/hooks/useDelayedLoading'
import { formatChannelLabel, formatRouteLineLabel } from '@/lib/formatters'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from '@/components/ui/dialog'
import { AccountStatusBadge } from '@/components/ui/status-badge'

export interface AccountDetailDrawerProps {
  accountId: string | null
  /** 短期单调修订号，用于隔离查询缓存键且不把账号标识写入缓存键 */
  requestRevision?: number
  isMobile: boolean
  onClose: () => void
}

function escapeAttrSelector(value: string): string {
  if (typeof CSS !== 'undefined' && typeof CSS.escape === 'function') {
    return CSS.escape(value)
  }
  return value.replace(/["\\]/g, '\\$&')
}

function describeQuotaExplanation(quota: AccountQuota): string {
  const unitText =
    quota.unit === 'images_per_day'
      ? '单位：张/日（图片软上限）'
      : '单位：积分'

  if (quota.kind === 'unlimited') {
    return `${unitText} · 不限量额度，不与数值型余额相加`
  }
  if (quota.kind === 'unknown') {
    return `${unitText} · 暂未同步或待探测，不代表零额`
  }
  if ((quota.remaining ?? 0) === 0) {
    return `${unitText} · 明确为零额，区别于未知或无限`
  }
  return `${unitText} · 当前可用数值型余额`
}

export function AccountDetailDrawer({
  accountId,
  requestRevision = 0,
  isMobile,
  onClose,
}: AccountDetailDrawerProps) {
  const { dataSource } = useConsoleServices()
  const session = useAuthSession()
  const lastOpenedIdRef = useRef<string | null>(null)

  useEffect(() => {
    if (accountId) {
      lastOpenedIdRef.current = accountId
    }
  }, [accountId])

  const detailQuery = useQuery({
    queryKey: ['account-detail', session.sessionEpoch, requestRevision],
    queryFn: ({ signal }) => dataSource.getAccountDetail(accountId!, signal),
    enabled: Boolean(accountId) && session.authenticated,
    retry: false,
    refetchOnWindowFocus: false,
  })

  const isInitialLoading =
    Boolean(accountId) && !detailQuery.data && detailQuery.isPending
  const showSkeleton = useDelayedLoading(isInitialLoading, 150)
  const detail = detailQuery.data

  const channelRouteDisplay = detail
    ? detail.channel === 'chatgpt'
      ? `${formatChannelLabel(detail.channel)} · ${formatRouteLineLabel(detail.routeLine)}`
      : `${formatChannelLabel(detail.channel)}（${formatRouteLineLabel(detail.routeLine)}）`
    : ''

  return (
    <Dialog
      open={Boolean(accountId)}
      onOpenChange={(nextOpen) => {
        if (!nextOpen) onClose()
      }}
    >
      <DialogContent
        side={isMobile ? 'bottom' : 'right'}
        className="p-0"
        onCloseAutoFocus={(event) => {
          event.preventDefault()
          const targetId = lastOpenedIdRef.current
          if (targetId) {
            const selector = `[data-account-detail-trigger="${escapeAttrSelector(targetId)}"]`
            const triggerEl = document.querySelector<HTMLElement>(selector)
            if (triggerEl && triggerEl.isConnected) {
              triggerEl.focus({ preventScroll: true })
              // 断点切换可能令原行移出视口；可见时 nearest 不改变位置。
              triggerEl.scrollIntoView?.({ block: 'nearest', inline: 'nearest' })
              return
            }
          }
          document.getElementById('console-page-heading')?.focus()
        }}
      >
        <div className="border-b border-[var(--border)] px-5 py-4 pr-12">
          <DialogTitle className="break-words">
            {detail ? detail.identifier : '账号只读详情'}
          </DialogTitle>
          <DialogDescription className="mt-1 flex flex-wrap items-center gap-2">
            {detail ? (
              <>
                <span className="font-mono-tech">{detail.id}</span>
                <AccountStatusBadge status={detail.status} />
              </>
            ) : (
              <span>查看脱敏后的模拟账号只读信息</span>
            )}
          </DialogDescription>
        </div>

        <div className="console-scroll flex-1 space-y-4 overflow-y-auto px-5 py-4">
          {isInitialLoading ? (
            showSkeleton ? (
              <div className="space-y-4" aria-hidden="true">
                <div className="h-20 rounded-xl console-skeleton" />
                <div className="space-y-2.5 rounded-xl border border-[var(--border)] p-4">
                  {Array.from({ length: 6 }).map((_, idx) => (
                    <div
                      key={`detail-sk-${idx}`}
                      className="flex items-center justify-between gap-4"
                    >
                      <div className="h-3.5 w-20 rounded console-skeleton" />
                      <div className="h-3.5 w-40 rounded console-skeleton" />
                    </div>
                  ))}
                </div>
              </div>
            ) : (
              <div className="min-h-[200px]" aria-busy="true" />
            )
          ) : detailQuery.isError && !detail ? (
            <div
              role="alert"
              className="flex flex-col items-start gap-3 rounded-xl border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] p-4 text-[var(--foreground)]"
            >
              <div className="flex items-center gap-2 font-semibold text-[var(--status-abnormal)]">
                <AlertTriangle className="h-4 w-4 shrink-0" aria-hidden="true" />
                <span>账号详情读取失败</span>
              </div>
              <p className="text-[12px] text-[var(--muted-foreground)]">
                {detailQuery.error instanceof Error
                  ? detailQuery.error.message
                  : '读取模拟账号详情时发生异常，请重试。'}
              </p>
              <Button
                variant="outline"
                size="sm"
                onClick={() => void detailQuery.refetch()}
              >
                重试
              </Button>
            </div>
          ) : detail ? (
            <>
              {detailQuery.isError && (
                <div
                  role="alert"
                  className="flex items-center justify-between gap-3 rounded-xl border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)] px-3.5 py-2.5 text-[12px]"
                >
                  <span className="text-[var(--foreground)]">
                    详情刷新失败，当前展示为上次缓存数据。
                  </span>
                  <Button
                    variant="outline"
                    size="sm"
                    onClick={() => void detailQuery.refetch()}
                  >
                    重试
                  </Button>
                </div>
              )}

              <section className="space-y-2 rounded-xl border border-[var(--border)] bg-[var(--canvas)] p-3.5">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <span className="text-[12px] font-medium text-[var(--muted-foreground)]">
                    当前状态与诊断说明
                  </span>
                  <AccountStatusBadge status={detail.status} />
                </div>
                <p className="text-[13px] font-medium text-[var(--foreground)]">
                  {detail.statusSummary}
                </p>
                <p className="text-[12px] leading-relaxed text-[var(--muted-foreground)]">
                  {detail.statusReason}
                </p>
                {detail.cooldownUntil && (
                  <div className="flex items-center gap-1.5 rounded-lg border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)] px-2.5 py-1.5 text-[12px] text-[var(--status-limited)] num-tabular">
                    <Clock className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
                    <span>冷却截止：{detail.cooldownUntil}</span>
                  </div>
                )}
              </section>

              <dl className="divide-y divide-[var(--border)] rounded-xl border border-[var(--border)] bg-[var(--canvas)] text-[13px]">
                <div className="grid grid-cols-1 gap-1 px-3.5 py-2.5 sm:grid-cols-[112px_1fr] sm:gap-3">
                  <dt className="text-[12px] text-[var(--muted-foreground)]">
                    账号标识
                  </dt>
                  <dd className="break-all font-medium text-[var(--foreground)]">
                    {detail.identifier}
                  </dd>
                </div>

                <div className="grid grid-cols-1 gap-1 px-3.5 py-2.5 sm:grid-cols-[112px_1fr] sm:gap-3">
                  <dt className="text-[12px] text-[var(--muted-foreground)]">
                    合成 ID
                  </dt>
                  <dd className="font-mono-tech text-[12px] text-[var(--foreground)]">
                    {detail.id}
                  </dd>
                </div>

                <div className="grid grid-cols-1 gap-1 px-3.5 py-2.5 sm:grid-cols-[112px_1fr] sm:gap-3">
                  <dt className="text-[12px] text-[var(--muted-foreground)]">
                    渠道 / 线路
                  </dt>
                  <dd className="text-[var(--foreground)]">
                    {channelRouteDisplay}
                  </dd>
                </div>

                <div className="grid grid-cols-1 gap-1 px-3.5 py-2.5 sm:grid-cols-[112px_1fr] sm:gap-3">
                  <dt className="text-[12px] text-[var(--muted-foreground)]">
                    所属分组
                  </dt>
                  <dd className="break-words text-[var(--foreground)]">
                    {detail.group}
                  </dd>
                </div>

                <div className="grid grid-cols-1 gap-1 px-3.5 py-2.5 sm:grid-cols-[112px_1fr] sm:gap-3">
                  <dt className="text-[12px] text-[var(--muted-foreground)]">
                    额度 / 积分
                  </dt>
                  <dd className="space-y-0.5">
                    <div className="font-medium text-[var(--foreground)] num-tabular">
                      {detail.quota.label}
                    </div>
                    <div className="text-[11px] text-[var(--muted-foreground)]">
                      {describeQuotaExplanation(detail.quota)}
                    </div>
                  </dd>
                </div>

                <div className="grid grid-cols-1 gap-1 px-3.5 py-2.5 sm:grid-cols-[112px_1fr] sm:gap-3">
                  <dt className="text-[12px] text-[var(--muted-foreground)]">
                    近 24 小时调用
                  </dt>
                  <dd className="num-tabular text-[var(--foreground)]">
                    {detail.recentCalls24h} 次
                  </dd>
                </div>

                <div className="grid grid-cols-1 gap-1 px-3.5 py-2.5 sm:grid-cols-[112px_1fr] sm:gap-3">
                  <dt className="text-[12px] text-[var(--muted-foreground)]">
                    最近核检时间
                  </dt>
                  <dd className="num-tabular text-[var(--foreground)]">
                    {detail.lastCheckedAt}
                  </dd>
                </div>

                <div className="grid grid-cols-1 gap-1 px-3.5 py-2.5 sm:grid-cols-[112px_1fr] sm:gap-3">
                  <dt className="text-[12px] text-[var(--muted-foreground)]">
                    最近使用时间
                  </dt>
                  <dd className="num-tabular text-[var(--foreground)]">
                    {detail.lastUsedAt ?? '暂无记录'}
                  </dd>
                </div>
              </dl>

              <div className="flex items-start gap-2 rounded-xl border border-[var(--border)] bg-[var(--elevated)] px-3.5 py-3 text-[12px] text-[var(--muted-foreground)]">
                <Info
                  className="mt-0.5 h-4 w-4 shrink-0 text-[var(--primary-text)]"
                  aria-hidden="true"
                />
                <span>{detail.readOnlyNotice}</span>
              </div>
            </>
          ) : null}
        </div>

        <div className="flex items-center justify-end border-t border-[var(--border)] px-5 py-3">
          <Button variant="outline" size="sm" onClick={onClose}>
            关闭
          </Button>
        </div>
      </DialogContent>
    </Dialog>
  )
}
