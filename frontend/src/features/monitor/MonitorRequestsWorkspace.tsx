import { Fragment, useMemo, useRef, useState } from 'react'
import { ChevronRight, ExternalLink } from 'lucide-react'
import { ClearFiltersButton } from '@/components/console/ClearFiltersButton'
import { EmptyState } from '@/components/console/EmptyState'
import { ExpandableSearchInput } from '@/components/console/ExpandableSearchInput'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import {
  SegmentedControl,
  type SegmentedOption,
} from '@/components/ui/segmented-control'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import type {
  MonitorCallRecord,
  MonitorRealtimeSnapshot,
  MonitorStageEvent,
} from '@/contracts/console'
import { cn } from '@/lib/utils'
import {
  CANONICAL_MONITOR_LINES,
  DEFAULT_SLOW_THRESHOLD_MS,
  formatDurationMs,
  formatInt,
  formatMonitorTime,
  formatRecordLineLabel,
  formatStageLabel,
  getStageStatusBadgeMeta,
  isRecordException,
  isRecordSlow,
  matchesEventStatusFilter,
  matchesLineFilter,
  matchesMonitorSearch,
  matchesRecordStatusFilter,
  resolveRecordStageLabel,
  shortCallId,
  VERY_SLOW_THRESHOLD_MS,
  type MonitorLineFilterValue,
  type MonitorQuickStatusFilterValue,
  type MonitorWorkspaceMode,
} from './monitorFormat'

export interface MonitorRequestsWorkspaceProps {
  /** 抽屉打开时由父组件传入冻结快照，确保列表顺序与滚动位置不跳行 */
  snapshot: MonitorRealtimeSnapshot
  isMobile: boolean
  isListFrozen: boolean
  mode: MonitorWorkspaceMode
  onModeChange: (next: MonitorWorkspaceMode) => void
  lineFilter: MonitorLineFilterValue
  onLineFilterChange: (next: MonitorLineFilterValue) => void
  statusFilter: MonitorQuickStatusFilterValue
  onStatusFilterChange: (next: MonitorQuickStatusFilterValue) => void
  searchKeyword: string
  onSearchKeywordChange: (next: string) => void
  onResetFilters: () => void
  onOpenDetail: (
    callId: string,
    triggerEl: HTMLElement | null,
    orderedIds: readonly string[],
  ) => void
  /** J03：已结束请求直达调用日志查看完整记录 */
  onViewFullCallRecord?: (callId: string) => void
}

const ACTIVE_PREVIEW_LIMIT = 8
const RECENT_PREVIEW_LIMIT = 50

const LINE_FILTER_OPTIONS: ReadonlyArray<{
  value: MonitorLineFilterValue
  label: string
}> = [
  { value: 'all', label: '全部线路' },
  ...CANONICAL_MONITOR_LINES.map((line) => ({
    value: line.key as MonitorLineFilterValue,
    label: line.label,
  })),
  { value: 'unassigned', label: '未分线' },
]

function parseComparableTimestamp(raw?: string): number | null {
  if (!raw) return null
  const trimmed = raw.trim()
  if (!trimmed) return null
  // 优先匹配后端常见的无时区 YYYY-MM-DD HH:mm:ss(.SSS)（固定按 UTC+8 解析，避免不同本地时区偏差）
  if (/^\d{4}-\d{2}-\d{2}\s+\d{2}:\d{2}:\d{2}(?:\.\d+)?$/.test(trimmed)) {
    const normalized = trimmed.replace(/\s+/, 'T')
    const withTz = Date.parse(`${normalized}+08:00`)
    if (!Number.isNaN(withTz)) return withTz
  }
  const direct = Date.parse(trimmed)
  return Number.isNaN(direct) ? null : direct
}

function renderRecordStatusCell(
  item: MonitorCallRecord,
  slowThresholdMs: number,
) {
  const slow = isRecordSlow(item, slowThresholdMs)
  const verySlow =
    !item.active &&
    typeof item.durationMs === 'number' &&
    item.durationMs >= VERY_SLOW_THRESHOLD_MS

  if (item.active) {
    return (
      <span className="inline-flex items-center gap-1.5 text-[12px] text-[var(--status-info)]">
        <span
          className="size-1.5 shrink-0 rounded-full bg-[var(--status-info-bar)]"
          aria-hidden="true"
        />
        <span>执行中</span>
        {slow && (
          <Badge variant="limited" className="h-[18px] px-1.5 text-[10.5px]">
            慢
          </Badge>
        )}
      </span>
    )
  }

  const status = item.status
  if (typeof status === 'number' && status >= 200 && status < 300) {
    return (
      <span
        className="inline-flex items-center gap-1.5 text-[12px] text-[var(--status-normal)]"
        title={`HTTP ${status}`}
      >
        <span
          className="size-1.5 shrink-0 rounded-full bg-[var(--status-normal-bar)]"
          aria-hidden="true"
        />
        <span>成功</span>
        {slow && (
          <Badge
            variant={verySlow ? 'abnormal' : 'limited'}
            className="h-[18px] px-1.5 text-[10.5px]"
          >
            {verySlow ? '极慢' : '慢'}
          </Badge>
        )}
      </span>
    )
  }

  if (status === 429) {
    return (
      <span className="inline-flex items-center gap-1.5 text-[12px] font-medium text-[var(--status-limited)]">
        <span
          className="size-1.5 shrink-0 rounded-full bg-[var(--status-limited-bar)]"
          aria-hidden="true"
        />
        <span>429 限流</span>
      </span>
    )
  }

  if (typeof status === 'number' && status >= 400) {
    const label =
      item.reasonCode === 'timeout' ? `超时 ${status}` : `失败 ${status}`
    return (
      <span className="inline-flex items-center gap-1.5 text-[12px] font-medium text-[var(--status-abnormal)]">
        <span
          className="size-1.5 shrink-0 rounded-full bg-[var(--status-abnormal-bar)]"
          aria-hidden="true"
        />
        <span>{label}</span>
      </span>
    )
  }

  return (
    <span className="inline-flex items-center gap-1.5 text-[12px] text-[var(--muted-foreground)]">
      <span
        className="size-1.5 shrink-0 rounded-full bg-[var(--status-disabled-bar)]"
        aria-hidden="true"
      />
      <span>未知</span>
    </span>
  )
}

