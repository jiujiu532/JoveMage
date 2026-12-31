import { useMemo } from 'react'
import { useQuery } from '@tanstack/react-query'
import {
  AlertTriangle,
  ArrowUpRight,
  CheckCircle2,
  Clock,
  FlaskConical,
  KeyRound,
  Users,
} from 'lucide-react'
import type { ConsoleNavPath } from '@/components/layout/ConsoleShell'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import type {
  ImageTaskSummaryItem,
  MonitorCallRecord,
} from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import { formatChannelLabel } from '@/lib/formatters'
import { cn } from '@/lib/utils'
import {
  formatUtc8ShortTime,
  isRetainedAccountChannel,
} from './overviewFormat'
import type { OverviewPageProps } from './OverviewPage'

export const OVERVIEW_RECENT_OPS_QUERY_ROOT = 'overview-recent-ops'

interface RecentOpsItem {
  id: string
  kind: 'pending_verification' | 'failed' | 'limited'
  targetPath: '/logs/tasks' | '/monitor'
  title: string
  subtitle: string
  timeText: string
  sortMs: number
}

interface RecentOpsSnapshot {
  pendingTasks: ImageTaskSummaryItem[]
  pendingTotal: number
  abnormalCalls: Array<{
    item: MonitorCallRecord
    kind: 'failed' | 'limited'
  }>
  abnormalTotal: number
  hasError: boolean
}

export interface RecentOpsCardProps {
  onNavigate?: (to: ConsoleNavPath) => void
  onDrilldownAccounts: OverviewPageProps['onDrilldownAccounts']
}

const MAX_RECENT_ITEMS = 5

function parseTimestampMs(raw: string | number | null | undefined): number {
  if (typeof raw === 'number' && Number.isFinite(raw)) {
    return raw > 1e12 ? raw : raw * 1000
  }
  if (typeof raw === 'string' && raw.trim()) {
    const trimmed = raw.trim()
    const normalized = /^\d{4}-\d{2}-\d{2}\s+\d{2}:\d{2}:\d{2}/.test(trimmed)
      ? trimmed.replace(' ', 'T') + '+08:00'
      : trimmed
    const parsed = Date.parse(normalized)
    if (!Number.isNaN(parsed)) return parsed
  }
  return 0
}

function formatEpochShortTime(secOrMs: number): string {
  if (!Number.isFinite(secOrMs) || secOrMs <= 0) return '—'
  const ms = secOrMs > 1e12 ? secOrMs : secOrMs * 1000
  return formatUtc8ShortTime(new Date(ms).toISOString())
}

function classifyMonitorCall(
  item: MonitorCallRecord,
): 'failed' | 'limited' | null {
  if (item.status === 429) return 'limited'
  if (
    (typeof item.status === 'number' && item.status >= 400) ||
    Boolean(item.error?.trim())
  ) {
    return 'failed'
  }
  return null
}

function formatMonitorCallReason(
  item: MonitorCallRecord,
  kind: 'failed' | 'limited',
): string {
  const errText = item.error?.trim() ?? ''
  if (typeof item.status === 'number' && item.status >= 400) {
    return errText ? `HTTP ${item.status} · ${errText}` : `HTTP ${item.status}`
  }
  return errText || (kind === 'limited' ? '触发上游限流' : '调用执行失败')
}

function formatOptionalChannel(raw: string): string {
  const trimmed = raw.trim()
  if (!trimmed) return ''
  return isRetainedAccountChannel(trimmed)
    ? formatChannelLabel(trimmed)
    : trimmed
}

function shortTaskId(taskId: string): string {
  const trimmed = taskId.trim()
  if (trimmed.length <= 12) return trimmed || '—'
  return `${trimmed.slice(0, 8)}…`
}

/**
 * 底部右半 1:1 运维快捷卡：「近期异常与待核验」
 * - 独立只读查询待核验图片任务（索引表）与实时监控内存环形缓冲（零 `/api/logs` 数据库扫表），具备能力存在性防护，绝不阻塞主概览；
 * - 存在待处理项时展示最多 5 条（待核验优先），点击直达 `/logs/tasks` 或 `/monitor`；
 * - 0 异常且 0 待核验时展示清爽单行绿灯健康提示 + 3 个紧凑快捷业务入口。
 */
