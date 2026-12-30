import { useQuery } from '@tanstack/react-query'
import { AlertTriangle, Inbox, RefreshCw } from 'lucide-react'
import type { AccountUsageEntry } from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import { useDelayedLoading } from '@/hooks/useDelayedLoading'
import { formatUtc8DateTime } from '@/lib/formatters'
import { cn } from '@/lib/utils'
import { Button } from '@/components/ui/button'
import { resolveSafeMutationErrorMessage } from './accountFormUtils'

export interface AccountUsageTabProps {
  accountId: string
  /** 仅当抽屉打开且激活「用量记录」页签时启用查询，严守懒加载 */
  active: boolean
}

function formatUsageTimestamp(ts: number): string {
  if (!Number.isFinite(ts) || ts <= 0) return '—'
  const ms = ts > 1e12 ? ts : ts * 1000
  const date = new Date(ms)
  if (Number.isNaN(date.getTime())) return '—'
  const formatted = formatUtc8DateTime(date.toISOString(), {
    includeSeconds: true,
  })
  return formatted === '—' ? '—' : `${formatted} (UTC+8)`
}

function formatUsageCost(entry: AccountUsageEntry): string {
  const cost = entry.cost
  if (!cost) return '—'
  const parts: string[] = []
  if (typeof cost.quota === 'number') {
    parts.push(`${cost.quota} 张`)
  }
  if (typeof cost.credits === 'number') {
    parts.push(`${cost.credits} 积分`)
  }
  if (parts.length === 0) return '—'
  return cost.aggregated ? `${parts.join(' / ')}（汇总）` : parts.join(' / ')
}

function resultToneClass(result: string): string {
  const normalized = result.trim().toLowerCase()
  if (
    normalized === 'ok' ||
    normalized === 'success' ||
    normalized === 'succeeded' ||
    normalized === 'completed'
  ) {
    return 'border-[var(--status-normal-border)] bg-[var(--status-normal-bg)] text-[var(--status-normal)]'
  }
  if (normalized.includes('limit') || normalized.includes('cooldown')) {
    return 'border-[var(--status-limited-border)] bg-[var(--status-limited-bg)] text-[var(--status-limited)]'
  }
  if (normalized.includes('fail') || normalized.includes('error')) {
    return 'border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] text-[var(--status-abnormal)]'
  }
  return 'border-[var(--border)] bg-[var(--elevated)] text-[var(--muted-foreground)]'
}