/**
 * 第三层：实时请求与追踪工作区
 * - 卡头左：.dk-seg 三模式切换（实时请求 | 异常请求 | 阶段事件）；
 * - 卡头右：ExpandableSearchInput + 线路下拉 + 状态下拉（含独立慢请求筛选）+ 动态 ClearFiltersButton；
 * - 实时请求按在途与最近完成双段呈现并各自限量防饥饿；
 * - 线路列严格依据权威 `lineId` 显示真实线路或「未分线」，绝不按模型名猜测；
 * - 桌面表格 + 手机 <=640px 卡片流；底栏基于 `detail_scope` 如实披露截断与局部筛选范围。
 */
export function MonitorRequestsWorkspace({
  snapshot,
  isMobile,
  isListFrozen,
  mode,
  onModeChange,
  lineFilter,
  onLineFilterChange,
  statusFilter,
  onStatusFilterChange,
  searchKeyword,
  onSearchKeywordChange,
  onResetFilters,
  onOpenDetail,
  onViewFullCallRecord,
}: MonitorRequestsWorkspaceProps) {
  const searchInputRef = useRef<HTMLInputElement | null>(null)
  const [expandAllActive, setExpandAllActive] = useState(false)
  const [expandAllRecent, setExpandAllRecent] = useState(false)

  const slowThresholdMs =
    snapshot.capabilities.slowThresholdMs > 0
      ? snapshot.capabilities.slowThresholdMs
      : DEFAULT_SLOW_THRESHOLD_MS
  const slowThresholdSec = Math.round(slowThresholdMs / 1_000)

  const statusFilterOptions = useMemo<
    ReadonlyArray<{ value: MonitorQuickStatusFilterValue; label: string }>
  >(
    () => [
      { value: 'all', label: '全部状态' },
      { value: 'active', label: '执行中' },
      { value: 'success', label: '成功' },
      { value: 'rate_limited', label: '限流 (429)' },
      { value: 'failed', label: '失败' },
      { value: 'slow', label: `慢请求 ≥${slowThresholdSec}s` },
    ],
    [slowThresholdSec],
  )

  const trimmedSearch = searchKeyword.trim()
  const hasLocalFilters =
    lineFilter !== 'all' ||
    statusFilter !== 'all' ||
    trimmedSearch.length > 0

  // 合并慢请求池的额外记录（如旧服务中 slow 有但 recent 已滚出），去重保留最新
  const realtimeData = useMemo(() => {
    const activeRows = snapshot.active
      .map((item) => ({ ...item, active: true }))
      .filter(
        (item) =>
          matchesLineFilter(item, lineFilter) &&
          matchesRecordStatusFilter(item, statusFilter, slowThresholdMs) &&
          matchesMonitorSearch(item, trimmedSearch),
      )

    const activeIds = new Set(activeRows.map((item) => item.callId))
    const recentPool: MonitorCallRecord[] = []
    const seenRecent = new Set<string>()
    for (const item of snapshot.recent) {
      if (activeIds.has(item.callId) || seenRecent.has(item.callId)) continue
      seenRecent.add(item.callId)
      recentPool.push(item)
    }
    // 当状态筛选为慢请求时，同时纳入 snapshot.slow 中真正达阈值的记录并去重
    if (statusFilter === 'slow') {
      for (const item of snapshot.slow) {
        if (activeIds.has(item.callId) || seenRecent.has(item.callId)) continue
        if (!isRecordSlow(item, slowThresholdMs)) continue
        seenRecent.add(item.callId)
        recentPool.push(item)
      }
    }

    const recentRows = recentPool.filter(
      (item) =>
        matchesLineFilter(item, lineFilter) &&
        matchesRecordStatusFilter(item, statusFilter, slowThresholdMs) &&
        matchesMonitorSearch(item, trimmedSearch),
    )

    return {
      activeRows,
      recentRows,
      totalMatched: activeRows.length + recentRows.length,
    }
  }, [snapshot, lineFilter, statusFilter, slowThresholdMs, trimmedSearch])

  // 异常请求优先使用 dashboard.exceptions，旧服务回退筛选 recent 异常
  const exceptionRows = useMemo<MonitorCallRecord[]>(() => {
    const raw = snapshot.dashboard
      ? snapshot.dashboard.exceptions
      : snapshot.recent.filter(isRecordException)
    const deduped: MonitorCallRecord[] = []
    const seen = new Set<string>()
    for (const item of raw) {
      if (seen.has(item.callId)) continue
      seen.add(item.callId)
      if (
        matchesLineFilter(item, lineFilter) &&
        matchesRecordStatusFilter(item, statusFilter, slowThresholdMs) &&
        matchesMonitorSearch(item, trimmedSearch)
      ) {
        deduped.push(item)
      }
    }
    return deduped
  }, [snapshot, lineFilter, statusFilter, slowThresholdMs, trimmedSearch])

  // 为事件流提供已知 429 调用 ID 集合，以便按「限流」筛选关联事件
  const rateLimitedCallIds = useMemo(() => {
    const set = new Set<string>()
    const source = snapshot.dashboard
      ? [...snapshot.dashboard.exceptions, ...snapshot.recent]
      : snapshot.recent
    for (const item of source) {
      if (item.status === 429) set.add(item.callId)
    }
    return set
  }, [snapshot])

  // 阶段事件流按时间逆序稳定排列
  const eventRows = useMemo<MonitorStageEvent[]>(() => {
    if (!snapshot.capabilities.stageEvents) return []
    const indexed = snapshot.events.map((ev, index) => ({
      ev,
      index,
      ts: parseComparableTimestamp(ev.at),
    }))
    indexed.sort((a, b) => {
      if (a.ts !== null && b.ts !== null && a.ts !== b.ts) {
        return b.ts - a.ts
      }
      return a.index - b.index
    })
    return indexed
      .map((entry) => entry.ev)
      .filter(
        (ev) =>
          matchesLineFilter(ev, lineFilter) &&
          matchesEventStatusFilter(
            ev,
            statusFilter,
            slowThresholdMs,
            rateLimitedCallIds,
          ) &&
          matchesMonitorSearch(ev, trimmedSearch),
      )
  }, [
    snapshot.capabilities.stageEvents,
    snapshot.events,
    lineFilter,
    statusFilter,
    slowThresholdMs,
    rateLimitedCallIds,
    trimmedSearch,
  ])

  // 实时请求在途与最近完成各自限量，避免大量在途淹没最近完成
  const hasBothRealtimeSections =
    realtimeData.activeRows.length > 0 && realtimeData.recentRows.length > 0
  const displayedActiveRows =
    hasBothRealtimeSections && !expandAllActive
      ? realtimeData.activeRows.slice(0, ACTIVE_PREVIEW_LIMIT)
      : realtimeData.activeRows
  const displayedRecentRows =
    hasBothRealtimeSections && !expandAllRecent
      ? realtimeData.recentRows.slice(0, RECENT_PREVIEW_LIMIT)
      : realtimeData.recentRows

  const modeOptions = useMemo<readonly SegmentedOption<MonitorWorkspaceMode>[]>(
    () => [
      {
        value: 'realtime',
        label: '实时请求',
        count: realtimeData.totalMatched,
      },
      {
        value: 'exceptions',
        label: '异常请求',
        count: exceptionRows.length,
      },
      {
        value: 'events',
        label: '阶段事件',
        count: snapshot.capabilities.stageEvents ? eventRows.length : undefined,
      },
    ],
    [
      realtimeData.totalMatched,
      exceptionRows.length,
      eventRows.length,
      snapshot.capabilities.stageEvents,
    ],
  )

  // 当前可见列表对应的有序 Call ID 集合，用于抽屉 Alt+↑/↓ 连续翻阅
  const orderedIds = useMemo<readonly string[]>(() => {
    if (mode === 'realtime') {
      return [
        ...displayedActiveRows.map((item) => item.callId),
        ...displayedRecentRows.map((item) => item.callId),
      ]
    }
    if (mode === 'exceptions') {
      return exceptionRows.map((item) => item.callId)
    }
    return eventRows.map((ev) => ev.callId)
  }, [
    mode,
    displayedActiveRows,
    displayedRecentRows,
    exceptionRows,
    eventRows,
  ])

  // 基于 detail_scope 或旧 window 如实披露截断与留存范围
  const scopeText = useMemo(() => {
    const scope = snapshot.dashboard?.detailScope
    const parts: string[] = []
    if (scope) {
      parts.push(
        scope.activeTruncated
          ? `在途明细 ${formatInt(scope.activeReturned)} / ${formatInt(scope.activeTotal)}（已截断）`
          : `在途明细 ${formatInt(scope.activeReturned)} / ${formatInt(scope.activeTotal)}`,
      )
      const recentTruncated = scope.recentReturned < scope.recentRetained
      parts.push(
        `完成明细 已载入 ${formatInt(scope.recentReturned)} / 留存 ${formatInt(scope.recentRetained)}${recentTruncated ? '（已截断）' : ''}（上限 ${formatInt(scope.recentCapacity)}）`,
      )
      if (mode === 'exceptions') {
        const excTruncated =
          scope.exceptionsTruncated ||
          scope.exceptionsReturned < scope.exceptionsRetained
        parts.push(
          `异常样本 已载入 ${formatInt(scope.exceptionsReturned)} / 留存 ${formatInt(scope.exceptionsRetained)}${excTruncated ? '（已截断）' : ''}（上限 ${formatInt(scope.exceptionsCapacity)}）`,
        )
      }
      if (mode === 'events') {
        const eventsTruncated = scope.eventsReturned < scope.eventsRetained
        parts.push(
          `阶段事件 已载入 ${formatInt(scope.eventsReturned)} / 留存 ${formatInt(scope.eventsRetained)}${eventsTruncated ? '（已截断）' : ''}（上限 ${formatInt(scope.eventsCapacity)}）`,
        )
      }
    } else {
      parts.push(
        snapshot.window.activeTruncated
          ? `在途明细 ${formatInt(snapshot.active.length)} / ${formatInt(snapshot.window.active)}（已截断）`
          : `在途明细 ${formatInt(snapshot.active.length)}`,
      )
      const legacyRecentTruncated =
        snapshot.recent.length < snapshot.window.completed
      parts.push(
        `完成明细 已载入 ${formatInt(snapshot.recent.length)} / 留存 ${formatInt(snapshot.window.completed)}${legacyRecentTruncated ? '（已截断）' : ''}（上限 ${formatInt(snapshot.window.completedCapacity)}）`,
      )
      if (mode === 'events') {
        const legacyEventsTruncated =
          snapshot.events.length < snapshot.window.events
        parts.push(
          `阶段事件 已载入 ${formatInt(snapshot.events.length)} / 留存 ${formatInt(snapshot.window.events)}${legacyEventsTruncated ? '（已截断）' : ''}（上限 ${formatInt(snapshot.window.eventsCapacity)}）`,
        )
      }
    }
    parts.push('局部筛选仅作用于已加载样本，未命中不代表全站不存在')
    return parts.join(' · ')
  }, [snapshot, mode])

  const renderCallRowDesktop = (item: MonitorCallRecord) => {
    const lineLabel = formatRecordLineLabel(item)
    const stageLabel = resolveRecordStageLabel(item)
    const durationVal = item.active ? item.elapsedMs : item.durationMs
    const isSlowRow = isRecordSlow(item, slowThresholdMs)
    const startDisplay = item.startedAt || item.time || item.completedAt

    return (
      <tr
        key={item.callId}
        data-call-id={item.callId}
        onClick={(event) => {
          const btn = event.currentTarget.querySelector<HTMLElement>(
            '[data-monitor-detail-trigger]',
          )
          onOpenDetail(item.callId, btn, orderedIds)
        }}
        className="h-9 cursor-pointer transition-colors hover:bg-[var(--hover)]"
      >
        <td className="px-3.5 whitespace-nowrap text-[var(--muted-foreground)]">
          <span title={startDisplay || undefined}>
            {formatMonitorTime(startDisplay)}
          </span>
        </td>
        <td className="px-3 whitespace-nowrap font-medium text-[var(--foreground)]">
          <span
            className={
              lineLabel === '未分线'
                ? 'font-normal text-[var(--muted-foreground)]'
                : undefined
            }
          >
            {lineLabel}
          </span>
        </td>
        <td className="max-w-[210px] truncate px-3 font-mono-tech text-[12px] text-[var(--foreground)]">
          <span title={item.model || '未知'}>{item.model || '未知'}</span>
        </td>
        <td className="px-3 whitespace-nowrap text-[12px] text-[var(--muted-foreground)]">
          {stageLabel}
        </td>
        <td
          className={cn(
            'px-3 text-right font-mono-tech text-[12px] whitespace-nowrap',
            isSlowRow
              ? 'font-semibold text-[var(--status-limited)]'
              : 'text-[var(--foreground)]',
          )}
        >
          {formatDurationMs(durationVal)}
        </td>
        <td className="px-3 whitespace-nowrap">
          {renderRecordStatusCell(item, slowThresholdMs)}
        </td>
        <td className="px-3.5 text-right whitespace-nowrap">
          <div className="inline-flex items-center justify-end gap-1">
            {!item.active && onViewFullCallRecord && (
              <Button
                type="button"
                size="sm"
                variant="ghost"
                data-return-focus-id={`monitor-full-call:${item.callId}`}
                aria-label={`查看调用 ${shortCallId(item.callId)} 完整调用记录`}
                title="查看完整调用记录"
                onClick={(event) => {
                  event.stopPropagation()
                  onViewFullCallRecord(item.callId)
                }}
                className="h-7 gap-0.5 px-2 text-[12px] text-[var(--muted-foreground)] hover:bg-[var(--hover)] hover:text-[var(--foreground)]"
              >
                <ExternalLink
                  className="size-3.5"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
                <span>完整记录</span>
              </Button>
            )}
            <Button
              type="button"
              size="sm"
              variant="ghost"
              data-monitor-detail-trigger={item.callId}
              aria-label={`查看调用 ${shortCallId(item.callId)} 详情`}
              onClick={(event) => {
                event.stopPropagation()
                onOpenDetail(item.callId, event.currentTarget, orderedIds)
              }}
              className="h-7 gap-0.5 px-2 text-[12px] text-[var(--primary-text)] hover:bg-[var(--primary-soft)] hover:text-[var(--primary-text)]"
            >
              <span>追踪</span>
              <ChevronRight
                className="size-3.5"
                strokeWidth={1.75}
                aria-hidden="true"
              />
            </Button>
          </div>
        </td>
      </tr>
    )
  }

  const renderCallCardMobile = (item: MonitorCallRecord) => {
    const lineLabel = formatRecordLineLabel(item)
    const stageLabel = resolveRecordStageLabel(item)
    const durationVal = item.active ? item.elapsedMs : item.durationMs
    const isSlowRow = isRecordSlow(item, slowThresholdMs)
    const startDisplay = item.startedAt || item.time || item.completedAt

    return (
      <div
        key={item.callId}
        data-call-id={item.callId}
        className="space-y-1.5 px-4 py-3 text-[12.5px]"
      >
        <div className="flex items-center justify-between gap-2">
          <span
            className={cn(
              'truncate font-semibold',
              lineLabel === '未分线'
                ? 'font-normal text-[var(--muted-foreground)]'
                : 'text-[var(--foreground)]',
            )}
          >
            {lineLabel}
          </span>
          {renderRecordStatusCell(item, slowThresholdMs)}
        </div>
        <div className="flex items-center justify-between gap-2 text-[12px]">
          <span className="truncate font-mono-tech text-[var(--foreground)]">
            {item.model || '未知'}
          </span>
          <span
            className={cn(
              'shrink-0 font-mono-tech num-tabular',
              isSlowRow
                ? 'font-semibold text-[var(--status-limited)]'
                : 'text-[var(--foreground)]',
            )}
          >
            {formatDurationMs(durationVal)}
          </span>
        </div>
        <div className="flex items-center justify-between gap-2 text-[11.5px] text-[var(--muted-foreground)] num-tabular">
          <span className="truncate">
            {formatMonitorTime(startDisplay)} · {stageLabel} ·{' '}
            <span className="font-mono-tech">{shortCallId(item.callId)}</span>
          </span>
          <div className="flex shrink-0 items-center gap-1">
            {!item.active && onViewFullCallRecord && (
              <Button
                type="button"
                size="sm"
                variant="ghost"
                data-return-focus-id={`monitor-full-call:${item.callId}`}
                aria-label={`查看调用 ${shortCallId(item.callId)} 完整调用记录`}
                onClick={() => onViewFullCallRecord(item.callId)}
                className="h-7 shrink-0 gap-0.5 px-2 text-[12px] text-[var(--muted-foreground)]"
              >
                <ExternalLink
                  className="size-3.5"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
                <span>完整记录</span>
              </Button>
            )}
            <Button
              type="button"
              size="sm"
              variant="ghost"
              data-monitor-detail-trigger={item.callId}
              aria-label={`查看调用 ${shortCallId(item.callId)} 详情`}
              onClick={(event) =>
                onOpenDetail(item.callId, event.currentTarget, orderedIds)
              }
              className="h-7 shrink-0 gap-0.5 px-2 text-[12px] text-[var(--primary-text)]"
            >
              <span>追踪</span>
              <ChevronRight
                className="size-3.5"
                strokeWidth={1.75}
                aria-hidden="true"
              />
            </Button>
          </div>
        </div>
      </div>
    )
  }

  return (
    <section
      aria-label="实时请求与追踪"
      className="flex min-w-0 flex-col"
    >
      <Card
        data-slot="monitor-requests-workspace"
        className="flex min-h-[300px] flex-col overflow-hidden"
      >
        {/* 卡头：左三模式 .dk-seg | 右 局部搜索 + 线路下拉 + 状态下拉 + 清除 */}
        <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border)]/70 px-3.5 py-2.5">
          <div className="dk-no-scrollbar max-w-full overflow-x-auto">
            <SegmentedControl
              value={mode}
              onValueChange={onModeChange}
              options={modeOptions}
              ariaLabel="实时请求视图"
              size="sm"
            />
          </div>

          <div className="flex w-full flex-wrap items-center gap-2 min-[641px]:w-auto min-[641px]:justify-end">
            <ExpandableSearchInput
              asForm
              inputRef={searchInputRef}
              value={searchKeyword}
              placeholder="模型或 Trace ID"
              ariaLabel="搜索模型或 Trace ID"
              clearLabel="清空搜索"
              dataSlot="monitor-search"
              className="basis-full min-[641px]:basis-auto"
              onChange={onSearchKeywordChange}
              onClear={() => onSearchKeywordChange('')}
              onSubmit={() => {
                // 局部即时筛选，阻止表单原生提交
              }}
            />

            <Select
              value={lineFilter}
              onValueChange={(next) =>
                onLineFilterChange(next as MonitorLineFilterValue)
              }
            >
              <SelectTrigger
                size="sm"
                filtered={lineFilter !== 'all'}
                aria-label="线路筛选"
                className="min-w-0 flex-1 text-[12.5px] min-[641px]:w-[136px] min-[641px]:flex-none"
              >
                <SelectValue placeholder="全部线路" />
              </SelectTrigger>
              <SelectContent>
                {LINE_FILTER_OPTIONS.map((opt) => (
                  <SelectItem key={opt.value} value={opt.value}>
                    {opt.label}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>

            <Select
              value={statusFilter}
              onValueChange={(next) =>
                onStatusFilterChange(next as MonitorQuickStatusFilterValue)
              }
            >
              <SelectTrigger
                size="sm"
                filtered={statusFilter !== 'all'}
                aria-label="状态筛选"
                className="min-w-0 flex-1 text-[12.5px] min-[641px]:w-[136px] min-[641px]:flex-none"
              >
                <SelectValue placeholder="全部状态" />
              </SelectTrigger>
              <SelectContent>
                {statusFilterOptions.map((opt) => (
                  <SelectItem key={opt.value} value={opt.value}>
                    {opt.label}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>

            <ClearFiltersButton
              visible={hasLocalFilters}
              dataSlot="monitor-filter-reset"
              label="清除全部筛选"
              focusAfterClearRef={searchInputRef}
              onClear={onResetFilters}
            />
          </div>
        </div>

        {/* 主体列表（桌面表格 / 手机 <=640px 卡片流） */}
        <div className="flex min-h-0 flex-1 flex-col">
          {mode === 'realtime' && (
            realtimeData.totalMatched === 0 ? (
              <EmptyState
                variant="table"
                tone="neutral"
                framed={false}
                title={
                  hasLocalFilters ? '当前筛选条件下无匹配请求' : '暂无实时请求'
                }
                description={
                  hasLocalFilters
                    ? '局部筛选仅作用于已加载样本，可清除筛选条件查看全部已载入记录。'
                    : '有新的生图、编辑或诊断请求进入后会实时显示在这里。'
                }
                className="flex flex-1 flex-col items-center justify-center py-8"
              />
            ) : isMobile ? (
              <div className="divide-y divide-[var(--border)]/70">
                {hasBothRealtimeSections && (
                  <div className="flex items-center justify-between bg-[var(--elevated)]/45 px-4 py-1.5 text-[11.5px] font-medium text-[var(--muted-foreground)] num-tabular">
                    <span>
                      在途请求（展示 {formatInt(displayedActiveRows.length)} /{' '}
                      {formatInt(realtimeData.activeRows.length)}）
                    </span>
                    {realtimeData.activeRows.length > ACTIVE_PREVIEW_LIMIT && (
                      <button
                        type="button"
                        onClick={() => setExpandAllActive((prev) => !prev)}
                        className="cursor-pointer text-[var(--primary-text)] underline-offset-2 hover:underline"
                      >
                        {expandAllActive ? '收起' : '展开全部'}
                      </button>
                    )}
                  </div>
                )}
                {displayedActiveRows.map(renderCallCardMobile)}

                {hasBothRealtimeSections && (
                  <div className="flex items-center justify-between bg-[var(--elevated)]/45 px-4 py-1.5 text-[11.5px] font-medium text-[var(--muted-foreground)] num-tabular">
                    <span>
                      最近完成（展示 {formatInt(displayedRecentRows.length)} /{' '}
                      {formatInt(realtimeData.recentRows.length)}）
                    </span>
                    {realtimeData.recentRows.length > RECENT_PREVIEW_LIMIT && (
                      <button
                        type="button"
                        onClick={() => setExpandAllRecent((prev) => !prev)}
                        className="cursor-pointer text-[var(--primary-text)] underline-offset-2 hover:underline"
                      >
                        {expandAllRecent ? '收起' : '展开全部'}
                      </button>
                    )}
                  </div>
                )}
                {displayedRecentRows.map(renderCallCardMobile)}
              </div>
            ) : (
              <div className="console-scroll max-h-[340px] flex-1 overflow-auto">
                <table className="w-full border-collapse text-left text-[12.5px] num-tabular">
                  <thead className="sticky top-0 z-10 bg-[var(--card)] text-[12px] font-medium text-[var(--muted-foreground)]">
                    <tr className="border-b border-[var(--border)]">
                      <th className="h-8 px-3.5 font-medium">开始时间</th>
                      <th className="h-8 px-3 font-medium">线路</th>
                      <th className="h-8 px-3 font-medium">模型</th>
                      <th className="h-8 px-3 font-medium">阶段</th>
                      <th className="h-8 px-3 text-right font-medium">耗时</th>
                      <th className="h-8 px-3 font-medium">状态</th>
                      <th className="h-8 px-3.5 text-right font-medium">
                        追踪
                      </th>
                    </tr>
                  </thead>
                  <tbody className="divide-y divide-[var(--border)]/60">
                    {hasBothRealtimeSections && (
                      <tr className="bg-[var(--elevated)]/40 text-[11.5px] text-[var(--muted-foreground)]">
                        <td colSpan={7} className="px-3.5 py-1.5">
                          <div className="flex items-center justify-between gap-2">
                            <span className="font-medium">
                              在途请求 · 展示{' '}
                              {formatInt(displayedActiveRows.length)} /{' '}
                              {formatInt(realtimeData.activeRows.length)}
                            </span>
                            {realtimeData.activeRows.length >
                              ACTIVE_PREVIEW_LIMIT && (
                              <button
                                type="button"
                                onClick={() =>
                                  setExpandAllActive((prev) => !prev)
                                }
                                className="cursor-pointer font-medium text-[var(--primary-text)] underline-offset-2 hover:underline"
                              >
                                {expandAllActive
                                  ? '收起在途'
                                  : `展开全部在途 (${formatInt(realtimeData.activeRows.length)})`}
                              </button>
                            )}
                          </div>
                        </td>
                      </tr>
                    )}
                    {displayedActiveRows.map((item) => (
                      <Fragment key={`act-${item.callId}`}>
                        {renderCallRowDesktop(item)}
                      </Fragment>
                    ))}

                    {hasBothRealtimeSections && (
                      <tr className="bg-[var(--elevated)]/40 text-[11.5px] text-[var(--muted-foreground)]">
                        <td colSpan={7} className="px-3.5 py-1.5">
                          <div className="flex items-center justify-between gap-2">
                            <span className="font-medium">
                              最近完成 · 展示{' '}
                              {formatInt(displayedRecentRows.length)} /{' '}
                              {formatInt(realtimeData.recentRows.length)}
                            </span>
                            {realtimeData.recentRows.length >
                              RECENT_PREVIEW_LIMIT && (
                              <button
                                type="button"
                                onClick={() =>
                                  setExpandAllRecent((prev) => !prev)
                                }
                                className="cursor-pointer font-medium text-[var(--primary-text)] underline-offset-2 hover:underline"
                              >
                                {expandAllRecent
                                  ? '收起完成'
                                  : `展开全部完成 (${formatInt(realtimeData.recentRows.length)})`}
                              </button>
                            )}
                          </div>
                        </td>
                      </tr>
                    )}
                    {displayedRecentRows.map((item) => (
                      <Fragment key={`rec-${item.callId}`}>
                        {renderCallRowDesktop(item)}
                      </Fragment>
                    ))}
                  </tbody>
                </table>
              </div>
            )
          )}

          {mode === 'exceptions' && (
            exceptionRows.length === 0 ? (
              <EmptyState
                variant="table"
                tone={hasLocalFilters ? 'neutral' : 'ok'}
                framed={false}
                title={
                  hasLocalFilters
                    ? '当前筛选条件下无匹配异常请求'
                    : '当前窗口暂无异常请求'
                }
                description={
                  hasLocalFilters
                    ? '可调整线路、状态或搜索词后重试。'
                    : '异常请求仅统计 HTTP 429 与其余 ≥400 调用，正常长耗时慢请求不归为异常。'
                }
                className="flex flex-1 flex-col items-center justify-center py-8"
              />
            ) : isMobile ? (
              <div className="divide-y divide-[var(--border)]/70">
                {exceptionRows.map(renderCallCardMobile)}
              </div>
            ) : (
              <div className="console-scroll max-h-[340px] flex-1 overflow-auto">
                <table className="w-full border-collapse text-left text-[12.5px] num-tabular">
                  <thead className="sticky top-0 z-10 bg-[var(--card)] text-[12px] font-medium text-[var(--muted-foreground)]">
                    <tr className="border-b border-[var(--border)]">
                      <th className="h-8 px-3.5 font-medium">开始时间</th>
                      <th className="h-8 px-3 font-medium">线路</th>
                      <th className="h-8 px-3 font-medium">模型</th>
                      <th className="h-8 px-3 font-medium">阶段</th>
                      <th className="h-8 px-3 text-right font-medium">耗时</th>
                      <th className="h-8 px-3 font-medium">状态</th>
                      <th className="h-8 px-3.5 text-right font-medium">
                        追踪
                      </th>
                    </tr>
                  </thead>
                  <tbody className="divide-y divide-[var(--border)]/60">
                    {exceptionRows.map((item) => (
                      <Fragment key={`exc-${item.callId}`}>
                        {renderCallRowDesktop(item)}
                      </Fragment>
                    ))}
                  </tbody>
                </table>
              </div>
            )
          )}

          {mode === 'events' && (
            !snapshot.capabilities.stageEvents ? (
              <EmptyState
                variant="table"
                tone="neutral"
                framed={false}
                title="未开启阶段事件采集"
                description="当前运行实例未开启阶段事件流采集。"
                className="flex flex-1 flex-col items-center justify-center py-8"
              />
            ) : eventRows.length === 0 ? (
              <EmptyState
                variant="table"
                tone="neutral"
                framed={false}
                title={
                  hasLocalFilters
                    ? '当前筛选条件下无匹配阶段事件'
                    : '暂无阶段事件'
                }
                description={
                  hasLocalFilters
                    ? '可清除筛选条件后查看近期阶段事件流。'
                    : '新请求的阶段流转事件将按时间逆序实时展示。'
                }
                className="flex flex-1 flex-col items-center justify-center py-8"
              />
            ) : isMobile ? (
              <div className="divide-y divide-[var(--border)]/70">
                {eventRows.map((ev, index) => {
                  const evMeta = getStageStatusBadgeMeta(ev.status)
                  const lineLabel = formatRecordLineLabel(ev)
                  return (
                    <div
                      key={`${ev.callId}-${ev.stage}-${ev.at}-${index}`}
                      className="space-y-1.5 px-4 py-3 text-[12.5px]"
                    >
                      <div className="flex items-center justify-between gap-2">
                        <span className="font-semibold text-[var(--foreground)]">
                          {lineLabel}
                        </span>
                        <Badge variant={evMeta.variant}>{evMeta.label}</Badge>
                      </div>
                      <div className="flex items-center justify-between gap-2 text-[12px]">
                        <span className="truncate font-mono-tech text-[var(--foreground)]">
                          {ev.model || '未知'}
                        </span>
                        <span className="shrink-0 font-mono-tech num-tabular">
                          {formatDurationMs(ev.elapsedMs)}
                        </span>
                      </div>
                      <div className="flex items-center justify-between gap-2 text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                        <span className="truncate">
                          {formatMonitorTime(ev.at)} ·{' '}
                          {formatStageLabel(ev.stage)} ·{' '}
                          <span className="font-mono-tech">
                            {shortCallId(ev.callId)}
                          </span>
                        </span>
                        <Button
                          type="button"
                          size="sm"
                          variant="ghost"
                          data-monitor-detail-trigger={ev.callId}
                          aria-label={`查看事件关联调用 ${shortCallId(ev.callId)} 详情`}
                          onClick={(event) =>
                            onOpenDetail(
                              ev.callId,
                              event.currentTarget,
                              orderedIds,
                            )
                          }
                          className="h-7 shrink-0 gap-0.5 px-2 text-[12px] text-[var(--primary-text)]"
                        >
                          <span>追踪</span>
                          <ChevronRight
                            className="size-3.5"
                            strokeWidth={1.75}
                            aria-hidden="true"
                          />
                        </Button>
                      </div>
                    </div>
                  )
                })}
              </div>
            ) : (
              <div className="console-scroll max-h-[340px] flex-1 overflow-auto">
                <table className="w-full border-collapse text-left text-[12.5px] num-tabular">
                  <thead className="sticky top-0 z-10 bg-[var(--card)] text-[12px] font-medium text-[var(--muted-foreground)]">
                    <tr className="border-b border-[var(--border)]">
                      <th className="h-8 px-3.5 font-medium">事件时间</th>
                      <th className="h-8 px-3 font-medium">线路</th>
                      <th className="h-8 px-3 font-medium">模型</th>
                      <th className="h-8 px-3 font-medium">阶段</th>
                      <th className="h-8 px-3 text-right font-medium">
                        累计耗时
                      </th>
                      <th className="h-8 px-3 font-medium">状态</th>
                      <th className="h-8 px-3.5 text-right font-medium">
                        追踪
                      </th>
                    </tr>
                  </thead>
                  <tbody className="divide-y divide-[var(--border)]/60">
                    {eventRows.map((ev, index) => {
                      const evMeta = getStageStatusBadgeMeta(ev.status)
                      const lineLabel = formatRecordLineLabel(ev)
                      return (
                        <tr
                          key={`${ev.callId}-${ev.stage}-${ev.at}-${index}`}
                          onClick={(event) => {
                            const btn =
                              event.currentTarget.querySelector<HTMLElement>(
                                '[data-monitor-detail-trigger]',
                              )
                            onOpenDetail(ev.callId, btn, orderedIds)
                          }}
                          className="h-9 cursor-pointer transition-colors hover:bg-[var(--hover)]"
                        >
                          <td className="px-3.5 whitespace-nowrap text-[var(--muted-foreground)]">
                            <span title={ev.at}>
                              {formatMonitorTime(ev.at)}
                            </span>
                          </td>
                          <td className="px-3 whitespace-nowrap font-medium text-[var(--foreground)]">
                            <span
                              className={
                                lineLabel === '未分线'
                                  ? 'font-normal text-[var(--muted-foreground)]'
                                  : undefined
                              }
                            >
                              {lineLabel}
                            </span>
                          </td>
                          <td className="max-w-[210px] truncate px-3 font-mono-tech text-[12px] text-[var(--foreground)]">
                            <span title={ev.model || '未知'}>
                              {ev.model || '未知'}
                            </span>
                          </td>
                          <td className="px-3 whitespace-nowrap text-[12px] text-[var(--foreground)]">
                            {formatStageLabel(ev.stage)}
                          </td>
                          <td className="px-3 text-right font-mono-tech text-[12px] whitespace-nowrap text-[var(--foreground)]">
                            {formatDurationMs(ev.elapsedMs)}
                          </td>
                          <td className="px-3 whitespace-nowrap">
                            <Badge variant={evMeta.variant}>
                              {evMeta.label}
                            </Badge>
                          </td>
                          <td className="px-3.5 text-right whitespace-nowrap">
                            <Button
                              type="button"
                              size="sm"
                              variant="ghost"
                              data-monitor-detail-trigger={ev.callId}
                              aria-label={`查看事件关联调用 ${shortCallId(ev.callId)} 详情`}
                              onClick={(event) => {
                                event.stopPropagation()
                                onOpenDetail(
                                  ev.callId,
                                  event.currentTarget,
                                  orderedIds,
                                )
                              }}
                              className="h-7 gap-0.5 px-2 text-[12px] text-[var(--primary-text)] hover:bg-[var(--primary-soft)] hover:text-[var(--primary-text)]"
                            >
                              <span>追踪</span>
                              <ChevronRight
                                className="size-3.5"
                                strokeWidth={1.75}
                                aria-hidden="true"
                              />
                            </Button>
                          </td>
                        </tr>
                      )
                    })}
                  </tbody>
                </table>
              </div>
            )
          )}
        </div>

        {/* 底部范围说明条（基于 detail_scope 如实披露截断与局部筛选范围） */}
        <div
          data-testid="monitor-detail-scope"
          className="flex flex-wrap items-center justify-between gap-2 border-t border-[var(--border)]/60 px-4 py-2 text-[11.5px] text-[var(--muted-foreground)] num-tabular"
        >
          <span>{scopeText}</span>
          {isListFrozen && (
            <span
              data-testid="monitor-list-frozen-badge"
              className="shrink-0 text-[var(--status-info)]"
            >
              抽屉打开中 · 列表顺序已冻结
            </span>
          )}
        </div>
      </Card>
    </section>
  )
}