export function RecentOpsCard({
  onNavigate,
  onDrilldownAccounts,
}: RecentOpsCardProps) {
  const { dataSource } = useConsoleServices()
  const session = useAuthSession()

  const canQueryMonitor = typeof dataSource.getMonitorRealtime === 'function'
  const canQueryTasks = typeof dataSource.listImageTasks === 'function'
  const hasAnyCapability = canQueryMonitor || canQueryTasks

  const opsQuery = useQuery<RecentOpsSnapshot>({
    queryKey: [OVERVIEW_RECENT_OPS_QUERY_ROOT, session.sessionEpoch] as const,
    enabled: session.authenticated && hasAnyCapability,
    retry: false,
    staleTime: 30_000,
    queryFn: async ({ signal }) => {
      const [tasksRes, monitorRes] = await Promise.allSettled([
        canQueryTasks
          ? dataSource.listImageTasks!(
              { status: 'pending_verification', page: 1, pageSize: 20 },
              signal,
            )
          : Promise.resolve(null),
        canQueryMonitor
          ? dataSource.getMonitorRealtime!({ limit: 30 }, signal)
          : Promise.resolve(null),
      ])

      const tasksData = tasksRes.status === 'fulfilled' ? tasksRes.value : null
      const monitorData =
        monitorRes.status === 'fulfilled' ? monitorRes.value : null

      const allFailed =
        (canQueryTasks ? tasksRes.status === 'rejected' : true) &&
        (canQueryMonitor ? monitorRes.status === 'rejected' : true)

      const abnormalCalls: Array<{
        item: MonitorCallRecord
        kind: 'failed' | 'limited'
      }> = []
      const seenCallIds = new Set<string>()
      for (const call of monitorData?.recent ?? []) {
        if (!call.callId || seenCallIds.has(call.callId)) continue
        const kind = classifyMonitorCall(call)
        if (!kind) continue
        seenCallIds.add(call.callId)
        abnormalCalls.push({ item: call, kind })
      }

      const abnormalTotal = Math.max(
        abnormalCalls.length,
        (monitorData?.summary.failed ?? 0) +
          (monitorData?.summary.rateLimited ?? 0),
      )

      return {
        pendingTasks: tasksData?.items ?? [],
        pendingTotal: tasksData?.total ?? tasksData?.items.length ?? 0,
        abnormalCalls,
        abnormalTotal,
        hasError: allFailed,
      }
    },
  })

  const data = opsQuery.data

  const items = useMemo<RecentOpsItem[]>(() => {
    if (!data) return []

    const pendingItems: RecentOpsItem[] = data.pendingTasks.map((task) => {
      const channelName = formatOptionalChannel(task.channelId)
      const meta = [channelName, task.model || '未标模型']
        .filter(Boolean)
        .join(' · ')
      return {
        id: `task:${task.taskId}`,
        kind: 'pending_verification',
        targetPath: '/logs/tasks',
        title: `任务 ${shortTaskId(task.taskId)} 待核验`,
        subtitle: meta || '待人工确认扣费与出图状态',
        timeText: formatEpochShortTime(task.updatedAt || task.createdAt),
        sortMs: parseTimestampMs(task.updatedAt || task.createdAt),
      }
    })

    const callItems: RecentOpsItem[] = data.abnormalCalls
      .map(({ item, kind }): RecentOpsItem => {
        const channelName = formatOptionalChannel(item.channelId ?? '')
        const title =
          item.model.trim() ||
          item.endpoint.trim() ||
          (kind === 'limited' ? '上游限流调用' : '异常调用')
        const reason = formatMonitorCallReason(item, kind)
        const subtitle = [channelName, reason].filter(Boolean).join(' · ')
        const rawTime = item.completedAt || item.time || item.startedAt || ''
        return {
          id: `call:${item.callId}`,
          kind,
          targetPath: '/monitor',
          title,
          subtitle,
          timeText: formatUtc8ShortTime(rawTime),
          sortMs: parseTimestampMs(rawTime),
        }
      })
      .sort((a, b) => b.sortMs - a.sortMs)

    // 待核验任务优先置顶，剩余名额由实时窗口异常调用按时间倒序补齐，最多 5 条
    return [...pendingItems, ...callItems].slice(0, MAX_RECENT_ITEMS)
  }, [data])

  const pendingTotal = data?.pendingTotal ?? 0
  const abnormalLogTotal = data?.abnormalTotal ?? 0
  const hasAttentionItems = items.length > 0

  const handleNavigateTarget = (path: ConsoleNavPath) => {
    if (onNavigate) {
      onNavigate(path)
      return
    }
    if (path === '/accounts') {
      onDrilldownAccounts({})
    }
  }

  const headerActionPath: '/logs/tasks' | '/monitor' | '/logs' =
    pendingTotal > 0
      ? '/logs/tasks'
      : abnormalLogTotal > 0
        ? '/monitor'
        : '/logs'
  const headerActionLabel =
    pendingTotal > 0
      ? '查看任务'
      : abnormalLogTotal > 0
        ? '查看监控'
        : '查看日志'

  const summaryBits: string[] = []
  if (pendingTotal > 0) summaryBits.push(`待核验 ${pendingTotal}`)
  if (abnormalLogTotal > 0) summaryBits.push(`异常 ${abnormalLogTotal}`)

  return (
    <Card
      data-slot="overview-recent-ops-card"
      className="flex min-w-0 flex-col overflow-hidden"
    >
      <div className="flex min-h-[46px] shrink-0 items-center justify-between gap-2 border-b border-[var(--border)]/70 px-3.5 py-2">
        <div className="flex min-w-0 items-baseline gap-2">
          <h2 className="text-section-title shrink-0 text-[var(--foreground)]">
            近期异常与待核验
          </h2>
          {summaryBits.length > 0 && (
            <span className="truncate text-[11.5px] text-[var(--muted-foreground)] tabular-nums">
              {summaryBits.join(' · ')}
            </span>
          )}
        </div>

        <button
          type="button"
          disabled={!onNavigate}
          onClick={() => handleNavigateTarget(headerActionPath)}
          className="inline-flex shrink-0 cursor-pointer items-center gap-0.5 rounded-md px-1.5 py-1 text-[12px] font-medium text-[var(--primary-text)] transition-colors hover:bg-[var(--hover)] disabled:cursor-default disabled:opacity-50"
        >
          <span>{headerActionLabel}</span>
          <ArrowUpRight
            className="size-3.5"
            strokeWidth={1.75}
            aria-hidden="true"
          />
        </button>
      </div>

      {hasAttentionItems ? (
        <ul
          aria-label="近期异常与待核验列表"
          className="console-scroll max-h-[280px] flex-1 divide-y divide-[var(--border)]/60 overflow-y-auto"
        >
          {items.map((entry) => {
            const badgeVariant =
              entry.kind === 'pending_verification'
                ? 'limited'
                : entry.kind === 'limited'
                  ? 'limited'
                  : 'abnormal'
            const badgeLabel =
              entry.kind === 'pending_verification'
                ? '待核验'
                : entry.kind === 'limited'
                  ? '限流'
                  : '失败'
            return (
              <li key={entry.id}>
                <button
                  type="button"
                  disabled={!onNavigate}
                  onClick={() => handleNavigateTarget(entry.targetPath)}
                  className="flex w-full cursor-pointer items-center justify-between gap-2.5 px-3.5 py-2.5 text-left transition-colors hover:bg-[var(--hover)] focus-visible:ring-2 focus-visible:ring-[var(--focus-ring)] focus-visible:outline-none focus-visible:ring-inset disabled:cursor-default disabled:opacity-60"
                >
                  <div className="min-w-0 flex-1">
                    <div className="flex min-w-0 items-center gap-2">
                      <Badge
                        variant={badgeVariant}
                        className="h-[19px] shrink-0 px-1.5 text-[10.5px]"
                      >
                        {badgeLabel}
                      </Badge>
                      <span
                        className="truncate font-mono-tech text-[12px] font-medium text-[var(--foreground)]"
                        title={entry.title}
                      >
                        {entry.title}
                      </span>
                    </div>
                    <p
                      className="mt-0.5 truncate text-[11.5px] text-[var(--muted-foreground)]"
                      title={entry.subtitle}
                    >
                      {entry.subtitle}
                    </p>
                  </div>

                  <div className="flex shrink-0 items-center gap-1.5 text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                    <Clock
                      className="size-3 shrink-0 opacity-70"
                      strokeWidth={1.75}
                      aria-hidden="true"
                    />
                    <span>{entry.timeText}</span>
                    <ArrowUpRight
                      className="size-3.5 shrink-0 text-[var(--subtle-foreground)]"
                      strokeWidth={1.75}
                      aria-hidden="true"
                    />
                  </div>
                </button>
              </li>
            )
          })}
        </ul>
      ) : (
        <div className="flex flex-1 flex-col justify-between gap-3 px-3.5 py-4">
          <div
            data-slot="recent-ops-healthy"
            className="flex flex-1 items-center justify-center py-2"
          >
            {opsQuery.isPending && hasAnyCapability ? (
              <span className="text-[12px] text-[var(--muted-foreground)]">
                正在检查近期异常与待核验状态…
              </span>
            ) : data?.hasError ? (
              <div className="inline-flex items-center gap-2 rounded-full border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/45 px-3 py-1.5 text-[12px] text-[var(--foreground)]">
                <AlertTriangle
                  className="size-3.5 shrink-0 text-[var(--status-limited)]"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
                <span>异常摘要暂未获取，可直接进入日志或快捷入口查看</span>
              </div>
            ) : pendingTotal > 0 || abnormalLogTotal > 0 ? (
              <div className="inline-flex items-center gap-2 rounded-full border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/45 px-3.5 py-1.5 text-[12.5px] font-medium text-[var(--foreground)]">
                <AlertTriangle
                  className="size-4 shrink-0 text-[var(--status-limited)]"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
                <span>
                  监控窗口含 {pendingTotal + abnormalLogTotal} 条异常或待核验记录，可点击右上角查看详情
                </span>
              </div>
            ) : (
              <div className="inline-flex items-center gap-2 rounded-full border border-[var(--status-normal-border)] bg-[var(--status-normal-bg)]/45 px-3.5 py-1.5 text-[12.5px] font-medium text-[var(--foreground)]">
                <CheckCircle2
                  className="size-4 shrink-0 text-[var(--status-normal-bar)]"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
                <span>运行健康，当前无待核验任务与近期异常调用</span>
              </div>
            )}
          </div>

          {/* 底部 3 个紧凑快捷业务入口 */}
          <div
            aria-label="快捷业务入口"
            className="grid grid-cols-3 gap-2 border-t border-[var(--border)]/70 pt-3"
          >
            <Button
              type="button"
              variant="secondary"
              size="sm"
              disabled={!onNavigate}
              onClick={() => handleNavigateTarget('/debug')}
              className={cn(
                'h-8 justify-center gap-1.5 rounded-lg px-2.5 text-[12px]',
              )}
            >
              <FlaskConical
                className="size-3.5 shrink-0 text-[var(--primary)]"
                strokeWidth={1.75}
                aria-hidden="true"
              />
              <span className="truncate">单图检测</span>
            </Button>

            <Button
              type="button"
              variant="secondary"
              size="sm"
              disabled={!onNavigate}
              onClick={() => handleNavigateTarget('/keys')}
              className="h-8 justify-center gap-1.5 rounded-lg px-2.5 text-[12px]"
            >
              <KeyRound
                className="size-3.5 shrink-0 text-[var(--status-info-bar)]"
                strokeWidth={1.75}
                aria-hidden="true"
              />
              <span className="truncate">API 密钥</span>
            </Button>

            <Button
              type="button"
              variant="secondary"
              size="sm"
              onClick={() => handleNavigateTarget('/accounts')}
              className="h-8 justify-center gap-1.5 rounded-lg px-2.5 text-[12px]"
            >
              <Users
                className="size-3.5 shrink-0 text-[var(--status-normal-bar)]"
                strokeWidth={1.75}
                aria-hidden="true"
              />
              <span className="truncate">账号管理</span>
            </Button>
          </div>
        </div>
      )}
    </Card>
  )
}