export function AccountUsageTab({ accountId, active }: AccountUsageTabProps) {
  const { dataSource } = useConsoleServices()
  const session = useAuthSession()
  const hasUsageApi = typeof dataSource.getAccountUsage === 'function'

  const usageQuery = useQuery({
    queryKey: ['account-usage', session.sessionEpoch, accountId],
    queryFn: ({ signal }) => {
      if (!dataSource.getAccountUsage) {
        throw new Error('当前数据源不支持账号用量查询。')
      }
      return dataSource.getAccountUsage(accountId, {
        limit: 200,
        offset: 0,
        signal,
      })
    },
    enabled: active && session.authenticated && hasUsageApi && Boolean(accountId),
    retry: false,
    staleTime: 15_000,
    refetchOnWindowFocus: false,
  })

  const isInitialLoading = !usageQuery.data && usageQuery.isPending
  const showSkeleton = useDelayedLoading(isInitialLoading, 150)

  if (!hasUsageApi) {
    return (
      <div className="rounded-xl border border-[var(--border)] bg-[var(--canvas)] p-4 text-[12.5px] text-[var(--muted-foreground)]">
        当前数据源未启用账号用量记录查询能力。
      </div>
    )
  }

  if (isInitialLoading) {
    if (!showSkeleton) {
      return <div className="min-h-[160px]" aria-busy="true" />
    }
    return (
      <div className="space-y-2.5" aria-hidden="true">
        {Array.from({ length: 4 }).map((_, idx) => (
          <div
            key={`usage-sk-${idx}`}
            className="h-16 rounded-xl console-skeleton"
          />
        ))}
      </div>
    )
  }

  if (usageQuery.isError && !usageQuery.data) {
    return (
      <div
        role="alert"
        className="flex flex-col items-start gap-3 rounded-xl border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] p-4 text-[12.5px]"
      >
        <div className="flex items-center gap-2 font-semibold text-[var(--status-abnormal)]">
          <AlertTriangle className="size-4 shrink-0" aria-hidden="true" />
          <span>用量记录读取失败</span>
        </div>
        <p className="text-[var(--muted-foreground)]">
          {resolveSafeMutationErrorMessage(
            usageQuery.error,
            '未能读取该账号的脱敏用量记录，请稍后重试。',
          )}
        </p>
        <Button
          variant="outline"
          size="sm"
          disabled={usageQuery.isFetching}
          onClick={() => void usageQuery.refetch()}
        >
          重试
        </Button>
      </div>
    )
  }

  const snapshot = usageQuery.data
  const items = snapshot?.items ?? []

  return (
    <div className="space-y-3" aria-label="账号渠道用量记录">
      <div className="flex items-center justify-between gap-2">
        <div className="text-[12px] text-[var(--muted-foreground)] num-tabular">
          已加载 {items.length} 条（共 {snapshot?.total ?? 0} 条脱敏渠道用量）
        </div>
        <Button
          variant="ghost"
          size="sm"
          disabled={usageQuery.isFetching}
          aria-label="刷新用量记录"
          onClick={() => void usageQuery.refetch()}
          className="h-7 px-2 text-[12px]"
        >
          <RefreshCw
            className={cn(
              'size-3.5',
              usageQuery.isFetching && 'animate-spin',
            )}
            aria-hidden="true"
          />
          <span>刷新</span>
        </Button>
      </div>

      {usageQuery.isError && snapshot && (
        <div
          role="alert"
          className="flex items-center justify-between gap-2 rounded-lg border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)] px-3 py-2 text-[12px]"
        >
          <span>用量记录刷新失败，当前显示上次结果。</span>
          <Button
            variant="outline"
            size="sm"
            onClick={() => void usageQuery.refetch()}
          >
            重试
          </Button>
        </div>
      )}

      {items.length === 0 ? (
        <div className="flex flex-col items-center justify-center gap-1.5 rounded-xl border border-[var(--border)] bg-[var(--canvas)] px-4 py-10 text-center">
          <Inbox
            className="size-7 text-[var(--subtle-foreground)]"
            aria-hidden="true"
          />
          <p className="text-[13px] font-medium text-[var(--foreground)]">
            暂无用量记录
          </p>
          <p className="text-[12px] text-[var(--muted-foreground)]">
            该账号尚无已记账的渠道生图或编辑用量流水。
          </p>
        </div>
      ) : (
        <ul className="divide-y divide-[var(--border)] rounded-xl border border-[var(--border)] bg-[var(--canvas)]">
          {items.map((entry) => (
            <li key={entry.id} className="space-y-1.5 px-3.5 py-2.5 text-[12px]">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="flex min-w-0 items-center gap-1.5">
                  <span className="font-medium text-[var(--foreground)]">
                    {entry.model || '未标模型'}
                  </span>
                  <span className="rounded bg-[var(--elevated)] px-1.5 py-0.5 text-[11px] text-[var(--muted-foreground)]">
                    {entry.action || 'call'}
                  </span>
                </div>
                <span
                  className={cn(
                    'inline-flex items-center rounded-md border px-1.5 py-0.5 text-[11px] font-medium',
                    resultToneClass(entry.result),
                  )}
                >
                  {entry.result || 'unknown'}
                </span>
              </div>

              <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                <span>时间：{formatUsageTimestamp(entry.ts)}</span>
                <span>扣减：{formatUsageCost(entry)}</span>
                {entry.elapsedMs !== null && entry.elapsedMs !== undefined && (
                  <span>耗时：{entry.elapsedMs} ms</span>
                )}
              </div>

              {(entry.traceId || entry.note) && (
                <div className="flex flex-wrap items-center gap-x-3 gap-y-0.5 text-[11px] text-[var(--subtle-foreground)]">
                  {entry.traceId && (
                    <span className="font-mono-tech break-all">
                      Trace: {entry.traceId}
                    </span>
                  )}
                  {entry.note && <span className="break-words">{entry.note}</span>}
                </div>
              )}
            </li>
          ))}
        </ul>
      )}
    </div>
  )
}
