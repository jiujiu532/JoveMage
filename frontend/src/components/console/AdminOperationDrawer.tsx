import {
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from 'react'
import {
  AlertTriangle,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Clock,
  ExternalLink,
  Layers,
  Loader2,
  Lock,
  RefreshCw,
  ShieldAlert,
  Square,
  UserCheck,
  XCircle,
} from 'lucide-react'
import { toast } from 'sonner'
import { isAbortError } from '@/api/http'
import {
  isRedactedChangedMarker,
  maskEmbeddedCredentials,
} from '@/api/schemas'
import type {
  AdminOperationCounts,
  AdminOperationEvent,
  AdminOperationHeader,
  AdminOperationItem,
  AdminOperationItemStatus,
  AdminOperationStatus,
} from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import {
  isAdminOperationActive,
  isAdminOperationTerminal,
  mergeAdminOperationHeader,
} from '@/hooks/useAdminAccountJobs'
import {
  formatAccountJobReasonLabel,
  formatAdminActionLabel,
  formatAdminActorTypeLabel,
  formatAdminDiffFieldLabel,
  formatAdminModuleLabel,
  formatAdminOperationDuration,
  formatAdminOperationItemStatusLabel,
  formatAdminOperationStatusLabel,
  formatAdminScopeKeyLabel,
  formatAdminTargetTypeLabel,
  isTargetDeletedOperation,
} from '@/lib/adminOperationLabels'
import { useAuthSession } from '@/hooks/useAuthSession'
import { canTriggerConsoleHandoff } from '@/lib/consoleHandoff'
import { formatUtc8DateTime } from '@/lib/formatters'
import { cn } from '@/lib/utils'
import { CopyIconButton } from '@/components/console/CollapsibleErrorBar'
import { ConfirmActionDialog } from '@/components/console/ConfirmActionDialog'
import { DataTablePagination } from '@/components/console/DataTablePagination'
import { EmptyState } from '@/components/console/EmptyState'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from '@/components/ui/dialog'
import { StretchSwitch } from '@/components/ui/stretch-switch'

const ITEMS_PAGE_SIZE = 50
const ITEMS_BACKGROUND_REFRESH_DELAY_MS = 200

function operationStatusBadgeClass(status: AdminOperationStatus): string {
  switch (status) {
    case 'succeeded':
      return 'border-[var(--status-normal-border)] bg-[var(--status-normal-bg)] text-[var(--status-normal)]'
    case 'queued':
    case 'running':
      return 'border-[var(--primary-soft-border)] bg-[var(--primary-soft)] text-[var(--primary-text)]'
    case 'cancel_requested':
    case 'partial':
    case 'cancelled':
    case 'interrupted':
    case 'uncertain':
      return 'border-[var(--status-limited-border)] bg-[var(--status-limited-bg)] text-[var(--status-limited)]'
    case 'failed':
    case 'rejected':
      return 'border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] text-[var(--status-abnormal)]'
  }
}

function itemStatusBadgeClass(status: AdminOperationItemStatus): string {
  switch (status) {
    case 'succeeded':
      return 'border-[var(--status-normal-border)] bg-[var(--status-normal-bg)] text-[var(--status-normal)]'
    case 'running':
      return 'border-[var(--primary-soft-border)] bg-[var(--primary-soft)] text-[var(--primary-text)]'
    case 'queued':
    case 'skipped':
      return 'border-[var(--border)] bg-[var(--elevated)] text-[var(--muted-foreground)]'
    case 'cancelled':
    case 'unknown':
      return 'border-[var(--status-limited-border)] bg-[var(--status-limited-bg)] text-[var(--status-limited)]'
    case 'failed':
      return 'border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] text-[var(--status-abnormal)]'
  }
}

function formatMsUtc8(ms?: number): string {
  if (!ms || !Number.isFinite(ms) || ms <= 0) return '—'
  const iso = new Date(ms).toISOString()
  const formatted = formatUtc8DateTime(iso, { includeSeconds: true })
  return formatted === '—' ? '—' : `${formatted} (UTC+8)`
}

function formatScopeKindLabel(scopeKind: string): string {
  switch (scopeKind.trim().toLowerCase()) {
    case 'filter':
      return '按筛选'
    case 'ids':
      return '按已选'
    case 'single':
      return '单对象'
    case 'global':
      return '全局范围'
    default:
      return scopeKind || '批次'
  }
}

type DiffEntryDisplay =
  | {
      readonly key: string
      readonly label: string
      readonly kind: 'redacted'
    }
  | {
      readonly key: string
      readonly label: string
      readonly kind: 'before_after'
      readonly before: string
      readonly after: string
    }
  | {
      readonly key: string
      readonly label: string
      readonly kind: 'summary'
      readonly value: string
    }

function isPlainRecord(value: unknown): value is Record<string, unknown> {
  return Boolean(value) && typeof value === 'object' && !Array.isArray(value)
}

function formatSafeDiffScalar(value: unknown): string {
  if (value === null || value === undefined) return '未设置'
  if (typeof value === 'boolean') return value ? '是' : '否'
  if (typeof value === 'number') {
    return Number.isFinite(value) ? String(value) : '—'
  }
  if (typeof value === 'string') {
    const trimmed = value.trim()
    if (!trimmed) return '（空）'
    return maskEmbeddedCredentials(trimmed)
  }
  if (Array.isArray(value)) {
    if (value.length === 0) return '（空列表）'
    return value.map((item) => formatSafeDiffScalar(item)).join('、')
  }
  if (isPlainRecord(value)) {
    if (isRedactedChangedMarker(value)) {
      return '已更改（脱敏保护）'
    }
    try {
      return maskEmbeddedCredentials(JSON.stringify(value))
    } catch {
      return '[复杂结构]'
    }
  }
  return String(value)
}

function buildDiffDisplayEntries(
  diff: Record<string, unknown> | undefined,
): DiffEntryDisplay[] {
  if (!diff) return []
  const out: DiffEntryDisplay[] = []
  for (const [key, rawVal] of Object.entries(diff)) {
    const label = formatAdminDiffFieldLabel(key)
    if (isPlainRecord(rawVal)) {
      if (isRedactedChangedMarker(rawVal)) {
        out.push({ key, label, kind: 'redacted' })
        continue
      }
      const hasBefore = Object.prototype.hasOwnProperty.call(rawVal, 'before')
      const hasAfter = Object.prototype.hasOwnProperty.call(rawVal, 'after')
      if (hasBefore || hasAfter) {
        out.push({
          key,
          label,
          kind: 'before_after',
          before: formatSafeDiffScalar(rawVal.before),
          after: formatSafeDiffScalar(rawVal.after),
        })
        continue
      }
    }
    out.push({
      key,
      label,
      kind: 'summary',
      value: formatSafeDiffScalar(rawVal),
    })
  }
  return out
}

function buildScopeDisplayEntries(
  scope: Record<string, unknown> | undefined,
): Array<{ key: string; label: string; value: string }> {
  if (!scope) return []
  const out: Array<{ key: string; label: string; value: string }> = []
  for (const [key, rawVal] of Object.entries(scope)) {
    if (rawVal === undefined) continue
    out.push({
      key,
      label: formatAdminScopeKeyLabel(key),
      value: formatSafeDiffScalar(rawVal),
    })
  }
  return out
}

function computeCompletedCount(counts: AdminOperationCounts): number {
  return (
    counts.succeeded +
    counts.skipped +
    counts.failed +
    counts.cancelled +
    counts.unknown
  )
}

function SegmentedProgressBar({ counts }: { counts: AdminOperationCounts }) {
  const total = Math.max(0, counts.total)
  const pct = (value: number) =>
    total > 0 ? Math.min(100, Math.max(0, (value / total) * 100)) : 0

  const segments: Array<{
    key: string
    label: string
    count: number
    widthPct: number
    colorClass: string
  }> = [
    {
      key: 'succeeded',
      label: '成功',
      count: counts.succeeded,
      widthPct: pct(counts.succeeded),
      colorClass: 'bg-[var(--status-normal)]',
    },
    {
      key: 'skipped',
      label: '跳过',
      count: counts.skipped,
      widthPct: pct(counts.skipped),
      colorClass: 'bg-[var(--muted-foreground)]/55',
    },
    {
      key: 'failed',
      label: '失败',
      count: counts.failed,
      widthPct: pct(counts.failed),
      colorClass: 'bg-[var(--status-abnormal)]',
    },
    {
      key: 'cancelled',
      label: '已停止',
      count: counts.cancelled,
      widthPct: pct(counts.cancelled),
      colorClass: 'bg-[var(--status-limited)]',
    },
    {
      key: 'unknown',
      label: '未确认',
      count: counts.unknown,
      widthPct: pct(counts.unknown),
      colorClass: 'bg-[var(--status-limited)]/60',
    },
    {
      key: 'running',
      label: '执行中',
      count: counts.running,
      widthPct: pct(counts.running),
      colorClass: 'bg-[var(--primary)] animate-pulse',
    },
  ].filter((seg) => seg.count > 0)

  const doneCount = computeCompletedCount(counts)
  const progressPercent =
    total > 0 ? Math.min(100, Math.round((doneCount / total) * 100)) : 0

  return (
    <div className="space-y-1.5">
      <div className="flex items-center justify-between text-[12px] text-[var(--muted-foreground)] num-tabular">
        <span>
          进度 {doneCount} / {total}
          {counts.running > 0 ? `（执行中 ${counts.running}）` : ''}
        </span>
        <span className="font-medium text-[var(--foreground)]">
          {progressPercent}%
        </span>
      </div>
      <div
        role="progressbar"
        aria-label="批次执行进度"
        aria-valuemin={0}
        aria-valuemax={total}
        aria-valuenow={doneCount}
        className="flex h-2 w-full overflow-hidden rounded-full bg-[var(--elevated)]"
      >
        {segments.map((seg) => (
          <div
            key={seg.key}
            title={`${seg.label}：${seg.count}`}
            style={{ width: `${seg.widthPct}%` }}
            className={cn(
              'h-full transition-[width] duration-200',
              seg.colorClass,
            )}
          />
        ))}
      </div>
    </div>
  )
}

export interface AdminOperationDrawerProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  /** 当前可切换的批次列表（含活跃与近期批次） */
  operations: readonly AdminOperationHeader[]
  /** 当前选中的 operationId；未命中时回落列表首项 */
  selectedOperationId: string | null
  onSelectOperation: (operationId: string) => void
  /** 未读终态操作 ID 集合 */
  unreadIds?: ReadonlySet<string>
  /** 查看某个批次时清除未读红点 */
  onMarkRead?: (operationId: string) => void
  /** 取消或详情拉取后回写共享缓存（单调合并） */
  onOperationUpdated?: (header: AdminOperationHeader) => void
  /** 手动刷新操作列表 */
  onRefreshOperations?: () => Promise<void> | void
  /** 最近一次轮询/首载异常信息（非空时于抽屉顶部警示并支持重试） */
  pollError?: string | null
  /** 外部由轮询/刷新推进的时钟戳（避免渲染期直接调用非纯 Date.now） */
  clockTickMs?: number
  /** 移动端（<=640px）切换底部抽屉 */
  isMobile?: boolean
  /**
   * 展示模式：
   * - `'batch'`（默认，供 C02 账号工作台多批次追踪）：标题保持「批量作业进度」；
   * - `'single'`（供 C03 `/task-logs` 单条操作查看）：按操作类别展示「操作审计详情」/「安全事件详情」/「批量作业详情」。
   */
  mode?: 'batch' | 'single'
  /** 单操作查看模式下可选全局进行中批次数，非零时提供快速切换入口 */
  activeBatchCount?: number
  /** 单操作查看模式下点击查看所有进行中批次的回调 */
  onOpenActiveBatches?: () => void
  /**
   * 可选 J05 跨页跳转回调（仅当 navRegistry 中 /task-logs 已开放且提供回调时渲染按钮，
   * C02 中零死链，C03 开放 /task-logs 后自动启用）。
   */
  onViewAllTaskLogs?: (operationId: string) => void
}

