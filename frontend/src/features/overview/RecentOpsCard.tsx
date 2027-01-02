import { useEffect, useMemo, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import {
  AlertTriangle,
  ArrowUpRight,
  CheckCircle2,
  ChevronRight,
  FlaskConical,
  KeyRound,
  Users,
} from 'lucide-react'
import type { ConsoleNavPath } from '@/components/layout/ConsoleShell'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import {
  SegmentedControl,
  type SegmentedOption,
} from '@/components/ui/segmented-control'
import type {
  ImageTaskSummaryItem,
  MonitorCallRecord,
} from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import {
  canTriggerConsoleHandoff,
  publishConsoleHandoff,
  saveConsoleReturnSnapshot,
} from '@/lib/consoleHandoff'
import { formatChannelLabel } from '@/lib/formatters'
import { cn } from '@/lib/utils'
import { getChannelColor } from './channelColors'
import {
  formatDurationMs,
  formatUtc8ShortTime,
  isRetainedAccountChannel,
} from './overviewFormat'
import type { OverviewPageProps } from './OverviewPage'

export const OVERVIEW_RECENT_OPS_QUERY_ROOT = 'overview-recent-ops'

type RecentOpsFilter = 'all' | 'pending' | 'abnormal'

interface RecentOpsItem {
  id: string
  kind: 'pending_verification' | 'failed' | 'limited'
  targetPath: '/debug' | '/logs'
  callId?: string
  taskId?: string
  title: string
  identifierText: string
  identifierFull: string
  reasonHint: string
  channelLineLabel: string
  channelColor: string
  modelLabel: string
  timeText: string
  durationText: string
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
  /** 当卡片近期异常与待核验数据完成首轮就绪（含无能力或出错收敛）时通知概览页触发返回上下文 DOM 恢复 */
  onSettled?: () => void
}

const MAX_RECENT_ITEMS = 20

const LINE_LABEL_MAP: Record<string, string> = {
  web: 'Web',
  codex: 'Codex',
}

const RECOVERY_REASON_LABEL_MAP: Record<string, string> = {
  manual_required: '需人工确认',
  upstream_timeout: '上游超时',
  upstream_disconnect: '上游断连',
  poll_uncertain: '状态未明',
  verification_pending: '结果待确认',
}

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

function formatOperationLabel(operation: string | undefined): string {
  const op = (operation ?? '').trim().toLowerCase()
  if (op === 'edit') return '图片编辑'
  if (op === 'generate') return '文生图'
  return '图片任务'
}

function formatMonitorCallTitle(
  item: MonitorCallRecord,
  kind: 'failed' | 'limited',
): string {
  const errText = item.error?.trim() ?? ''
  if (typeof item.status === 'number' && item.status >= 400) {
    if (item.status === 429) {
      return errText ? `HTTP 429 · ${errText}` : 'HTTP 429 · 上游触发限流'
    }
    return errText ? `HTTP ${item.status} · ${errText}` : `HTTP ${item.status} · 请求失败`
  }
  return errText || (kind === 'limited' ? '上游触发限流' : '调用执行失败')
}

function formatChannelAndLine(
  rawChannel: string | undefined,
  rawLine: string | undefined,
): string {
  const ch = (rawChannel ?? '').trim()
  const channelLabel = !ch
    ? '未标渠道'
    : isRetainedAccountChannel(ch)
      ? formatChannelLabel(ch)
      : ch
  const lineKey = (rawLine ?? '').trim().toLowerCase()
  const lineSuffix = ch.toLowerCase() === 'chatgpt' ? LINE_LABEL_MAP[lineKey] : ''
  return lineSuffix ? `${channelLabel} · ${lineSuffix}` : channelLabel
}

function formatRecoveryHint(code: string | undefined): string {
  const key = (code ?? '').trim().toLowerCase()
  if (!key) return ''
  return RECOVERY_REASON_LABEL_MAP[key] ?? ''
}

function shortIdentifier(raw: string): string {
  const trimmed = raw.trim()
  if (trimmed.length <= 24) return trimmed || '—'
  return `${trimmed.slice(0, 20)}…`
}

/**
 * 底部右半 1:1 运维快捷卡：「近期异常与待核验」
 * - 固定窗口高度（与左卡「渠道状态」同高并对齐 46px 卡头与 32px 列头基线），内部列表独立滚动；
 * - 存在待处理项时展示最多 20 条（待核验优先，支持按全部/待核验/异常筛选），点击直达 `/logs/tasks` 或 `/monitor`；
 * - 0 异常且 0 待核验时展示清爽健康提示 + 3 个紧凑快捷业务入口。
 */
export function RecentOpsCard({
  onNavigate,
  onDrilldownAccounts,
  onSettled,
}: RecentOpsCardProps) {
  const { dataSource } = useConsoleServices()
  const session = useAuthSession()
  const [filter, setFilter] = useState<RecentOpsFilter>('all')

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

  useEffect(() => {
    if (!session.authenticated) return
    if (!hasAnyCapability || !opsQuery.isPending) {
      onSettled?.()
    }
  }, [session.authenticated, hasAnyCapability, opsQuery.isPending, onSettled])

  const { pendingItems, callItems } = useMemo(() => {
    if (!data) {
      return { pendingItems: [] as RecentOpsItem[], callItems: [] as RecentOpsItem[] }
    }

    const pending: RecentOpsItem[] = data.pendingTasks.map((task) => {
      const opLabel = formatOperationLabel(task.operation)
      const caller = task.callerLabel?.trim() ?? ''
      const title = caller ? `${opLabel} · ${caller}` : `${opLabel}结果待确认`
      const duration =
        typeof task.elapsedMs === 'number' && task.elapsedMs > 0
          ? formatDurationMs(task.elapsedMs)
          : ''
      return {
        id: `task:${task.taskId}`,
        kind: 'pending_verification',
        targetPath: '/debug',
        taskId: task.taskId,
        title,
        identifierText: shortIdentifier(task.taskId),
        identifierFull: task.taskId,
        reasonHint: formatRecoveryHint(task.recoveryReasonCode),
        channelLineLabel: formatChannelAndLine(task.channelId, task.lineId),
        channelColor: getChannelColor(task.channelId),
        modelLabel: task.model.trim() || '未标模型',
        timeText: formatEpochShortTime(task.updatedAt || task.createdAt),
        durationText: duration === '—' ? '' : duration,
        sortMs: parseTimestampMs(task.updatedAt || task.createdAt),
      }
    })

    const abnormal: RecentOpsItem[] = data.abnormalCalls
      .map(({ item, kind }): RecentOpsItem => {
        const rawTime = item.completedAt || item.time || item.startedAt || ''
        const rawId = item.traceId?.trim() || item.callId
        const ms = item.durationMs ?? item.elapsedMs
        const duration =
          typeof ms === 'number' && ms > 0 ? formatDurationMs(ms) : ''
        return {
          id: `call:${item.callId}`,
          kind,
          targetPath: '/logs',
          callId: item.callId,
          title: formatMonitorCallTitle(item, kind),
          identifierText: shortIdentifier(rawId),
          identifierFull: rawId,
          reasonHint: item.operation ? formatOperationLabel(item.operation) : '',
          channelLineLabel: formatChannelAndLine(item.channelId, item.lineId),
          channelColor: getChannelColor(item.channelId ?? ''),
          modelLabel: item.model.trim() || item.endpoint.trim() || '未标模型',
          timeText: formatUtc8ShortTime(rawTime),
          durationText: duration === '—' ? '' : duration,
          sortMs: parseTimestampMs(rawTime),
        }
      })
      .sort((a, b) => b.sortMs - a.sortMs)

    return { pendingItems: pending, callItems: abnormal }
  }, [data])

  const items = useMemo<RecentOpsItem[]>(() => {
    if (filter === 'pending') {
      return pendingItems.slice(0, MAX_RECENT_ITEMS)
    }
    if (filter === 'abnormal') {
      return callItems.slice(0, MAX_RECENT_ITEMS)
    }
    // 全部视图：待核验优先置顶，其余由实时窗口异常调用按时间倒序补齐
    return [...pendingItems, ...callItems].slice(0, MAX_RECENT_ITEMS)
  }, [filter, pendingItems, callItems])

  const pendingTotal = data?.pendingTotal ?? 0
  const abnormalLogTotal = data?.abnormalTotal ?? 0
  const hasAttentionItems = items.length > 0

  const filterOptions = useMemo<readonly SegmentedOption<RecentOpsFilter>[]>(
    () => [
      { value: 'all', label: '全部' },
      {
        value: 'pending',
        label: '待核验',
        count: pendingTotal,
        countTone: pendingTotal > 0 ? 'warning' : 'neutral',
      },
      {
        value: 'abnormal',
        label: '异常',
        count: abnormalLogTotal,
        countTone: abnormalLogTotal > 0 ? 'danger' : 'neutral',
      },
    ],
    [pendingTotal, abnormalLogTotal],
  )

  const handleNavigateTarget = (path: ConsoleNavPath) => {
    if (onNavigate) {
      onNavigate(path)
      return
    }
    if (path === '/accounts') {
      onDrilldownAccounts({})
    }
  }

  const handleOpenOpsItem = (entry: RecentOpsItem) => {
    if (!onNavigate) return
    const canvas = document.querySelector<HTMLElement>('[data-slot="app-canvas"]')
    saveConsoleReturnSnapshot(
      '/',
      {
        scrollTop: canvas?.scrollTop ?? 0,
        scrollContainerSelector: '[data-slot="app-canvas"]',
        focusTargetId: `recent-ops-item:${entry.id}`,
      },
      { sessionEpoch: session.sessionEpoch },
    )

    if (entry.kind === 'pending_verification' && entry.taskId) {
      if (canTriggerConsoleHandoff('J02')) {
        publishConsoleHandoff(
          { flowId: 'J02', taskId: entry.taskId },
          { sessionEpoch: session.sessionEpoch },
        )
      }
      handleNavigateTarget('/debug')
      return
    }

    if (canTriggerConsoleHandoff('J01') && (entry.callId || entry.taskId)) {
      publishConsoleHandoff(
        entry.callId
          ? { flowId: 'J01', callId: entry.callId, allowBoundedRecheck: true }
          : { flowId: 'J01', legacyTaskId: entry.taskId },
        { sessionEpoch: session.sessionEpoch },
      )
    }
    handleNavigateTarget('/logs')
  }

  const headerActionPath: '/debug' | '/logs' =
    filter === 'pending' || (filter === 'all' && pendingTotal > 0)
      ? '/debug'
      : '/logs'
  const headerActionLabel =
    headerActionPath === '/debug' ? '查看待核验' : '查看调用日志'

  return (
    <Card
      data-slot="overview-recent-ops-card"
      className="flex h-[320px] min-w-0 flex-col overflow-hidden"
    >
      {/* 卡头与左卡「渠道状态」保持同高与同节奏，始终常显 [全部 | 待核验 | 异常] 分段筛选 */}
      <div className="flex min-h-[46px] shrink-0 flex-wrap items-center justify-between gap-2 border-b border-[var(--border)]/70 px-3.5 py-2">
        <div className="flex min-w-0 items-center gap-2">
          <h2 className="text-section-title shrink-0 text-[var(--foreground)]">
            近期异常与待核验
          </h2>
        </div>

        <div className="flex w-full items-center justify-between gap-2 sm:ml-auto sm:w-auto sm:justify-end">
          <SegmentedControl
            value={filter}
            onValueChange={setFilter}
            options={filterOptions}
            ariaLabel="异常与待核验筛选"
            size="xs"
          />
          <button
            type="button"
            disabled={!onNavigate}
            onClick={() => handleNavigateTarget(headerActionPath)}
            className="inline-flex h-[28px] shrink-0 cursor-pointer items-center gap-1 rounded-lg border border-[var(--border)] bg-[var(--background)]/65 px-2.5 text-[12px] font-medium text-[var(--foreground)] transition-colors hover:border-[var(--border-strong)] hover:bg-[var(--elevated)] hover:text-[var(--primary-text)] focus-visible:ring-2 focus-visible:ring-[var(--focus-ring)] focus-visible:outline-none disabled:cursor-default disabled:opacity-50"
          >
            <span>{headerActionLabel}</span>
            <ArrowUpRight
              className="size-3.5 opacity-75"
              strokeWidth={1.75}
              aria-hidden="true"
            />
          </button>
        </div>
      </div>

      {hasAttentionItems ? (
        <div className="console-scroll min-h-0 flex-1 overflow-y-auto scroll-pt-[32px]">
          {/* 32px 吸顶列头带：与左卡「渠道状态」表头基线严格齐平 */}
          <div
            aria-hidden="true"
            className="sticky top-0 z-10 flex h-[32px] items-center gap-3 border-b border-[var(--border)] bg-[var(--card)] px-3.5 text-[12px] font-medium text-[var(--muted-foreground)]"
          >
            <span className="min-w-0 flex-1">事项与标识</span>
            <span className="hidden w-[148px] shrink-0 sm:block">渠道与模型</span>
            <span className="w-[88px] shrink-0 pr-5 text-right">时间</span>
          </div>

          <ul
            aria-label="近期异常与待核验列表"
            className="divide-y divide-[var(--border)]/60"
          >
            {items.map((entry) => {
              const isAbnormal = entry.kind === 'failed'
              const badgeVariant = isAbnormal ? 'abnormal' : 'limited'
              const badgeLabel =
                entry.kind === 'pending_verification'
                  ? '待核验'
                  : entry.kind === 'limited'
                    ? '限流'
                    : '失败'
              const accentBarClass = isAbnormal
                ? 'before:bg-[var(--status-abnormal-bar)]'
                : 'before:bg-[var(--status-limited-bar)]'
              return (
                <li key={entry.id}>
                  <button
                    type="button"
                    disabled={!onNavigate}
                    data-return-focus-id={`recent-ops-item:${entry.id}`}
                    onClick={() => handleOpenOpsItem(entry)}
                    className={cn(
                      'group relative flex w-full cursor-pointer items-center gap-3 px-3.5 py-2 text-left transition-colors hover:bg-[var(--hover)] focus-visible:ring-2 focus-visible:ring-[var(--focus-ring)] focus-visible:outline-none focus-visible:ring-inset disabled:cursor-default disabled:opacity-60',
                      'before:absolute before:inset-y-1.5 before:left-0 before:w-[2.5px] before:rounded-r-full before:opacity-0 before:transition-opacity group-hover:before:opacity-100',
                      accentBarClass,
                    )}
                  >
                    {/* 第 1 栏：状态 + 业务事件标题（无衬线）+ 标识与原因 */}
                    <div className="min-w-0 flex-1">
                      <div className="flex min-w-0 items-center gap-2">
                        <Badge
                          variant={badgeVariant}
                          className="h-[20px] shrink-0 px-1.5 text-[11px]"
                        >
                          {badgeLabel}
                        </Badge>
                        <span
                          className="truncate text-[12.5px] font-medium text-[var(--foreground)]"
                          title={entry.title}
                        >
                          {entry.title}
                        </span>
                      </div>
                      <div className="mt-0.5 flex min-w-0 items-center gap-1.5 text-[11.5px] text-[var(--muted-foreground)]">
                        <span
                          className="truncate font-mono-tech text-[11.5px]"
                          title={entry.identifierFull}
                        >
                          {entry.identifierText}
                        </span>
                        {entry.reasonHint && (
                          <span className="hidden shrink-0 items-center gap-1.5 sm:inline-flex">
                            <span className="opacity-50" aria-hidden="true">
                              ·
                            </span>
                            <span>{entry.reasonHint}</span>
                          </span>
                        )}
                        {/* 窄屏折叠渠道与模型至次行，确保 390px 零横向溢出 */}
                        <span className="inline-flex min-w-0 items-center gap-1 sm:hidden">
                          <span
                            className="shrink-0 opacity-50"
                            aria-hidden="true"
                          >
                            ·
                          </span>
                          <span
                            className="size-1.5 shrink-0 rounded-full"
                            style={{ backgroundColor: entry.channelColor }}
                            aria-hidden="true"
                          />
                          <span className="truncate font-mono-tech">
                            {entry.modelLabel}
                          </span>
                        </span>
                      </div>
                    </div>

                    {/* 第 2 栏：渠道色点 + 线路与模型（呼应左卡「渠道状态」） */}
                    <div className="hidden w-[148px] shrink-0 flex-col gap-0.5 sm:flex">
                      <div className="flex min-w-0 items-center gap-1.5 text-[12px] font-medium text-[var(--foreground)]">
                        <span
                          className="size-1.5 shrink-0 rounded-full"
                          style={{ backgroundColor: entry.channelColor }}
                          aria-hidden="true"
                        />
                        <span
                          className="truncate"
                          title={entry.channelLineLabel}
                        >
                          {entry.channelLineLabel}
                        </span>
                      </div>
                      <span
                        className="truncate pl-3 font-mono-tech text-[11px] text-[var(--muted-foreground)]"
                        title={entry.modelLabel}
                      >
                        {entry.modelLabel}
                      </span>
                    </div>

                    {/* 第 3 栏：右对齐时间/耗时 + 悬停微滑箭头 */}
                    <div className="flex w-[88px] shrink-0 items-center justify-end gap-1.5">
                      <div className="min-w-0 text-right num-tabular">
                        <div className="text-[12px] font-medium text-[var(--foreground)]/90">
                          {entry.timeText}
                        </div>
                        {entry.durationText && (
                          <div className="mt-0.5 text-[11px] text-[var(--muted-foreground)]">
                            {entry.durationText}
                          </div>
                        )}
                      </div>
                      <ChevronRight
                        className="size-3.5 shrink-0 text-[var(--subtle-foreground)] opacity-50 transition-all duration-150 group-hover:translate-x-0.5 group-hover:text-[var(--primary-text)] group-hover:opacity-100"
                        strokeWidth={1.75}
                        aria-hidden="true"
                      />
                    </div>
                  </button>
                </li>
              )
            })}
          </ul>
        </div>
      ) : (
        <div className="console-scroll flex min-h-0 flex-1 flex-col justify-between gap-3 overflow-y-auto px-3.5 py-4">
          <div
            data-slot="recent-ops-healthy"
            className="flex flex-1 flex-col items-center justify-center gap-2 py-2 text-center"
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
            ) : filter === 'pending' && pendingTotal === 0 ? (
              <>
                <span className="flex size-9 items-center justify-center rounded-full bg-[var(--status-normal-bg)] text-[var(--status-normal)]">
                  <CheckCircle2
                    className="size-4.5"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                </span>
                <p className="text-[13px] font-medium text-[var(--foreground)]">
                  当前无待核验任务
                </p>
                <p className="text-[11.5px] text-[var(--muted-foreground)]">
                  所有图片任务均已终态完成，无挂起待人工确认项
                </p>
              </>
            ) : filter === 'abnormal' && abnormalLogTotal === 0 ? (
              <>
                <span className="flex size-9 items-center justify-center rounded-full bg-[var(--status-normal-bg)] text-[var(--status-normal)]">
                  <CheckCircle2
                    className="size-4.5"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                </span>
                <p className="text-[13px] font-medium text-[var(--foreground)]">
                  当前实时监控窗口无异常调用
                </p>
                <p className="text-[11.5px] text-[var(--muted-foreground)]">
                  近期未观测到 HTTP 429 限流或 ≥400 失败请求
                </p>
              </>
            ) : (filter === 'all' && (pendingTotal > 0 || abnormalLogTotal > 0)) ||
              (filter === 'pending' && pendingTotal > 0) ||
              (filter === 'abnormal' && abnormalLogTotal > 0) ? (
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
              <>
                <span className="flex size-9 items-center justify-center rounded-full bg-[var(--status-normal-bg)] text-[var(--status-normal)]">
                  <CheckCircle2
                    className="size-4.5"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                </span>
                <p className="text-[13px] font-medium text-[var(--foreground)]">
                  运行健康，当前无待核验任务与近期异常调用
                </p>
                <p className="text-[11.5px] text-[var(--muted-foreground)]">
                  任务核验队列与实时监控窗口均正常，可从下方快速进入常用运维入口
                </p>
              </>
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
              className="h-8 justify-center gap-1.5 rounded-lg px-2.5 text-[12px]"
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