interface ItemsFetchState {
  scopeKey: string
  settledScopeKey: string
  settledFetchKey: string
  operationId: string
  items: readonly AdminOperationItem[]
  total: number
  counts: AdminOperationCounts | null
  revision: number
  error: string | null
}

const INITIAL_ITEMS_STATE: ItemsFetchState = {
  scopeKey: '',
  settledScopeKey: '',
  settledFetchKey: '',
  operationId: '',
  items: [],
  total: 0,
  counts: null,
  revision: 0,
  error: null,
}

/**
 * DawmUI v4.4 共享多批次管理操作抽屉（供 C02 账号工作台与 C03 任务日志共用）：
 * - 支持多并发批次切换、分段进度条与 8 项守恒计数展示；
 * - 仅在可取消且非终态时展示显式「停止任务」及二次确认，关闭抽屉绝不取消后台任务；
 * - 分页读取逐项明细（每页 50 条）并支持「仅看异常」（only_abnormal=true）筛选；
 * - 仅在 canTriggerConsoleHandoff('J05') 为 true 时渲染「查看全部任务日志」入口，杜绝死链。
 */
export function AdminOperationDrawer({
  open,
  onOpenChange,
  operations,
  selectedOperationId,
  onSelectOperation,
  unreadIds,
  onMarkRead,
  onOperationUpdated,
  onRefreshOperations,
  pollError = null,
  clockTickMs,
  isMobile = false,
  mode = 'batch',
  activeBatchCount = 0,
  onOpenActiveBatches,
  onViewAllTaskLogs,
}: AdminOperationDrawerProps) {
  const { dataSource } = useConsoleServices()
  const session = useAuthSession()

  const activeOp = useMemo<AdminOperationHeader | null>(() => {
    if (operations.length === 0) return null
    if (selectedOperationId) {
      const matched = operations.find(
        (op) => op.operationId === selectedOperationId,
      )
      if (matched) return matched
    }
    return operations[0] ?? null
  }, [operations, selectedOperationId])

  const activeOpId = activeOp?.operationId ?? ''
  const activeRevision = activeOp?.revision ?? 0
  const isBatchJob = activeOp?.kind === 'batch_job'
  const [detailOverlay, setDetailOverlay] = useState<{
    epoch: number
    opId: string
    header: AdminOperationHeader
  } | null>(null)

  const resolvedOp = useMemo<AdminOperationHeader | null>(() => {
    if (!activeOp) return null
    if (
      detailOverlay &&
      detailOverlay.epoch === session.sessionEpoch &&
      detailOverlay.opId === activeOp.operationId
    ) {
      return mergeAdminOperationHeader(activeOp, detailOverlay.header)
    }
    return activeOp
  }, [activeOp, detailOverlay, session.sessionEpoch])

  // 渲染期纯化时钟：优先采用调用方随轮询/刷新传入的 clockTickMs，否则仅在初始挂载或刷新/拉取回调中更新
  const [internalClockMs, setInternalClockMs] = useState<number>(() =>
    Date.now(),
  )
  const effectiveNowMs = clockTickMs ?? internalClockMs

  // 按 activeOpId 派生局部视图状态，切换批次自动复位且无需在 effect 内同步 setState
  const [viewFilter, setViewFilter] = useState<{
    opId: string
    onlyAbnormal: boolean
    page: number
  }>({ opId: '', onlyAbnormal: false, page: 1 })

  const onlyAbnormal =
    viewFilter.opId === activeOpId ? viewFilter.onlyAbnormal : false
  const page = viewFilter.opId === activeOpId ? viewFilter.page : 1

  const setOnlyAbnormal = (next: boolean) => {
    setViewFilter({ opId: activeOpId, onlyAbnormal: next, page: 1 })
  }
  const setPage = (nextPage: number) => {
    setViewFilter({ opId: activeOpId, onlyAbnormal, page: nextPage })
  }

  const [reloadTick, setReloadTick] = useState(0)
  const [itemsState, setItemsState] =
    useState<ItemsFetchState>(INITIAL_ITEMS_STATE)

  const [eventsExpandedOpId, setEventsExpandedOpId] = useState<string | null>(
    null,
  )
  const eventsExpanded = eventsExpandedOpId === activeOpId && activeOpId !== ''
  const [batchScopeExpandedOpId, setBatchScopeExpandedOpId] = useState<
    string | null
  >(null)
  const batchScopeExpanded =
    batchScopeExpandedOpId === activeOpId && activeOpId !== ''
  const [eventsState, setEventsState] = useState<{
    scopeKey: string
    opId: string
    settledKey: string
    events: readonly AdminOperationEvent[]
    error: string | null
  }>({ scopeKey: '', opId: '', settledKey: '', events: [], error: null })

  const [confirmCancelOpId, setConfirmCancelOpId] = useState<string | null>(
    null,
  )
  const confirmCancelOpen = Boolean(
    open &&
      activeOp &&
      !isAdminOperationTerminal(activeOp.status) &&
      confirmCancelOpId === activeOpId,
  )
  const [cancelling, setCancelling] = useState(false)

  // 打开抽屉并查看某个操作时自动标记已读
  useEffect(() => {
    if (open && activeOpId && unreadIds?.has(activeOpId)) {
      onMarkRead?.(activeOpId)
    }
  }, [open, activeOpId, unreadIds, onMarkRead])

  const queryScopeKey = `${session.sessionEpoch}|${activeOpId}|${page}|${onlyAbnormal ? '1' : '0'}`
  const itemsFetchKey = `${queryScopeKey}|${activeRevision}|${reloadTick}`
  const canLoadItems =
    open &&
    session.authenticated &&
    Boolean(activeOpId) &&
    isBatchJob &&
    typeof dataSource.listAdminOperationItems === 'function'

  const latestItemsParamsRef = useRef({
    canLoadItems,
    activeOpId,
    queryScopeKey,
    itemsFetchKey,
    activeRevision,
    reloadTick,
    page,
    onlyAbnormal,
    dataSource,
  })
  useLayoutEffect(() => {
    latestItemsParamsRef.current = {
      canLoadItems,
      activeOpId,
      queryScopeKey,
      itemsFetchKey,
      activeRevision,
      reloadTick,
      page,
      onlyAbnormal,
      dataSource,
    }
  })

  const itemsCtrlRef = useRef<{
    scopeKey: string
    controller: AbortController | null
    inFlight: boolean
    lastDispatchedKey: string
    lastReloadTick: number
    pendingRefresh: boolean
    throttleTimer: ReturnType<typeof setTimeout> | null
  }>({
    scopeKey: '',
    controller: null,
    inFlight: false,
    lastDispatchedKey: '',
    lastReloadTick: 0,
    pendingRefresh: false,
    throttleTimer: null,
  })

  const dispatchItemsFetch = useCallback((initialScopeKey: string) => {
    const runFetch = (targetScopeKey: string) => {
      const p = latestItemsParamsRef.current
      const ctrl = itemsCtrlRef.current
      if (
        !p.canLoadItems ||
        !p.dataSource.listAdminOperationItems ||
        ctrl.scopeKey !== targetScopeKey
      ) {
        return
      }
      if (ctrl.inFlight) {
        // 同 scope 请求仍在途时绝不 abort，记录待补采标志待落定后节流刷新
        ctrl.pendingRefresh = true
        return
      }

      const controller = new AbortController()
      const targetOpId = p.activeOpId
      const targetFetchKey = p.itemsFetchKey
      ctrl.controller = controller
      ctrl.inFlight = true
      ctrl.pendingRefresh = false
      ctrl.lastDispatchedKey = targetFetchKey
      ctrl.lastReloadTick = p.reloadTick

      void p.dataSource
        .listAdminOperationItems(
          targetOpId,
          {
            page: p.page,
            pageSize: ITEMS_PAGE_SIZE,
            onlyAbnormal: p.onlyAbnormal,
          },
          controller.signal,
        )
        .then((res) => {
          if (
            controller.signal.aborted ||
            itemsCtrlRef.current.scopeKey !== targetScopeKey
          ) {
            return
          }
          setItemsState((prev) => {
            if (
              prev.scopeKey === targetScopeKey &&
              prev.revision > res.revision &&
              prev.items.length > 0
            ) {
              return {
                ...prev,
                settledScopeKey: targetScopeKey,
                settledFetchKey: targetFetchKey,
              }
            }
            return {
              scopeKey: targetScopeKey,
              settledScopeKey: targetScopeKey,
              settledFetchKey: targetFetchKey,
              operationId: targetOpId,
              items: res.items,
              total: res.total,
              counts: res.counts,
              revision: res.revision,
              error: null,
            }
          })
        })
        .catch((err) => {
          if (
            controller.signal.aborted ||
            isAbortError(err) ||
            itemsCtrlRef.current.scopeKey !== targetScopeKey
          ) {
            return
          }
          const msg =
            err instanceof Error && err.message.trim()
              ? maskEmbeddedCredentials(err.message.trim())
              : '读取批次逐项明细失败，请重试。'
          setItemsState((prev) => ({
            ...prev,
            scopeKey: targetScopeKey,
            settledScopeKey: targetScopeKey,
            settledFetchKey: targetFetchKey,
            operationId: targetOpId,
            items: prev.scopeKey === targetScopeKey ? prev.items : [],
            total: prev.scopeKey === targetScopeKey ? prev.total : 0,
            error: msg,
          }))
        })
        .finally(() => {
          const c = itemsCtrlRef.current
          if (c.controller !== controller) return
          c.controller = null
          c.inFlight = false
          if (
            c.pendingRefresh &&
            c.scopeKey === targetScopeKey &&
            latestItemsParamsRef.current.canLoadItems
          ) {
            c.pendingRefresh = false
            if (c.throttleTimer !== null) {
              clearTimeout(c.throttleTimer)
            }
            c.throttleTimer = setTimeout(() => {
              c.throttleTimer = null
              runFetch(targetScopeKey)
            }, ITEMS_BACKGROUND_REFRESH_DELAY_MS)
          }
        })
    }

    runFetch(initialScopeKey)
  }, [])

  // 仅当 queryScopeKey（会话/批次/页码/异常过滤）变化、抽屉关闭或卸载时中止在途明细请求
  useEffect(() => {
    const ctrl = itemsCtrlRef.current
    if (ctrl.throttleTimer !== null) {
      clearTimeout(ctrl.throttleTimer)
      ctrl.throttleTimer = null
    }
    if (ctrl.controller) {
      ctrl.controller.abort()
      ctrl.controller = null
    }
    ctrl.inFlight = false
    ctrl.pendingRefresh = false
    ctrl.lastDispatchedKey = ''

    if (!canLoadItems || !dataSource.listAdminOperationItems) {
      ctrl.scopeKey = ''
      return
    }

    ctrl.scopeKey = queryScopeKey
    dispatchItemsFetch(queryScopeKey)

    return () => {
      if (ctrl.throttleTimer !== null) {
        clearTimeout(ctrl.throttleTimer)
        ctrl.throttleTimer = null
      }
      if (ctrl.controller) {
        ctrl.controller.abort()
        ctrl.controller = null
      }
      ctrl.inFlight = false
      ctrl.pendingRefresh = false
      ctrl.scopeKey = ''
    }
  }, [canLoadItems, queryScopeKey, dataSource, dispatchItemsFetch])

  // 同 queryScopeKey 下 activeRevision 递增或手动刷新：绝不中止在途慢查询，待完成后节流补采
  useEffect(() => {
    if (!canLoadItems) return
    const ctrl = itemsCtrlRef.current
    if (ctrl.scopeKey !== queryScopeKey) return
    if (ctrl.lastDispatchedKey === itemsFetchKey) return

    const isManualReload = reloadTick !== ctrl.lastReloadTick
    if (ctrl.inFlight) {
      ctrl.pendingRefresh = true
      return
    }
    if (isManualReload) {
      if (ctrl.throttleTimer !== null) {
        clearTimeout(ctrl.throttleTimer)
        ctrl.throttleTimer = null
      }
      dispatchItemsFetch(queryScopeKey)
      return
    }
    if (ctrl.throttleTimer !== null) return
    ctrl.throttleTimer = setTimeout(() => {
      ctrl.throttleTimer = null
      dispatchItemsFetch(queryScopeKey)
    }, ITEMS_BACKGROUND_REFRESH_DELAY_MS)
  }, [
    canLoadItems,
    queryScopeKey,
    itemsFetchKey,
    activeRevision,
    reloadTick,
    dispatchItemsFetch,
  ])

  // 非批次操作（同步变更 / 安全事件）打开时自动拉取详情以补齐最新 diff、scope 与阶段事件；批次操作按需展开加载
  const shouldFetchDetail = Boolean(activeOpId) && (!isBatchJob || eventsExpanded)
  const eventsScopeKey = `${session.sessionEpoch}|${activeOpId}|${shouldFetchDetail ? '1' : '0'}`
  const eventsFetchKey = `${eventsScopeKey}|${activeRevision}|${reloadTick}`
  const canLoadEvents =
    open &&
    shouldFetchDetail &&
    session.authenticated &&
    Boolean(activeOpId) &&
    typeof dataSource.getAdminOperationDetail === 'function'

  const latestEventsParamsRef = useRef({
    canLoadEvents,
    sessionEpoch: session.sessionEpoch,
    activeOpId,
    eventsScopeKey,
    eventsFetchKey,
    reloadTick,
    dataSource,
    onOperationUpdated,
  })
  useLayoutEffect(() => {
    latestEventsParamsRef.current = {
      canLoadEvents,
      sessionEpoch: session.sessionEpoch,
      activeOpId,
      eventsScopeKey,
      eventsFetchKey,
      reloadTick,
      dataSource,
      onOperationUpdated,
    }
  })

  const eventsCtrlRef = useRef<{
    scopeKey: string
    controller: AbortController | null
    inFlight: boolean
    lastDispatchedKey: string
    lastReloadTick: number
    pendingRefresh: boolean
    throttleTimer: ReturnType<typeof setTimeout> | null
  }>({
    scopeKey: '',
    controller: null,
    inFlight: false,
    lastDispatchedKey: '',
    lastReloadTick: 0,
    pendingRefresh: false,
    throttleTimer: null,
  })

  const dispatchEventsFetch = useCallback((initialScopeKey: string) => {
    const runFetch = (targetScopeKey: string) => {
      const p = latestEventsParamsRef.current
      const ctrl = eventsCtrlRef.current
      if (
        !p.canLoadEvents ||
        !p.dataSource.getAdminOperationDetail ||
        ctrl.scopeKey !== targetScopeKey
      ) {
        return
      }
      if (ctrl.inFlight) {
        ctrl.pendingRefresh = true
        return
      }

      const controller = new AbortController()
      const targetOpId = p.activeOpId
      const targetEpoch = p.sessionEpoch
      const targetKey = p.eventsFetchKey
      ctrl.controller = controller
      ctrl.inFlight = true
      ctrl.pendingRefresh = false
      ctrl.lastDispatchedKey = targetKey
      ctrl.lastReloadTick = p.reloadTick

      void p.dataSource
        .getAdminOperationDetail(targetOpId, controller.signal)
        .then((res) => {
          if (
            controller.signal.aborted ||
            eventsCtrlRef.current.scopeKey !== targetScopeKey
          ) {
            return
          }
          setEventsState({
            scopeKey: targetScopeKey,
            opId: targetOpId,
            settledKey: targetKey,
            events: res.events,
            error: null,
          })
          setDetailOverlay({
            epoch: targetEpoch,
            opId: targetOpId,
            header: res.operation,
          })
          setInternalClockMs(Date.now())
          latestEventsParamsRef.current.onOperationUpdated?.(res.operation)
        })
        .catch((err) => {
          if (
            controller.signal.aborted ||
            isAbortError(err) ||
            eventsCtrlRef.current.scopeKey !== targetScopeKey
          ) {
            return
          }
          const msg =
            err instanceof Error && err.message.trim()
              ? maskEmbeddedCredentials(err.message.trim())
              : '读取阶段事件失败，请稍后重试。'
          setEventsState((prev) => ({
            scopeKey: targetScopeKey,
            opId: targetOpId,
            settledKey: targetKey,
            events: prev.scopeKey === targetScopeKey ? prev.events : [],
            error: msg,
          }))
        })
        .finally(() => {
          const c = eventsCtrlRef.current
          if (c.controller !== controller) return
          c.controller = null
          c.inFlight = false
          if (
            c.pendingRefresh &&
            c.scopeKey === targetScopeKey &&
            latestEventsParamsRef.current.canLoadEvents
          ) {
            c.pendingRefresh = false
            if (c.throttleTimer !== null) {
              clearTimeout(c.throttleTimer)
            }
            c.throttleTimer = setTimeout(() => {
              c.throttleTimer = null
              runFetch(targetScopeKey)
            }, ITEMS_BACKGROUND_REFRESH_DELAY_MS)
          }
        })
    }

    runFetch(initialScopeKey)
  }, [])

  // 渐进式披露：仅在展开/切批次/关抽屉时重置并中止旧事件请求，绝不因 revision 跳变打断在途请求
  useEffect(() => {
    const ctrl = eventsCtrlRef.current
    if (ctrl.throttleTimer !== null) {
      clearTimeout(ctrl.throttleTimer)
      ctrl.throttleTimer = null
    }
    if (ctrl.controller) {
      ctrl.controller.abort()
      ctrl.controller = null
    }
    ctrl.inFlight = false
    ctrl.pendingRefresh = false
    ctrl.lastDispatchedKey = ''

    if (!canLoadEvents || !dataSource.getAdminOperationDetail) {
      ctrl.scopeKey = ''
      return
    }

    ctrl.scopeKey = eventsScopeKey
    dispatchEventsFetch(eventsScopeKey)

    return () => {
      if (ctrl.throttleTimer !== null) {
        clearTimeout(ctrl.throttleTimer)
        ctrl.throttleTimer = null
      }
      if (ctrl.controller) {
        ctrl.controller.abort()
        ctrl.controller = null
      }
      ctrl.inFlight = false
      ctrl.pendingRefresh = false
      ctrl.scopeKey = ''
    }
  }, [canLoadEvents, eventsScopeKey, dataSource, dispatchEventsFetch])

  useEffect(() => {
    if (!canLoadEvents) return
    const ctrl = eventsCtrlRef.current
    if (ctrl.scopeKey !== eventsScopeKey) return
    if (ctrl.lastDispatchedKey === eventsFetchKey) return

    const isManualReload = reloadTick !== ctrl.lastReloadTick
    if (ctrl.inFlight) {
      ctrl.pendingRefresh = true
      return
    }
    if (isManualReload) {
      if (ctrl.throttleTimer !== null) {
        clearTimeout(ctrl.throttleTimer)
        ctrl.throttleTimer = null
      }
      dispatchEventsFetch(eventsScopeKey)
      return
    }
    if (ctrl.throttleTimer !== null) return
    ctrl.throttleTimer = setTimeout(() => {
      ctrl.throttleTimer = null
      dispatchEventsFetch(eventsScopeKey)
    }, ITEMS_BACKGROUND_REFRESH_DELAY_MS)
  }, [
    canLoadEvents,
    eventsScopeKey,
    eventsFetchKey,
    activeRevision,
    reloadTick,
    dispatchEventsFetch,
  ])

  const handleConfirmCancel = useCallback(async () => {
    if (
      !activeOp ||
      cancelling ||
      typeof dataSource.cancelAdminOperation !== 'function'
    ) {
      return
    }
    setCancelling(true)
    try {
      const res = await dataSource.cancelAdminOperation(activeOp.operationId)
      setConfirmCancelOpId(null)
      onOperationUpdated?.(res.operation)
      setReloadTick((t) => t + 1)
      if (res.operation.status === 'cancelled') {
        toast.success('该批次任务已停止')
      } else {
        toast.info('已发送停止请求，正在等待执行中的目标落定')
      }
    } catch (err) {
      setConfirmCancelOpId(null)
      const msg =
        err instanceof Error && err.message.trim()
          ? maskEmbeddedCredentials(err.message.trim())
          : '停止任务请求失败，请刷新确认当前状态。'
      toast.error(msg)
    } finally {
      setCancelling(false)
    }
  }, [activeOp, cancelling, dataSource, onOperationUpdated])

  const showViewAllTaskLogs =
    Boolean(onViewAllTaskLogs) &&
    Boolean(activeOpId) &&
    canTriggerConsoleHandoff('J05')

  const drawerTitle =
    mode === 'single'
      ? resolvedOp?.kind === 'security_event'
        ? '安全事件详情'
        : resolvedOp?.kind === 'batch_job'
          ? '批量作业详情'
          : '操作审计详情'
      : '批量作业进度'

  const drawerDescription =
    mode === 'single' && !isBatchJob
      ? '记录管理员同步操作与安全事件脱敏快照，敏感凭据仅保留变更标记。'
      : '关闭本抽屉不会停止后台任务，刷新页面后仍会自动重连并查看执行结果。'

  const diffEntries = useMemo(
    () => buildDiffDisplayEntries(resolvedOp?.diff),
    [resolvedOp?.diff],
  )
  const scopeEntries = useMemo(
    () => buildScopeDisplayEntries(resolvedOp?.scope),
    [resolvedOp?.scope],
  )
  const targetDeleted = resolvedOp
    ? isTargetDeletedOperation(resolvedOp)
    : false
  const isUnauthenticatedSecurity =
    resolvedOp?.actorType === 'unauthenticated_security' ||
    resolvedOp?.kind === 'security_event'

  // 严格区分首次加载/切页/切批次阻塞（isScopeSwitching）与后台 revision 增量刷新（isBackgroundRefreshing）
  const isScopeSwitching =
    canLoadItems && itemsState.settledScopeKey !== queryScopeKey
  const isBackgroundRefreshing =
    canLoadItems &&
    !isScopeSwitching &&
    itemsState.settledFetchKey !== itemsFetchKey
  const isItemsBusy = isScopeSwitching || isBackgroundRefreshing
  const isEventsLoading =
    canLoadEvents && eventsState.settledKey !== eventsFetchKey

  // 合并展示最新守恒计数（取 operation header 与 items 接口较高 revision 的 counts）
  const displayCounts: AdminOperationCounts | null = resolvedOp
    ? itemsState.operationId === resolvedOp.operationId &&
      itemsState.counts !== null &&
      itemsState.revision >= resolvedOp.revision
      ? itemsState.counts
      : resolvedOp.counts
    : null

  const isCurrentActive = resolvedOp
    ? isAdminOperationActive(resolvedOp.status)
    : false
  const isCancelRequested = Boolean(
    resolvedOp &&
      (resolvedOp.cancelRequested || resolvedOp.status === 'cancel_requested'),
  )
  const showStopButton = Boolean(
    resolvedOp &&
      resolvedOp.canCancel &&
      !isAdminOperationTerminal(resolvedOp.status) &&
      typeof dataSource.cancelAdminOperation === 'function',
  )

  const currentItems =
    itemsState.scopeKey === queryScopeKey ? itemsState.items : []
  const currentItemsTotal =
    itemsState.scopeKey === queryScopeKey ? itemsState.total : 0
  const currentItemsError =
    itemsState.scopeKey === queryScopeKey ? itemsState.error : null
  const currentEvents =
    eventsState.scopeKey === eventsScopeKey ? eventsState.events : []
  const currentEventsError =
    eventsState.scopeKey === eventsScopeKey ? eventsState.error : null

  return (
    <>
      <Dialog open={open} onOpenChange={onOpenChange}>
        <DialogContent
          side={isMobile ? 'bottom' : 'right'}
          aria-label={drawerTitle}
          className={cn(
            'p-0',
            !isMobile && 'w-[min(680px,100vw)]',
            isMobile && 'max-h-[88dvh]',
          )}
        >
          {/* 顶栏 */}
          <div className="shrink-0 space-y-2.5 border-b border-[var(--border)] px-5 py-4 pr-12">
            <div className="flex items-start justify-between gap-2">
              <div className="min-w-0 flex-1">
                <div className="flex items-center gap-2">
                  <DialogTitle>{drawerTitle}</DialogTitle>
                  {operations.length > 1 && (
                    <span className="inline-flex h-5 items-center rounded-md bg-[var(--elevated)] px-1.5 text-[11.5px] font-medium text-[var(--muted-foreground)] num-tabular">
                      共 {operations.length} 批
                    </span>
                  )}
                  {operations.length === 1 && mode === 'batch' && (
                    <span className="inline-flex h-5 items-center rounded-md bg-[var(--elevated)] px-1.5 text-[11.5px] font-medium text-[var(--muted-foreground)] num-tabular">
                      共 1 批
                    </span>
                  )}
                </div>
                <DialogDescription className="mt-0.5 text-[12px]">
                  {drawerDescription}
                </DialogDescription>
              </div>
              <Button
                variant="outline"
                size="sm"
                aria-label="刷新操作状态"
                onClick={() => {
                  setInternalClockMs(Date.now())
                  setReloadTick((t) => t + 1)
                  void onRefreshOperations?.()
                }}
                className="h-7 shrink-0 gap-1 px-2 text-[12px]"
              >
                <RefreshCw
                  className={cn(
                    'size-3.5',
                    (isItemsBusy || isEventsLoading) && 'animate-spin',
                  )}
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
                <span>刷新</span>
              </Button>
            </div>

            {pollError && (
              <div
                role="alert"
                className="flex items-center justify-between gap-2 rounded-lg border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)] px-3 py-2 text-[12px] text-[var(--foreground)]"
              >
                <span className="flex min-w-0 items-center gap-1.5">
                  <AlertTriangle
                    className="size-3.5 shrink-0 text-[var(--status-limited)]"
                    aria-hidden="true"
                  />
                  <span className="min-w-0 break-words">
                    作业进度同步异常：{pollError}
                  </span>
                </span>
                {onRefreshOperations && (
                  <Button
                    variant="outline"
                    size="sm"
                    onClick={() => {
                      setReloadTick((t) => t + 1)
                      void onRefreshOperations()
                    }}
                    className="h-6 shrink-0 px-2 text-[11.5px]"
                  >
                    重试
                  </Button>
                )}
              </div>
            )}

            {/* 多并发批次切换条（使用 role="group" + aria-pressed，避免缺 tabpanel 的不完整 tablist） */}
            {operations.length > 1 && (
              <div
                role="group"
                aria-label="切换并发批次"
                className="console-scroll flex items-center gap-1.5 overflow-x-auto pb-0.5"
              >
                {operations.map((op) => {
                  const selected = op.operationId === activeOpId
                  const opActive = isAdminOperationActive(op.status)
                  const isUnread = Boolean(unreadIds?.has(op.operationId))
                  const done = computeCompletedCount(op.counts)
                  return (
                    <button
                      key={op.operationId}
                      type="button"
                      aria-pressed={selected}
                      onClick={() => {
                        onSelectOperation(op.operationId)
                        onMarkRead?.(op.operationId)
                      }}
                      className={cn(
                        'inline-flex shrink-0 cursor-pointer items-center gap-1.5 rounded-lg border px-2.5 py-1.5 text-[12px] transition-colors outline-none focus-visible:ring-2 focus-visible:ring-[var(--focus-ring)]',
                        selected
                          ? 'border-[var(--primary)] bg-[var(--primary-soft)] font-medium text-[var(--primary-text)]'
                          : 'border-[var(--border)] bg-[var(--card)] text-[var(--foreground)] hover:bg-[var(--elevated)]',
                      )}
                    >
                      {opActive ? (
                        <Loader2
                          className="size-3 shrink-0 animate-spin text-[var(--primary-text)]"
                          aria-hidden="true"
                        />
                      ) : op.status === 'succeeded' ? (
                        <CheckCircle2
                          className="size-3 shrink-0 text-[var(--status-normal)]"
                          aria-hidden="true"
                        />
                      ) : op.status === 'failed' || op.status === 'rejected' ? (
                        <XCircle
                          className="size-3 shrink-0 text-[var(--status-abnormal)]"
                          aria-hidden="true"
                        />
                      ) : (
                        <Clock
                          className="size-3 shrink-0 text-[var(--status-limited)]"
                          aria-hidden="true"
                        />
                      )}
                      <span>{formatAdminActionLabel(op.action, op.module)}</span>
                      {op.kind === 'batch_job' && (
                        <span className="text-[11px] text-[var(--muted-foreground)] num-tabular">
                          {done}/{op.counts.total}
                        </span>
                      )}
                      {isUnread && (
                        <span
                          aria-label="未读完成提示"
                          className="inline-block size-1.5 rounded-full bg-[var(--primary)]"
                        />
                      )}
                    </button>
                  )
                })}
              </div>
            )}
          </div>

          {/* 正文滚动区 */}
          <div className="console-scroll min-h-0 flex-1 overflow-y-auto px-5 py-4">
            {!resolvedOp || !displayCounts ? (
              <EmptyState
                variant="table"
                tone="neutral"
                title={mode === 'single' ? '暂无操作详情' : '暂无账号批量作业'}
                description={
                  mode === 'single'
                    ? '请从任务日志列表选择一条操作记录查看完整审计快照。'
                    : '通过「按筛选执行」、底部勾选浮栏或单账号菜单发起批量操作后，可在此实时追踪执行进度。'
                }
              />
            ) : !isBatchJob ? (
              /* 单次同步操作 / 未认证安全事件详情视图（不展示空批次表格） */
              <div className="space-y-4">
                {resolvedOp.status === 'uncertain' && (
                  <div
                    role="alert"
                    className="flex items-start gap-2.5 rounded-xl border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)] px-3.5 py-2.5 text-[12.5px] leading-relaxed text-[var(--foreground)]"
                  >
                    <AlertTriangle
                      className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
                      strokeWidth={1.75}
                      aria-hidden="true"
                    />
                    <div className="min-w-0 space-y-0.5">
                      <p className="font-semibold text-[var(--status-limited)]">
                        操作结果待核对
                      </p>
                      <p>
                        操作可能已生效但状态待核对，请核查目标现状后再决定，切勿盲目重试。
                      </p>
                    </div>
                  </div>
                )}

                {resolvedOp.status === 'interrupted' && (
                  <div
                    role="note"
                    className="flex items-start gap-2.5 rounded-xl border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/60 px-3.5 py-2.5 text-[12.5px] leading-relaxed text-[var(--foreground)]"
                  >
                    <AlertTriangle
                      className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
                      strokeWidth={1.75}
                      aria-hidden="true"
                    />
                    <span>
                      该操作在服务重启时中断，系统不会自动重放破坏性动作，请核查目标当前状态。
                    </span>
                  </div>
                )}

                {/* 操作元信息摘要 */}
                <section
                  aria-label="操作元信息"
                  className="space-y-3 rounded-xl border border-[var(--border)] bg-[var(--canvas)]/60 p-3.5"
                >
                  <div className="flex flex-wrap items-start justify-between gap-2">
                    <div className="min-w-0 flex-1 space-y-1.5">
                      <div className="flex flex-wrap items-center gap-2">
                        <span className="inline-flex h-5 items-center rounded-md bg-[var(--elevated)] px-1.5 text-[11px] font-medium text-[var(--muted-foreground)]">
                          {formatAdminModuleLabel(resolvedOp.module)}
                        </span>
                        <span className="text-[14px] font-semibold text-[var(--foreground)]">
                          {formatAdminActionLabel(
                            resolvedOp.action,
                            resolvedOp.module,
                          )}
                        </span>
                        <span
                          className={cn(
                            'inline-flex h-5 items-center gap-1 rounded-md border px-2 text-[11px] font-medium',
                            operationStatusBadgeClass(resolvedOp.status),
                          )}
                        >
                          {isCurrentActive && (
                            <Loader2
                              className="size-3 animate-spin"
                              aria-hidden="true"
                            />
                          )}
                          <span>
                            {formatAdminOperationStatusLabel(resolvedOp.status)}
                          </span>
                        </span>
                        <span
                          className={cn(
                            'inline-flex h-5 items-center gap-1 rounded-md border px-2 text-[11px] font-medium',
                            isUnauthenticatedSecurity
                              ? 'border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] text-[var(--status-abnormal)]'
                              : 'border-[var(--border)] bg-[var(--card)] text-[var(--muted-foreground)]',
                          )}
                        >
                          {isUnauthenticatedSecurity ? (
                            <ShieldAlert
                              className="size-3 shrink-0"
                              strokeWidth={1.75}
                              aria-hidden="true"
                            />
                          ) : (
                            <UserCheck
                              className="size-3 shrink-0"
                              strokeWidth={1.75}
                              aria-hidden="true"
                            />
                          )}
                          <span>
                            {formatAdminActorTypeLabel(resolvedOp.actorType)}
                          </span>
                        </span>
                      </div>

                      {resolvedOp.summary && (
                        <p className="text-[12.5px] leading-relaxed text-[var(--muted-foreground)] break-words">
                          {resolvedOp.summary}
                        </p>
                      )}
                    </div>
                  </div>

                  <dl className="grid grid-cols-1 gap-x-4 gap-y-2.5 border-t border-[var(--border)] pt-3 text-[12px] sm:grid-cols-2">
                    <div className="min-w-0">
                      <dt className="text-[11px] text-[var(--muted-foreground)]">
                        操作 ID
                      </dt>
                      <dd className="mt-0.5 flex items-center gap-1 text-[var(--foreground)]">
                        <span className="font-mono-tech truncate text-[12px]">
                          {resolvedOp.operationId}
                        </span>
                        <CopyIconButton
                          value={resolvedOp.operationId}
                          label="复制操作 ID"
                          copiedText="已复制操作 ID"
                        />
                      </dd>
                    </div>

                    <div className="min-w-0">
                      <dt className="text-[11px] text-[var(--muted-foreground)]">
                        可信来源 IP / 身份
                      </dt>
                      <dd className="mt-0.5 flex flex-wrap items-center gap-1.5 text-[var(--foreground)]">
                        <span className="font-mono-tech text-[12px]">
                          {resolvedOp.sourceIp || '—'}
                        </span>
                        {resolvedOp.actorId &&
                          resolvedOp.actorId !== 'admin' && (
                            <span className="text-[11.5px] text-[var(--muted-foreground)]">
                              （{resolvedOp.actorId}）
                            </span>
                          )}
                      </dd>
                    </div>

                    <div className="min-w-0 sm:col-span-2">
                      <dt className="text-[11px] text-[var(--muted-foreground)]">
                        目标对象快照（
                        {formatAdminTargetTypeLabel(resolvedOp.targetType)}）
                      </dt>
                      <dd className="mt-0.5 flex min-w-0 flex-wrap items-center gap-1.5 text-[var(--foreground)]">
                        <span className="min-w-0 break-all font-medium">
                          {resolvedOp.targetLabel || resolvedOp.targetId || '—'}
                        </span>
                        {resolvedOp.targetId &&
                          resolvedOp.targetId !== resolvedOp.targetLabel && (
                            <code className="font-mono-tech min-w-0 break-all rounded bg-[var(--elevated)] px-1.5 py-0.5 text-[11px] text-[var(--muted-foreground)]">
                              {resolvedOp.targetId}
                            </code>
                          )}
                        {targetDeleted && (
                          <span className="inline-flex h-5 items-center rounded-md border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)] px-1.5 text-[11px] font-medium text-[var(--status-limited)]">
                            目标已删除（历史快照）
                          </span>
                        )}
                      </dd>
                    </div>

                    <div className="min-w-0">
                      <dt className="text-[11px] text-[var(--muted-foreground)]">
                        创建时间
                      </dt>
                      <dd className="mt-0.5 text-[var(--foreground)] num-tabular">
                        {formatMsUtc8(resolvedOp.createdAtMs)}
                      </dd>
                    </div>

                    <div className="min-w-0">
                      <dt className="text-[11px] text-[var(--muted-foreground)]">
                        {resolvedOp.finishedAtMs ? '结束时间' : '更新时间'}
                      </dt>
                      <dd className="mt-0.5 text-[var(--foreground)] num-tabular">
                        {formatMsUtc8(
                          resolvedOp.finishedAtMs || resolvedOp.updatedAtMs,
                        )}
                      </dd>
                    </div>

                    {resolvedOp.startedAtMs ? (
                      <div className="min-w-0">
                        <dt className="text-[11px] text-[var(--muted-foreground)]">
                          开始时间
                        </dt>
                        <dd className="mt-0.5 text-[var(--foreground)] num-tabular">
                          {formatMsUtc8(resolvedOp.startedAtMs)}
                        </dd>
                      </div>
                    ) : null}

                    <div className="min-w-0">
                      <dt className="text-[11px] text-[var(--muted-foreground)]">
                        耗时
                      </dt>
                      <dd className="mt-0.5 text-[var(--foreground)] num-tabular">
                        {formatAdminOperationDuration(resolvedOp, effectiveNowMs)}
                      </dd>
                    </div>

                    {resolvedOp.reasonCode ? (
                      <div className="min-w-0 sm:col-span-2">
                        <dt className="text-[11px] text-[var(--muted-foreground)]">
                          结果说明 / 原因码
                        </dt>
                        <dd className="mt-0.5 flex min-w-0 flex-wrap items-center gap-1.5 text-[var(--foreground)]">
                          <span className="min-w-0 break-words">
                            {formatAccountJobReasonLabel(resolvedOp.reasonCode)}
                          </span>
                          <code className="font-mono-tech min-w-0 break-all rounded bg-[var(--elevated)] px-1.5 py-0.5 text-[11px] text-[var(--muted-foreground)]">
                            {resolvedOp.reasonCode}
                          </code>
                        </dd>
                      </div>
                    ) : null}
                  </dl>
                </section>

                {/* 脱敏前后差异展示区 */}
                <section
                  aria-label="脱敏变更差异"
                  className="space-y-2 rounded-xl border border-[var(--border)] bg-[var(--card)] p-3.5"
                >
                  <div className="flex items-center justify-between gap-2">
                    <h3 className="text-[13px] font-semibold text-[var(--foreground)]">
                      变更差异（已脱敏）
                    </h3>
                    {diffEntries.length > 0 && (
                      <span className="text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                        共 {diffEntries.length} 项字段
                      </span>
                    )}
                  </div>

                  {diffEntries.length === 0 ? (
                    <p className="text-[12px] text-[var(--muted-foreground)]">
                      本次操作未产生字段级前后差异记录。
                    </p>
                  ) : (
                    <div className="divide-y divide-[var(--border)] rounded-lg border border-[var(--border)] bg-[var(--canvas)]/40">
                      {diffEntries.map((entry) => (
                        <div
                          key={entry.key}
                          data-diff-field={entry.key}
                          className="space-y-1.5 px-3 py-2.5 text-[12px]"
                        >
                          <div className="flex flex-wrap items-center justify-between gap-2">
                            <span className="font-medium text-[var(--foreground)]">
                              {entry.label}
                            </span>
                            {entry.kind === 'redacted' && (
                              <span className="inline-flex items-center gap-1 rounded-md border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)] px-2 py-0.5 text-[11px] font-medium text-[var(--status-limited)]">
                                <Lock
                                  className="size-3 shrink-0"
                                  strokeWidth={1.75}
                                  aria-hidden="true"
                                />
                                <span>已更改（脱敏保护）</span>
                              </span>
                            )}
                          </div>

                          {entry.kind === 'before_after' && (
                            <div className="grid grid-cols-1 gap-2 sm:grid-cols-2">
                              <div className="rounded-md border border-[var(--border)] bg-[var(--card)] px-2.5 py-1.5">
                                <div className="text-[10.5px] text-[var(--muted-foreground)]">
                                  变更前
                                </div>
                                <div className="mt-0.5 break-words text-[12px] text-[var(--muted-foreground)]">
                                  {entry.before}
                                </div>
                              </div>
                              <div className="rounded-md border border-[var(--primary-soft-border)] bg-[var(--primary-soft)]/35 px-2.5 py-1.5">
                                <div className="text-[10.5px] text-[var(--primary-text)]">
                                  变更后
                                </div>
                                <div className="mt-0.5 break-words text-[12px] font-medium text-[var(--foreground)]">
                                  {entry.after}
                                </div>
                              </div>
                            </div>
                          )}

                          {entry.kind === 'summary' && (
                            <div className="break-words text-[12px] text-[var(--muted-foreground)]">
                              {entry.value}
                            </div>
                          )}
                        </div>
                      ))}
                    </div>
                  )}
                </section>

                {/* 作用域 / 上下文摘要 */}
                {scopeEntries.length > 0 && (
                  <section
                    aria-label="作用域与上下文摘要"
                    className="space-y-2 rounded-xl border border-[var(--border)] bg-[var(--card)] p-3.5"
                  >
                    <h3 className="text-[13px] font-semibold text-[var(--foreground)]">
                      作用域与上下文
                    </h3>
                    <dl className="grid grid-cols-1 gap-x-4 gap-y-2 text-[12px] sm:grid-cols-2">
                      {scopeEntries.map((item) => (
                        <div key={item.key} className="min-w-0">
                          <dt className="text-[11px] text-[var(--muted-foreground)]">
                            {item.label}
                          </dt>
                          <dd className="mt-0.5 break-words text-[var(--foreground)]">
                            {item.value}
                          </dd>
                        </div>
                      ))}
                    </dl>
                  </section>
                )}

                {/* 渐进式披露：阶段事件（单操作自动预取，可展开浏览） */}
                {typeof dataSource.getAdminOperationDetail === 'function' && (
                  <section className="rounded-xl border border-[var(--border)] bg-[var(--card)]">
                    <button
                      type="button"
                      aria-expanded={eventsExpanded}
                      onClick={() =>
                        setEventsExpandedOpId((prev) =>
                          prev === activeOpId ? null : activeOpId,
                        )
                      }
                      className="flex w-full cursor-pointer items-center justify-between px-3.5 py-2.5 text-left text-[12.5px] font-medium text-[var(--foreground)] transition-colors hover:bg-[var(--elevated)]/50"
                    >
                      <span className="flex items-center gap-1.5">
                        <span>阶段事件与状态轨迹</span>
                        {currentEvents.length > 0 && (
                          <span className="inline-flex h-4 items-center rounded bg-[var(--elevated)] px-1.5 text-[11px] text-[var(--muted-foreground)] num-tabular">
                            {currentEvents.length}
                          </span>
                        )}
                      </span>
                      {eventsExpanded ? (
                        <ChevronDown
                          className="size-4 text-[var(--muted-foreground)]"
                          aria-hidden="true"
                        />
                      ) : (
                        <ChevronRight
                          className="size-4 text-[var(--muted-foreground)]"
                          aria-hidden="true"
                        />
                      )}
                    </button>
                    {eventsExpanded && (
                      <div className="border-t border-[var(--border)] px-3.5 py-2.5 text-[12px]">
                        {isEventsLoading && currentEvents.length === 0 ? (
                          <div className="flex items-center gap-2 py-2 text-[var(--muted-foreground)]">
                            <Loader2
                              className="size-3.5 animate-spin"
                              aria-hidden="true"
                            />
                            <span>加载阶段事件中…</span>
                          </div>
                        ) : currentEventsError ? (
                          <p className="text-[var(--status-abnormal)]">
                            {currentEventsError}
                          </p>
                        ) : currentEvents.length === 0 ? (
                          <p className="text-[var(--muted-foreground)]">
                            暂无阶段事件记录。
                          </p>
                        ) : (
                          <ul className="divide-y divide-[var(--border)]">
                            {currentEvents.map((ev) => (
                              <li
                                key={`${ev.operationId}:${ev.seqId}`}
                                className="flex items-start justify-between gap-3 py-1.5"
                              >
                                <span className="min-w-0 flex-1 text-[var(--foreground)] break-words">
                                  {ev.message || ev.eventType}
                                </span>
                                <span className="shrink-0 text-[11px] text-[var(--subtle-foreground)] num-tabular">
                                  {formatMsUtc8(ev.createdAtMs)}
                                </span>
                              </li>
                            ))}
                          </ul>
                        )}
                      </div>
                    )}
                  </section>
                )}
              </div>
            ) : (
              <div className="space-y-4">
                {resolvedOp.status === 'uncertain' && (
                  <div
                    role="alert"
                    className="flex items-start gap-2.5 rounded-xl border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)] px-3.5 py-2.5 text-[12.5px] leading-relaxed text-[var(--foreground)]"
                  >
                    <AlertTriangle
                      className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
                      strokeWidth={1.75}
                      aria-hidden="true"
                    />
                    <span>
                      操作可能已生效但状态待核对，请核查目标现状后再决定，切勿盲目重试。
                    </span>
                  </div>
                )}

                {resolvedOp.status === 'interrupted' && (
                  <div
                    role="alert"
                    className="flex items-start gap-2.5 rounded-xl border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/70 px-3.5 py-2.5 text-[12.5px] leading-relaxed text-[var(--foreground)]"
                  >
                    <AlertTriangle
                      className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
                      strokeWidth={1.75}
                      aria-hidden="true"
                    />
                    <div className="min-w-0 space-y-0.5">
                      <p className="font-semibold text-[var(--status-limited)]">
                        服务重启或维护导致批次中断
                      </p>
                      <p>
                        该批量作业在服务重启或维护排空时中断，系统不会自动续跑未完成目标，请先核查下方逐项结果后再决定是否重新发起。
                      </p>
                    </div>
                  </div>
                )}

                {/* 当前批次头信息 + 停止操作 */}
                <section className="space-y-3 rounded-xl border border-[var(--border)] bg-[var(--canvas)]/60 p-3.5">
                  <div className="flex flex-wrap items-start justify-between gap-2">
                    <div className="min-w-0 flex-1 space-y-1">
                      <div className="flex flex-wrap items-center gap-2">
                        <span className="text-[14px] font-semibold text-[var(--foreground)]">
                          {formatAdminActionLabel(
                            resolvedOp.action,
                            resolvedOp.module,
                          )}
                        </span>
                        <span className="inline-flex h-5 items-center rounded-md bg-[var(--elevated)] px-1.5 text-[11px] font-medium text-[var(--muted-foreground)]">
                          {formatScopeKindLabel(resolvedOp.scopeKind)}
                        </span>
                        <span
                          className={cn(
                            'inline-flex h-5 items-center gap-1 rounded-md border px-2 text-[11px] font-medium',
                            operationStatusBadgeClass(resolvedOp.status),
                          )}
                        >
                          {isCurrentActive && (
                            <Loader2
                              className="size-3 animate-spin"
                              aria-hidden="true"
                            />
                          )}
                          <span>
                            {formatAdminOperationStatusLabel(resolvedOp.status)}
                          </span>
                        </span>
                      </div>
                      <p className="min-w-0 text-[12.5px] text-[var(--muted-foreground)] break-words">
                        {resolvedOp.summary || resolvedOp.targetLabel}
                      </p>
                      {resolvedOp.reasonCode ? (
                        <div className="flex min-w-0 flex-wrap items-center gap-1.5 text-[12px] text-[var(--muted-foreground)]">
                          <span>结果说明：</span>
                          <span className="min-w-0 break-words font-medium text-[var(--foreground)]">
                            {formatAccountJobReasonLabel(resolvedOp.reasonCode)}
                          </span>
                          <code className="font-mono-tech min-w-0 break-all rounded bg-[var(--elevated)] px-1.5 py-0.5 text-[11px] text-[var(--muted-foreground)]">
                            {resolvedOp.reasonCode}
                          </code>
                        </div>
                      ) : null}
                      <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1 text-[11.5px] text-[var(--subtle-foreground)] num-tabular">
                        <span className="inline-flex min-w-0 items-center gap-1 font-mono-tech break-all">
                          ID: {resolvedOp.operationId}
                          <CopyIconButton
                            value={resolvedOp.operationId}
                            label="复制批次 ID"
                            copiedText="已复制批次 ID"
                          />
                        </span>
                        <span>创建：{formatMsUtc8(resolvedOp.createdAtMs)}</span>
                        {resolvedOp.finishedAtMs ? (
                          <span>
                            完成：{formatMsUtc8(resolvedOp.finishedAtMs)}
                          </span>
                        ) : (
                          <span>
                            更新：{formatMsUtc8(resolvedOp.updatedAtMs)}
                          </span>
                        )}
                        {resolvedOp.sourceIp && (
                          <span className="font-mono-tech min-w-0 break-all">
                            来源：{resolvedOp.sourceIp}
                          </span>
                        )}
                      </div>
                    </div>

                    {showStopButton && (
                      <Button
                        variant="destructive"
                        size="sm"
                        disabled={isCancelRequested || cancelling}
                        onClick={() => setConfirmCancelOpId(activeOpId)}
                        className="h-7 shrink-0 gap-1 px-2.5 text-[12px]"
                      >
                        {isCancelRequested || cancelling ? (
                          <Loader2
                            className="size-3.5 animate-spin"
                            aria-hidden="true"
                          />
                        ) : (
                          <Square className="size-3" aria-hidden="true" />
                        )}
                        <span>
                          {isCancelRequested ? '正在停止…' : '停止任务'}
                        </span>
                      </Button>
                    )}
                  </div>

                  {/* 分段进度条 */}
                  <SegmentedProgressBar counts={displayCounts} />

                  {/* 守恒计数明细：总计 = 排队 + 执行中 + 成功 + 跳过 + 失败 + 已停止 + 未确认 */}
                  <dl
                    aria-label="批次分项守恒计数"
                    className="grid grid-cols-4 gap-1.5 sm:grid-cols-8"
                  >
                    {[
                      {
                        key: 'total',
                        label: '总计',
                        value: displayCounts.total,
                        tone: 'text-[var(--foreground)]',
                      },
                      {
                        key: 'queued',
                        label: '排队',
                        value: displayCounts.queued,
                        tone: 'text-[var(--muted-foreground)]',
                      },
                      {
                        key: 'running',
                        label: '执行中',
                        value: displayCounts.running,
                        tone:
                          displayCounts.running > 0
                            ? 'text-[var(--primary-text)]'
                            : 'text-[var(--muted-foreground)]',
                      },
                      {
                        key: 'succeeded',
                        label: '成功',
                        value: displayCounts.succeeded,
                        tone:
                          displayCounts.succeeded > 0
                            ? 'text-[var(--status-normal)]'
                            : 'text-[var(--muted-foreground)]',
                      },
                      {
                        key: 'skipped',
                        label: '跳过',
                        value: displayCounts.skipped,
                        tone: 'text-[var(--muted-foreground)]',
                      },
                      {
                        key: 'failed',
                        label: '失败',
                        value: displayCounts.failed,
                        tone:
                          displayCounts.failed > 0
                            ? 'text-[var(--status-abnormal)]'
                            : 'text-[var(--muted-foreground)]',
                      },
                      {
                        key: 'cancelled',
                        label: '已停止',
                        value: displayCounts.cancelled,
                        tone:
                          displayCounts.cancelled > 0
                            ? 'text-[var(--status-limited)]'
                            : 'text-[var(--muted-foreground)]',
                      },
                      {
                        key: 'unknown',
                        label: '未确认',
                        value: displayCounts.unknown,
                        tone:
                          displayCounts.unknown > 0
                            ? 'text-[var(--status-limited)]'
                            : 'text-[var(--muted-foreground)]',
                      },
                    ].map((cell) => (
                      <div
                        key={cell.key}
                        data-count-key={cell.key}
                        className="rounded-lg border border-[var(--border)] bg-[var(--card)] px-2 py-1.5 text-center"
                      >
                        <dt className="text-[10.5px] text-[var(--muted-foreground)]">
                          {cell.label}
                        </dt>
                        <dd
                          className={cn(
                            'mt-0.5 text-[13px] font-semibold num-tabular',
                            cell.tone,
                          )}
                        >
                          {cell.value}
                        </dd>
                      </div>
                    ))}
                  </dl>

                  {/* 冻结筛选与执行范围快照（紧凑展示，超过 4 项可展开） */}
                  {scopeEntries.length > 0 && (
                    <div
                      aria-label="冻结筛选条件"
                      className="space-y-1.5 border-t border-[var(--border)] pt-2.5"
                    >
                      <div className="flex items-center justify-between gap-2">
                        <span className="text-[11.5px] font-medium text-[var(--muted-foreground)]">
                          冻结筛选条件
                        </span>
                        {scopeEntries.length > 4 && (
                          <button
                            type="button"
                            aria-expanded={batchScopeExpanded}
                            onClick={() =>
                              setBatchScopeExpandedOpId((prev) =>
                                prev === activeOpId ? null : activeOpId,
                              )
                            }
                            className="inline-flex cursor-pointer items-center gap-1 text-[11.5px] text-[var(--primary-text)] hover:underline"
                          >
                            <span>
                              {batchScopeExpanded
                                ? '收起条件'
                                : `展开全部（${scopeEntries.length}）`}
                            </span>
                            {batchScopeExpanded ? (
                              <ChevronDown
                                className="size-3.5"
                                aria-hidden="true"
                              />
                            ) : (
                              <ChevronRight
                                className="size-3.5"
                                aria-hidden="true"
                              />
                            )}
                          </button>
                        )}
                      </div>
                      <dl className="grid grid-cols-1 gap-x-3 gap-y-1.5 text-[11.5px] sm:grid-cols-2">
                        {(batchScopeExpanded
                          ? scopeEntries
                          : scopeEntries.slice(0, 4)
                        ).map((entry) => (
                          <div
                            key={entry.key}
                            data-batch-scope-key={entry.key}
                            className="flex min-w-0 items-baseline gap-1.5"
                          >
                            <dt className="shrink-0 text-[var(--muted-foreground)]">
                              {entry.label}：
                            </dt>
                            <dd className="min-w-0 break-all font-medium text-[var(--foreground)]">
                              {entry.value}
                            </dd>
                          </div>
                        ))}
                      </dl>
                    </div>
                  )}
                </section>

                {/* 逐项结果区（有界分页 50 条/页 + 仅看异常开关） */}
                <section aria-label="批次逐项执行明细" className="space-y-2.5">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="text-[13px] font-semibold text-[var(--foreground)]">
                      逐项明细
                      <span className="ml-1.5 text-[12px] font-normal text-[var(--muted-foreground)] num-tabular">
                        （{onlyAbnormal ? '仅异常' : '全部'} {currentItemsTotal}{' '}
                        条）
                      </span>
                    </div>

                    <label className="inline-flex cursor-pointer items-center gap-2 text-[12px] text-[var(--foreground)] select-none">
                      <span>仅看异常</span>
                      <StretchSwitch
                        size="sm"
                        checked={onlyAbnormal}
                        aria-label="仅看异常"
                        onCheckedChange={(checked) => {
                          setOnlyAbnormal(checked)
                        }}
                      />
                    </label>
                  </div>

                  {currentItemsError && (
                    <div
                      role="alert"
                      className="flex items-center justify-between gap-2 rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] px-3 py-2 text-[12px]"
                    >
                      <span className="flex items-center gap-1.5 text-[var(--foreground)]">
                        <AlertTriangle
                          className="size-3.5 shrink-0 text-[var(--status-abnormal)]"
                          aria-hidden="true"
                        />
                        <span>{currentItemsError}</span>
                      </span>
                      <Button
                        variant="outline"
                        size="sm"
                        onClick={() => setReloadTick((t) => t + 1)}
                        className="h-6 px-2 text-[11.5px]"
                      >
                        重试
                      </Button>
                    </div>
                  )}

                  <div className="overflow-x-auto rounded-xl border border-[var(--border)] bg-[var(--card)]">
                    {currentItems.length === 0 && !isScopeSwitching ? (
                      <div className="px-4 py-6 text-center text-[12.5px] text-[var(--muted-foreground)]">
                        {onlyAbnormal
                          ? '当前批次暂无失败、跳过、已停止或未确认分项。'
                          : '暂无逐项明细记录。'}
                      </div>
                    ) : (
                      <table className="w-full border-separate border-spacing-0 text-left text-[12.5px]">
                        <thead>
                          <tr>
                            <th
                              scope="col"
                              className="h-9 w-12 border-b border-[var(--border)] bg-[var(--canvas)]/70 px-2.5 text-[11.5px] font-medium text-[var(--muted-foreground)]"
                            >
                              #
                            </th>
                            <th
                              scope="col"
                              className="h-9 border-b border-[var(--border)] bg-[var(--canvas)]/70 px-2.5 text-[11.5px] font-medium text-[var(--muted-foreground)]"
                            >
                              目标账号
                            </th>
                            <th
                              scope="col"
                              className="h-9 w-20 border-b border-[var(--border)] bg-[var(--canvas)]/70 px-2.5 text-[11.5px] font-medium text-[var(--muted-foreground)]"
                            >
                              状态
                            </th>
                            <th
                              scope="col"
                              className="h-9 border-b border-[var(--border)] bg-[var(--canvas)]/70 px-2.5 text-[11.5px] font-medium text-[var(--muted-foreground)]"
                            >
                              原因 / 说明
                            </th>
                          </tr>
                        </thead>
                        <tbody>
                          {currentItems.map((item) => {
                            const reasonDisplay =
                              item.errorMessage ||
                              formatAccountJobReasonLabel(item.reasonCode) ||
                              (item.status === 'succeeded' ? '执行成功' : '—')
                            return (
                              <tr
                                key={`${item.operationId}:${item.targetIndex}:${item.targetId}`}
                                className="[&:not(:last-child)>td]:border-b"
                              >
                                <td className="border-[var(--border)] px-2.5 py-2 text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                                  {item.targetIndex + 1}
                                </td>
                                <td className="max-w-[200px] border-[var(--border)] px-2.5 py-2">
                                  <div
                                    className="truncate font-medium text-[var(--foreground)]"
                                    title={item.targetLabel}
                                  >
                                    {item.targetLabel}
                                  </div>
                                  {item.targetLabel !== item.targetId && (
                                    <div className="font-mono-tech min-w-0 break-all text-[11px] text-[var(--subtle-foreground)]">
                                      {item.targetId}
                                    </div>
                                  )}
                                </td>
                                <td className="border-[var(--border)] px-2.5 py-2 whitespace-nowrap">
                                  <span
                                    className={cn(
                                      'inline-flex h-5 items-center rounded-md border px-1.5 text-[11px] font-medium',
                                      itemStatusBadgeClass(item.status),
                                    )}
                                  >
                                    {formatAdminOperationItemStatusLabel(
                                      item.status,
                                    )}
                                  </span>
                                </td>
                                <td className="border-[var(--border)] px-2.5 py-2 text-[12px] text-[var(--muted-foreground)] break-words">
                                  {reasonDisplay}
                                </td>
                              </tr>
                            )
                          })}
                        </tbody>
                      </table>
                    )}
                  </div>

                  {currentItemsTotal > 0 && (
                    <DataTablePagination
                      page={page}
                      pageSize={ITEMS_PAGE_SIZE}
                      total={currentItemsTotal}
                      itemCount={currentItems.length}
                      pageSizes={[]}
                      bleed={false}
                      disabled={isScopeSwitching}
                      ariaLabel="批次明细分页"
                      navAriaLabel="批次明细分页导航"
                      onPageChange={(nextPage) => setPage(nextPage)}
                      className="rounded-xl border border-[var(--border)] px-3"
                    />
                  )}
                </section>

                {/* 渐进式披露：阶段事件（默认折叠，按需加载） */}
                {typeof dataSource.getAdminOperationDetail === 'function' && (
                  <section className="rounded-xl border border-[var(--border)] bg-[var(--card)]">
                    <button
                      type="button"
                      aria-expanded={eventsExpanded}
                      onClick={() =>
                        setEventsExpandedOpId((prev) =>
                          prev === activeOpId ? null : activeOpId,
                        )
                      }
                      className="flex w-full cursor-pointer items-center justify-between px-3.5 py-2.5 text-left text-[12.5px] font-medium text-[var(--foreground)] transition-colors hover:bg-[var(--elevated)]/50"
                    >
                      <span>阶段事件与状态轨迹</span>
                      {eventsExpanded ? (
                        <ChevronDown
                          className="size-4 text-[var(--muted-foreground)]"
                          aria-hidden="true"
                        />
                      ) : (
                        <ChevronRight
                          className="size-4 text-[var(--muted-foreground)]"
                          aria-hidden="true"
                        />
                      )}
                    </button>
                    {eventsExpanded && (
                      <div className="border-t border-[var(--border)] px-3.5 py-2.5 text-[12px]">
                        {isEventsLoading && currentEvents.length === 0 ? (
                          <div className="flex items-center gap-2 py-2 text-[var(--muted-foreground)]">
                            <Loader2
                              className="size-3.5 animate-spin"
                              aria-hidden="true"
                            />
                            <span>加载阶段事件中…</span>
                          </div>
                        ) : currentEventsError ? (
                          <p className="text-[var(--status-abnormal)]">
                            {currentEventsError}
                          </p>
                        ) : currentEvents.length === 0 ? (
                          <p className="text-[var(--muted-foreground)]">
                            暂无阶段事件记录。
                          </p>
                        ) : (
                          <ul className="divide-y divide-[var(--border)]">
                            {currentEvents.map((ev) => (
                              <li
                                key={`${ev.operationId}:${ev.seqId}`}
                                className="flex items-start justify-between gap-3 py-1.5"
                              >
                                <span className="min-w-0 flex-1 text-[var(--foreground)] break-words">
                                  {ev.message || ev.eventType}
                                </span>
                                <span className="shrink-0 text-[11px] text-[var(--subtle-foreground)] num-tabular">
                                  {formatMsUtc8(ev.createdAtMs)}
                                </span>
                              </li>
                            ))}
                          </ul>
                        )}
                      </div>
                    )}
                  </section>
                )}
              </div>
            )}
          </div>

          {/* 底栏：仅当 J05 目标 (/task-logs) 已开放时显示「查看全部任务日志」；关闭按钮绝不取消后台任务 */}
          <div className="flex shrink-0 items-center justify-between gap-2 border-t border-[var(--border)] bg-[var(--popover)] px-5 pt-2.5 pb-[max(0.625rem,env(safe-area-inset-bottom))]">
            <div className="flex items-center gap-1.5">
              {showViewAllTaskLogs && onViewAllTaskLogs && (
                <Button
                  variant="ghost"
                  size="sm"
                  onClick={() => onViewAllTaskLogs(activeOpId)}
                  className="h-7 gap-1 px-2 text-[12px] text-[var(--primary-text)]"
                >
                  <ExternalLink className="size-3.5" aria-hidden="true" />
                  <span>查看全部任务日志</span>
                </Button>
              )}
              {mode === 'single' &&
                activeBatchCount > 0 &&
                onOpenActiveBatches && (
                  <Button
                    variant="ghost"
                    size="sm"
                    onClick={onOpenActiveBatches}
                    className="h-7 gap-1 px-2 text-[12px] text-[var(--primary-text)]"
                  >
                    <Layers className="size-3.5" aria-hidden="true" />
                    <span>查看进行中批次 ({activeBatchCount})</span>
                  </Button>
                )}
            </div>
            <Button
              variant="outline"
              size="sm"
              onClick={() => onOpenChange(false)}
              className="h-7 px-3 text-[12px]"
            >
              收起抽屉
            </Button>
          </div>
        </DialogContent>
      </Dialog>

      {/* 显式停止任务二次确认（仅停止当前选中的单个批次，绝不影响其他并发批次） */}
      {resolvedOp && (
        <ConfirmActionDialog
          open={confirmCancelOpen}
          onOpenChange={(nextOpen) => {
            if (!nextOpen) setConfirmCancelOpId(null)
          }}
          title="确认停止当前批次任务"
          description="仅向当前选中的批次发送停止请求，不会影响其他正在并发执行的批次。已在途执行的单个账号将等待落定，尚未开始的目标将被标记为已停止。"
          summaryItems={[
            {
              label: '批次动作',
              value: formatAdminActionLabel(
                resolvedOp.action,
                resolvedOp.module,
              ),
            },
            { label: '批次 ID', value: resolvedOp.operationId },
            {
              label: '当前进度',
              value: `${computeCompletedCount(resolvedOp.counts)} / ${resolvedOp.counts.total}`,
            },
          ]}
          confirmVariant="destructive"
          confirmLabel="确认停止任务"
          submittingLabel="正在发送停止请求…"
          submitting={cancelling}
          onConfirm={handleConfirmCancel}
        />
      )}
    </>
  )
}
