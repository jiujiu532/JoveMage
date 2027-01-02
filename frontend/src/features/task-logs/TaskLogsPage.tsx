import {
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Activity,
  AlertTriangle,
  ArrowLeft,
  ClipboardList,
  Eye,
  Loader2,
  ShieldAlert,
  UserCheck,
  X,
} from 'lucide-react'
import { isAbortError } from '@/api/http'
import {
  containsEmbeddedCredential,
  looksLikeCredentialString,
} from '@/api/schemas'
import { AdminOperationDrawer } from '@/components/console/AdminOperationDrawer'
import {
  CalendarDateRangePicker,
  type CalendarDateRangeValue,
} from '@/components/console/CalendarDateRangePicker'
import { ClearFiltersButton } from '@/components/console/ClearFiltersButton'
import { MicroCopyButton } from '@/components/console/CollapsibleErrorBar'
import { DataTablePagination } from '@/components/console/DataTablePagination'
import { EmptyState } from '@/components/console/EmptyState'
import { ExpandableSearchInput } from '@/components/console/ExpandableSearchInput'
import { RefreshIconButton } from '@/components/console/RefreshIconButton'
import { StatPills } from '@/components/console/StatPills'
import {
  TableColumnMenu,
  usePersistedColumnVisibility,
  type TableColumnMenuOption,
} from '@/components/console/TableColumnMenu'
import { Button } from '@/components/ui/button'
import {
  SearchableSelect,
  type SearchableSelectOption,
} from '@/components/ui/searchable-select'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import type {
  AdminOperationHeader,
  AdminOperationListQuery,
  AdminOperationListResult,
} from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import {
  isAdminOperationActive,
  isAdminOperationTerminal,
  mergeAdminOperationHeader,
} from '@/hooks/useAdminAccountJobs'
import { useAuthSession } from '@/hooks/useAuthSession'
import { useDelayedLoading } from '@/hooks/useDelayedLoading'
import {
  useIsMidNarrowViewport,
  useIsMobileViewport,
} from '@/hooks/useMediaQuery'
import { onForcedNavigationBypass } from '@/hooks/useUnsavedGuard'
import {
  consumeConsoleHandoff,
  peekConsoleHandoffTargetPath,
  type ConsoleHandoffFlowId,
} from '@/lib/consoleHandoff'
import { isPageAvailable } from '@/lib/navRegistry'
import {
  ALLOWED_TASK_LOGS_PAGE_SIZES,
  DEFAULT_TASK_LOGS_PAGE_SIZE,
  parseTaskLogsPageSize,
  writeTaskLogsPageSizePreference,
  type TaskLogsPageSize,
} from '@/lib/preferences'
import {
  buildTaskLogsUrlSearch,
  resolveNormalizedTaskLogsSearch,
  type TaskLogsUrlSearch,
} from '@/lib/routes'
import { cn } from '@/lib/utils'
import {
  TASK_LOGS_ACTOR_OPTIONS,
  TASK_LOGS_MODULE_OPTIONS,
  TASK_LOGS_POLL_HIDDEN_MS,
  TASK_LOGS_POLL_MAX_BACKOFF_MS,
  TASK_LOGS_POLL_MAX_CONSECUTIVE_ERRORS,
  TASK_LOGS_POLL_VISIBLE_MS,
  TASK_LOGS_SEARCH_DEBOUNCE_MS,
  TASK_LOGS_STATUS_OPTIONS,
  buildTaskLogStatPills,
  dateRangeToUtcMs,
  formatAccountJobReasonLabel,
  formatAdminActionLabel,
  formatAdminActorTypeLabel,
  formatAdminModuleLabel,
  formatAdminOperationDuration,
  formatAdminOperationStatusLabel,
  formatAdminTargetTypeLabel,
  formatBatchCountsBadge,
  formatTaskLogTimeUtc8,
  isTargetDeletedOperation,
  resolveSafeTaskLogsErrorMessage,
  taskLogStatusBadgeClass,
  type TaskLogsActorFilter,
  type TaskLogsModuleFilter,
  type TaskLogsStatusFilter,
} from './taskLogFormatters'

export type TaskLogsReturnSourcePath =
  | '/accounts'
  | '/keys'
  | '/storage'
  | '/storage/sync'
  | '/debug'
  | '/backups'

export interface TaskLogsPageProps {
  urlSearch: TaskLogsUrlSearch
  onUpdateUrlSearch: (
    next: TaskLogsUrlSearch,
    options?: { replace?: boolean },
  ) => void | Promise<unknown>
  onNavigateBackToSource?: (
    path: TaskLogsReturnSourcePath,
  ) => void | Promise<unknown>
  todayDay?: string
}

interface ActiveHandoffFocus {
  readonly epoch: number
  readonly flowId: Extract<
    ConsoleHandoffFlowId,
    'J05' | 'J07' | 'J10' | 'J13' | 'J14'
  >
  readonly sourceLabel: string
  readonly returnPath: TaskLogsReturnSourcePath
  readonly canNavigateBack: boolean
  readonly operationId?: string
  readonly targetType?: string
  readonly targetId?: string
}

interface DrawerState {
  readonly epoch: number
  readonly open: boolean
  readonly mode: 'single' | 'batch'
  readonly selectedOperationId: string | null
  readonly fallbackOperation: AdminOperationHeader | null
  readonly returnFocusOpId: string | null
}

const EMPTY_ITEMS: readonly AdminOperationHeader[] = []
const EMPTY_HEADER_MAP: ReadonlyMap<string, AdminOperationHeader> = new Map()
const MAX_MONOTONIC_HEADER_CACHE_SIZE = 500

function isCredentialSearchValue(value: string): boolean {
  return looksLikeCredentialString(value) || containsEmbeddedCredential(value)
}

function mergeHeadersIntoCacheMap(
  prev: ReadonlyMap<string, AdminOperationHeader>,
  incoming: readonly AdminOperationHeader[],
  pinnedIds?: ReadonlySet<string>,
): ReadonlyMap<string, AdminOperationHeader> {
  if (incoming.length === 0) return prev
  let next: Map<string, AdminOperationHeader> | null = null
  for (const op of incoming) {
    const existing = (next ?? prev).get(op.operationId)
    const merged = mergeAdminOperationHeader(existing, op)
    if (merged !== existing) {
      if (!next) {
        next = new Map(prev)
      }
      next.delete(op.operationId)
      next.set(op.operationId, merged)
    }
  }
  if (!next) return prev
  if (next.size > MAX_MONOTONIC_HEADER_CACHE_SIZE) {
    for (const key of next.keys()) {
      if (next.size <= MAX_MONOTONIC_HEADER_CACHE_SIZE) break
      if (pinnedIds?.has(key)) continue
      next.delete(key)
    }
  }
  return next
}

const TASK_LOGS_DEFAULT_COLUMNS: Record<string, boolean> = {
  duration: true,
  source: true,
}

const TASK_LOGS_COLUMN_OPTIONS: readonly TableColumnMenuOption[] = [
  { id: 'time', label: '时间（UTC+8）', locked: true },
  { id: 'module', label: '模块', locked: true },
  { id: 'action', label: '动作', locked: true },
  { id: 'target', label: '目标 / 范围', locked: true },
  { id: 'status', label: '结果', locked: true },
  { id: 'duration', label: '耗时' },
  { id: 'source', label: '来源 IP / 身份' },
  { id: 'actions', label: '详情', locked: true },
]

const MODULE_SELECT_OPTIONS: readonly SearchableSelectOption[] =
  TASK_LOGS_MODULE_OPTIONS.map((item) => ({
    value: item.value,
    label: item.label,
    keywords: item.keywords,
  }))

function escapeAttrSelector(value: string): string {
  if (typeof CSS !== 'undefined' && typeof CSS.escape === 'function') {
    return CSS.escape(value)
  }
  return value.replace(/["\\]/g, '\\$&')
}

function restoreTaskLogRowFocus(opId: string | null): void {
  if (typeof document === 'undefined') return
  if (opId) {
    const escaped = escapeAttrSelector(opId)
    const trigger = document.querySelector<HTMLElement>(
      `[data-task-log-trigger="${escaped}"]`,
    )
    if (trigger && trigger.isConnected && !trigger.hasAttribute('disabled')) {
      trigger.focus({ preventScroll: true })
      if (document.activeElement === trigger) return
    }
  }
  const heading = document.getElementById('console-page-heading')
  heading?.focus({ preventScroll: true })
}

export function TaskLogsPage({
  urlSearch,
  onUpdateUrlSearch,
  onNavigateBackToSource,
  todayDay,
}: TaskLogsPageProps) {
  const { auth, dataSource } = useConsoleServices()
  const session = useAuthSession()
  const queryClient = useQueryClient()

  const isMobile = useIsMobileViewport()
  const isMidNarrow = useIsMidNarrowViewport()
  const columnVisibility = usePersistedColumnVisibility(
    'task-logs',
    TASK_LOGS_DEFAULT_COLUMNS,
  )

  // 1. URL 白名单参数与页长偏好归一化（严格限制 50 / 200 / 500，绝不把敏感定位值写入 URL）
  const moduleFilter: TaskLogsModuleFilter = urlSearch.module ?? 'all'
  const statusFilter: TaskLogsStatusFilter = urlSearch.status ?? 'all'
  const actorFilter: TaskLogsActorFilter = urlSearch.actor_type ?? 'all'
  const startDate = urlSearch.start_date ?? ''
  const endDate = urlSearch.end_date ?? ''
  const page = urlSearch.page ?? 1
  const normalizedResolution = resolveNormalizedTaskLogsSearch(urlSearch)
  const pageSize: TaskLogsPageSize =
    urlSearch.page_size ??
    normalizedResolution.normalized.page_size ??
    DEFAULT_TASK_LOGS_PAGE_SIZE

  const lastNormalizedSigRef = useRef<string | null>(null)
  useEffect(() => {
    if (urlSearch.page_size !== undefined) {
      lastNormalizedSigRef.current = null
      return
    }
    const sig = `${urlSearch.module ?? ''}|${urlSearch.status ?? ''}|${urlSearch.actor_type ?? ''}|${urlSearch.start_date ?? ''}|${urlSearch.end_date ?? ''}|${urlSearch.page ?? ''}`
    if (lastNormalizedSigRef.current === sig) return
    const { normalized, needsReplace } =
      resolveNormalizedTaskLogsSearch(urlSearch)
    if (needsReplace) {
      lastNormalizedSigRef.current = sig
      void onUpdateUrlSearch(normalized, { replace: true })
    }
  }, [urlSearch, onUpdateUrlSearch])

  // 2. 纯内存状态：受控搜索词（200ms 防抖）、跨页交接定位、单调头快照缓存与共用抽屉（绝不入 URL / history.state / localStorage）
  const [searchInput, setSearchInput] = useState('')
  const [committedSearch, setCommittedSearch] = useState('')
  const [credentialSearchBlocked, setCredentialSearchBlocked] = useState(false)
  const isComposingRef = useRef(false)
  const searchDebounceTimerRef = useRef<ReturnType<typeof setTimeout> | null>(
    null,
  )
  const searchInputRef = useRef<HTMLInputElement | null>(null)
  const listScrollRef = useRef<HTMLDivElement | null>(null)

  const [handoffState, setHandoffState] = useState<ActiveHandoffFocus | null>(
    null,
  )
  const [handoffSettledEpoch, setHandoffSettledEpoch] = useState<number | null>(
    null,
  )
  const [autoOpenTargetOpId, setAutoOpenTargetOpId] = useState<string | null>(
    null,
  )
  const [drawerState, setDrawerState] = useState<DrawerState | null>(null)
  const [monotonicHeaderCache, setMonotonicHeaderCache] = useState<{
    epoch: number
    byId: ReadonlyMap<string, AdminOperationHeader>
  }>(() => ({ epoch: session.sessionEpoch, byId: EMPTY_HEADER_MAP }))
  const [pollPausedScope, setPollPausedScope] = useState<string | null>(null)
  const [manualRefreshing, setManualRefreshing] = useState(false)
  const [clockTickMs, setClockTickMs] = useState(() => Date.now())

  const mountedRef = useRef(true)
  const sessionEpochRef = useRef(session.sessionEpoch)
  const lastPageFallbackScopeRef = useRef<string | null>(null)
  const convergedMissingOpKeyRef = useRef<string | null>(null)
  useLayoutEffect(() => {
    sessionEpochRef.current = session.sessionEpoch
  })

  const clearSearchDebounceTimer = useCallback(() => {
    if (searchDebounceTimerRef.current !== null) {
      clearTimeout(searchDebounceTimerRef.current)
      searchDebounceTimerRef.current = null
    }
  }, [])

  const wipeEphemeralState = useCallback(() => {
    clearSearchDebounceTimer()
    lastPageFallbackScopeRef.current = null
    convergedMissingOpKeyRef.current = null
    setSearchInput('')
    setCommittedSearch('')
    setCredentialSearchBlocked(false)
    setHandoffState(null)
    setHandoffSettledEpoch(null)
    setAutoOpenTargetOpId(null)
    setDrawerState(null)
    setMonotonicHeaderCache({
      epoch: sessionEpochRef.current,
      byId: EMPTY_HEADER_MAP,
    })
    setPollPausedScope(null)
    setManualRefreshing(false)
  }, [clearSearchDebounceTimer])

  // 会话换代 / 退出 / 强制旁路 / pagehide 立即清空所有内存定位、搜索草稿、防抖定时器与抽屉状态
  useEffect(() => {
    mountedRef.current = true
    let lastEpoch = auth.getSession().sessionEpoch
    let lastAuth = auth.getSession().authenticated
    const unsubAuth = auth.subscribe(() => {
      const next = auth.getSession()
      if (next.sessionEpoch !== lastEpoch || next.authenticated !== lastAuth) {
        lastEpoch = next.sessionEpoch
        lastAuth = next.authenticated
        wipeEphemeralState()
      }
    })
    const unsubBypass = onForcedNavigationBypass(wipeEphemeralState)
    const handlePageHide = () => wipeEphemeralState()
    if (typeof window !== 'undefined') {
      window.addEventListener('pagehide', handlePageHide)
    }
    return () => {
      mountedRef.current = false
      clearSearchDebounceTimer()
      unsubAuth()
      unsubBypass()
      if (typeof window !== 'undefined') {
        window.removeEventListener('pagehide', handlePageHide)
      }
    }
  }, [auth, wipeEphemeralState, clearSearchDebounceTimer])

  // 3. 挂载消费跨页交接（J05 / J07 / J10 / J13 / J14，StrictMode 安全微任务消费；有待消费交接时先等待落定再启用列表查询，避免双发闪烁）
  useEffect(() => {
    if (!session.authenticated) return
    let cancelled = false
    const currentEpoch = session.sessionEpoch
    void Promise.resolve().then(() => {
      if (cancelled) return
      const consumed = consumeConsoleHandoff(
        ['J05', 'J07', 'J10', 'J13', 'J14'],
        { sessionEpoch: currentEpoch },
      )
      setHandoffSettledEpoch(currentEpoch)
      if (!consumed) return
      const payload = consumed.payload
      if (payload.flowId === 'J05') {
        setHandoffState({
          epoch: currentEpoch,
          flowId: 'J05',
          sourceLabel: '账号管理',
          returnPath: '/accounts',
          canNavigateBack: isPageAvailable('accounts'),
          operationId: payload.operationId,
        })
        setAutoOpenTargetOpId(payload.operationId)
      } else if (payload.flowId === 'J07') {
        setHandoffState({
          epoch: currentEpoch,
          flowId: 'J07',
          sourceLabel: ' API 密钥',
          returnPath: '/keys',
          canNavigateBack: isPageAvailable('keys'),
          targetType: payload.targetType,
          targetId: payload.targetId,
        })
      } else if (payload.flowId === 'J10') {
        setHandoffState({
          epoch: currentEpoch,
          flowId: 'J10',
          sourceLabel: '存储同步队列',
          returnPath: '/storage/sync',
          canNavigateBack: isPageAvailable('storage'),
          operationId: payload.operationId,
        })
        setAutoOpenTargetOpId(payload.operationId)
      } else if (payload.flowId === 'J13') {
        setHandoffState({
          epoch: currentEpoch,
          flowId: 'J13',
          sourceLabel: '单图检测',
          returnPath: '/debug',
          canNavigateBack: isPageAvailable('diagnostics'),
          targetType: payload.targetType,
          targetId: payload.targetId,
        })
      } else if (payload.flowId === 'J14') {
        setHandoffState({
          epoch: currentEpoch,
          flowId: 'J14',
          sourceLabel: '备份恢复',
          returnPath: '/backups',
          canNavigateBack: isPageAvailable('backups'),
          operationId: payload.operationId,
        })
        setAutoOpenTargetOpId(payload.operationId)
      }
    })
    return () => {
      cancelled = true
    }
  }, [session.authenticated, session.sessionEpoch])

  const needsHandoffSettle =
    session.authenticated &&
    handoffSettledEpoch !== session.sessionEpoch &&
    peekConsoleHandoffTargetPath() === '/task-logs'

  const activeHandoff =
    session.authenticated && handoffState?.epoch === session.sessionEpoch
      ? handoffState
      : null
  const activeDrawer =
    session.authenticated && drawerState?.epoch === session.sessionEpoch
      ? drawerState
      : null
  const monotonicHeaderById =
    session.authenticated &&
    monotonicHeaderCache.epoch === session.sessionEpoch
      ? monotonicHeaderCache.byId
      : EMPTY_HEADER_MAP

  const upsertMonotonicHeaders = useCallback(
    (incoming: readonly AdminOperationHeader[]) => {
      if (incoming.length === 0) return
      const currentEpoch = sessionEpochRef.current
      setMonotonicHeaderCache((prev) => {
        const baseMap =
          prev.epoch === currentEpoch ? prev.byId : EMPTY_HEADER_MAP
        const nextMap = mergeHeadersIntoCacheMap(baseMap, incoming)
        if (prev.epoch === currentEpoch && nextMap === prev.byId) {
          return prev
        }
        return { epoch: currentEpoch, byId: nextMap }
      })
    },
    [],
  )

  // 4. 构建查询参数与严格作用域键 (sessionEpoch, filterScope)，杜绝迟到回包覆写新范围
  const apiQuery = useMemo<AdminOperationListQuery>(() => {
    const query: AdminOperationListQuery = {
      page,
      pageSize,
    }
    if (activeHandoff?.operationId) {
      query.operationId = activeHandoff.operationId
    } else if (activeHandoff?.targetType && activeHandoff?.targetId) {
      query.targetType = activeHandoff.targetType
      query.targetId = activeHandoff.targetId
    }
    if (moduleFilter !== 'all') {
      query.module = moduleFilter
    }
    if (statusFilter !== 'all') {
      query.status = statusFilter
    }
    if (actorFilter !== 'all') {
      query.actorType = actorFilter
    }
    const { startMs, endMs } = dateRangeToUtcMs(startDate, endDate)
    if (startMs !== undefined) query.startMs = startMs
    if (endMs !== undefined) query.endMs = endMs
    const cleanQ = committedSearch.trim()
    if (cleanQ) {
      query.q = cleanQ
    }
    return query
  }, [
    page,
    pageSize,
    activeHandoff,
    moduleFilter,
    statusFilter,
    actorFilter,
    startDate,
    endDate,
    committedSearch,
  ])

  const filterScopeKey = useMemo(
    () =>
      JSON.stringify({
        m: apiQuery.module ?? '',
        s: apiQuery.status ?? '',
        a: apiQuery.actorType ?? '',
        sd: startDate,
        ed: endDate,
        p: page,
        ps: pageSize,
        q: apiQuery.q ?? '',
        op: apiQuery.operationId ?? '',
        tt: apiQuery.targetType ?? '',
        ti: apiQuery.targetId ?? '',
      }),
    [apiQuery, startDate, endDate, page, pageSize],
  )

  const fallbackScopeKey = useMemo(
    () =>
      JSON.stringify({
        e: session.sessionEpoch,
        m: apiQuery.module ?? '',
        s: apiQuery.status ?? '',
        a: apiQuery.actorType ?? '',
        sd: startDate,
        ed: endDate,
        ps: pageSize,
        q: apiQuery.q ?? '',
        op: apiQuery.operationId ?? '',
        tt: apiQuery.targetType ?? '',
        ti: apiQuery.targetId ?? '',
      }),
    [session.sessionEpoch, apiQuery, startDate, endDate, pageSize],
  )

  const queryKey = useMemo(
    () => ['admin-operations', session.sessionEpoch, filterScopeKey] as const,
    [session.sessionEpoch, filterScopeKey],
  )

  const opsQuery = useQuery<AdminOperationListResult>({
    queryKey,
    queryFn: ({ signal }) => {
      if (typeof dataSource.listAdminOperations !== 'function') {
        throw new Error('当前数据源未提供管理操作审计列表接口。')
      }
      return dataSource.listAdminOperations(apiQuery, signal)
    },
    enabled:
      session.authenticated &&
      !needsHandoffSettle &&
      typeof dataSource.listAdminOperations === 'function',
    retry: false,
    refetchOnWindowFocus: false,
  })

  // 将列表回包与本地单调递增头快照融合，杜绝乱序旧 revision 轮询倒退
  const rawItems = opsQuery.data?.items ?? EMPTY_ITEMS
  useEffect(() => {
    if (rawItems.length === 0) return
    upsertMonotonicHeaders(rawItems)
  }, [rawItems, upsertMonotonicHeaders])

  const items = useMemo<readonly AdminOperationHeader[]>(() => {
    if (rawItems.length === 0) return EMPTY_ITEMS
    return rawItems.map((op) =>
      mergeAdminOperationHeader(monotonicHeaderById.get(op.operationId), op),
    )
  }, [rawItems, monotonicHeaderById])

  const total = opsQuery.data?.total ?? 0
  const summary = opsQuery.data?.summary
  // 全局进行中作业计数严格取自服务端 globalActive（不受当前筛选组限制），未下发时回落当前汇总 active
  const globalActiveCount =
    opsQuery.data?.globalActive ?? opsQuery.data?.summary.active ?? 0

  // 越界页码自动回落至有效末页：同一作用域内单次 replace 回落，避免空页且分页控件锁死
  useEffect(() => {
    if (!opsQuery.data || opsQuery.isFetching) return
    const safeTotalPages = Math.max(
      1,
      Math.ceil(opsQuery.data.total / Math.max(1, pageSize)),
    )
    if (page <= safeTotalPages) {
      if (lastPageFallbackScopeRef.current === fallbackScopeKey) {
        lastPageFallbackScopeRef.current = null
      }
      return
    }
    if (lastPageFallbackScopeRef.current === fallbackScopeKey) return
    lastPageFallbackScopeRef.current = fallbackScopeKey
    void onUpdateUrlSearch(
      buildTaskLogsUrlSearch({
        module: moduleFilter,
        status: statusFilter,
        actorType: actorFilter,
        startDate,
        endDate,
        page: safeTotalPages,
        pageSize,
      }),
      { replace: true },
    )
  }, [
    opsQuery.data,
    opsQuery.isFetching,
    page,
    pageSize,
    fallbackScopeKey,
    moduleFilter,
    statusFilter,
    actorFilter,
    startDate,
    endDate,
    onUpdateUrlSearch,
  ])

  const pollScopeToken = `${session.sessionEpoch}|${filterScopeKey}`
  const isPollPausedByErrors = pollPausedScope === pollScopeToken

  const hasAnyActiveInScope = useMemo(
    () => items.some((op) => isAdminOperationActive(op.status)),
    [items],
  )
  const shouldPoll =
    session.authenticated &&
    !needsHandoffSettle &&
    Boolean(opsQuery.data) &&
    !isPollPausedByErrors &&
    (globalActiveCount > 0 || hasAnyActiveInScope)

  // J05 / J10 / J14 自动打开精确匹配的操作抽屉（目标不存在时绝不串条乱开）
  useEffect(() => {
    if (!autoOpenTargetOpId || !opsQuery.data || opsQuery.isFetching) return
    const matched = items.find((op) => op.operationId === autoOpenTargetOpId)
    const epoch = session.sessionEpoch
    let cancelled = false
    void Promise.resolve().then(() => {
      if (cancelled) return
      setAutoOpenTargetOpId(null)
      if (matched) {
        setDrawerState({
          epoch,
          open: true,
          mode: matched.kind === 'batch_job' ? 'batch' : 'single',
          selectedOperationId: matched.operationId,
          fallbackOperation: matched,
          returnFocusOpId: matched.operationId,
        })
      }
    })
    return () => {
      cancelled = true
    }
  }, [
    autoOpenTargetOpId,
    opsQuery.data,
    opsQuery.isFetching,
    items,
    session.sessionEpoch,
  ])

  // 5. 共享温和单轮询（可见 2s / 后台 8s / 零活跃立即停表 / 异常指数退避 / 连续失败达阈值自动停表 / 绝不转刷新按钮）
  const pollRefetchRef = useRef(opsQuery.refetch)
  useLayoutEffect(() => {
    pollRefetchRef.current = opsQuery.refetch
  })

  useEffect(() => {
    if (!shouldPoll) return
    let stopped = false
    let timerId: ReturnType<typeof setTimeout> | null = null
    let inFlight = false
    let consecutiveErrors = 0

    const clearTimer = () => {
      if (timerId !== null) {
        clearTimeout(timerId)
        timerId = null
      }
    }

    const computeDelay = () => {
      const hidden =
        typeof document !== 'undefined' &&
        document.visibilityState === 'hidden'
      const base = hidden
        ? TASK_LOGS_POLL_HIDDEN_MS
        : TASK_LOGS_POLL_VISIBLE_MS
      if (consecutiveErrors <= 0) return base
      return Math.min(
        TASK_LOGS_POLL_MAX_BACKOFF_MS,
        base * Math.pow(2, Math.min(consecutiveErrors, 3)),
      )
    }

    const handlePollFailure = () => {
      consecutiveErrors += 1
      if (consecutiveErrors >= TASK_LOGS_POLL_MAX_CONSECUTIVE_ERRORS) {
        stopped = true
        clearTimer()
        setPollPausedScope(pollScopeToken)
      }
    }

    const runOnce = async () => {
      if (stopped || inFlight) return
      inFlight = true
      try {
        const res = await pollRefetchRef.current()
        if (stopped) return
        if (res.isError) {
          handlePollFailure()
        } else {
          consecutiveErrors = 0
          setClockTickMs(Date.now())
        }
      } catch (err) {
        if (!isAbortError(err)) {
          handlePollFailure()
        }
      } finally {
        inFlight = false
        if (!stopped) {
          schedule()
        }
      }
    }

    const schedule = () => {
      clearTimer()
      if (stopped) return
      timerId = setTimeout(() => {
        timerId = null
        void runOnce()
      }, computeDelay())
    }

    const handleVisibility = () => {
      if (stopped) return
      if (document.visibilityState === 'visible') {
        clearTimer()
        void runOnce()
      } else {
        schedule()
      }
    }

    schedule()
    if (typeof document !== 'undefined') {
      document.addEventListener('visibilitychange', handleVisibility)
    }
    return () => {
      stopped = true
      clearTimer()
      if (typeof document !== 'undefined') {
        document.removeEventListener('visibilitychange', handleVisibility)
      }
    }
  }, [shouldPoll, pollScopeToken])

  // 6. 列表与筛选交互
  const handleModuleChange = (nextVal: string) => {
    const nextModule = (nextVal || 'all') as TaskLogsModuleFilter
    onUpdateUrlSearch(
      buildTaskLogsUrlSearch({
        module: nextModule,
        status: statusFilter,
        actorType: actorFilter,
        startDate,
        endDate,
        page: 1,
        pageSize,
      }),
    )
    listScrollRef.current?.scrollTo?.({ top: 0 })
  }

  const handleStatusChange = (nextVal: string) => {
    const nextStatus = (nextVal || 'all') as TaskLogsStatusFilter
    onUpdateUrlSearch(
      buildTaskLogsUrlSearch({
        module: moduleFilter,
        status: nextStatus,
        actorType: actorFilter,
        startDate,
        endDate,
        page: 1,
        pageSize,
      }),
    )
    listScrollRef.current?.scrollTo?.({ top: 0 })
  }

  const handleActorChange = (nextVal: string) => {
    const nextActor = (nextVal || 'all') as TaskLogsActorFilter
    onUpdateUrlSearch(
      buildTaskLogsUrlSearch({
        module: moduleFilter,
        status: statusFilter,
        actorType: nextActor,
        startDate,
        endDate,
        page: 1,
        pageSize,
      }),
    )
    listScrollRef.current?.scrollTo?.({ top: 0 })
  }

  const handleDateRangeChange = (nextRange: CalendarDateRangeValue) => {
    onUpdateUrlSearch(
      buildTaskLogsUrlSearch({
        module: moduleFilter,
        status: statusFilter,
        actorType: actorFilter,
        startDate: nextRange.startDate,
        endDate: nextRange.endDate,
        page: 1,
        pageSize,
      }),
    )
    listScrollRef.current?.scrollTo?.({ top: 0 })
  }

  const handlePageChange = (nextPage: number) => {
    onUpdateUrlSearch(
      buildTaskLogsUrlSearch({
        module: moduleFilter,
        status: statusFilter,
        actorType: actorFilter,
        startDate,
        endDate,
        page: nextPage,
        pageSize,
      }),
    )
    listScrollRef.current?.scrollTo?.({ top: 0 })
  }

  const handlePageSizeChange = (rawSize: number) => {
    const valid = parseTaskLogsPageSize(rawSize)
    if (!valid) return
    writeTaskLogsPageSizePreference(valid)
    onUpdateUrlSearch(
      buildTaskLogsUrlSearch({
        module: moduleFilter,
        status: statusFilter,
        actorType: actorFilter,
        startDate,
        endDate,
        page: 1,
        pageSize: valid,
      }),
    )
    listScrollRef.current?.scrollTo?.({ top: 0 })
  }

  const commitSearchText = useCallback(
    (rawValue: string) => {
      clearSearchDebounceTimer()
      const trimmed = rawValue.trim()
      if (trimmed && isCredentialSearchValue(trimmed)) {
        setCredentialSearchBlocked(true)
        return
      }
      setCredentialSearchBlocked(false)
      setCommittedSearch(trimmed)
      if (page !== 1) {
        void onUpdateUrlSearch(
          buildTaskLogsUrlSearch({
            module: moduleFilter,
            status: statusFilter,
            actorType: actorFilter,
            startDate,
            endDate,
            page: 1,
            pageSize,
          }),
        )
      }
    },
    [
      clearSearchDebounceTimer,
      page,
      onUpdateUrlSearch,
      moduleFilter,
      statusFilter,
      actorFilter,
      startDate,
      endDate,
      pageSize,
    ],
  )

  const scheduleSearchCommit = useCallback(
    (nextVal: string) => {
      clearSearchDebounceTimer()
      const trimmed = nextVal.trim()
      if (!trimmed) {
        commitSearchText('')
        return
      }
      if (isCredentialSearchValue(trimmed)) {
        setCredentialSearchBlocked(true)
        return
      }
      setCredentialSearchBlocked(false)
      searchDebounceTimerRef.current = setTimeout(() => {
        searchDebounceTimerRef.current = null
        commitSearchText(nextVal)
      }, TASK_LOGS_SEARCH_DEBOUNCE_MS)
    },
    [clearSearchDebounceTimer, commitSearchText],
  )

  const handleClearFilters = () => {
    clearSearchDebounceTimer()
    setSearchInput('')
    setCommittedSearch('')
    setCredentialSearchBlocked(false)
    setHandoffState(null)
    setAutoOpenTargetOpId(null)
    onUpdateUrlSearch(
      buildTaskLogsUrlSearch({
        module: 'all',
        status: 'all',
        actorType: 'all',
        startDate: '',
        endDate: '',
        page: 1,
        pageSize,
      }),
    )
    listScrollRef.current?.scrollTo?.({ top: 0 })
  }

  const handleManualRefresh = useCallback(async () => {
    if (manualRefreshing) return
    const startEpoch = sessionEpochRef.current
    setManualRefreshing(true)
    try {
      const res = await opsQuery.refetch()
      if (mountedRef.current && startEpoch === sessionEpochRef.current) {
        if (!res.isError) {
          setPollPausedScope(null)
          setClockTickMs(Date.now())
        }
      }
    } finally {
      if (mountedRef.current && startEpoch === sessionEpochRef.current) {
        setManualRefreshing(false)
      }
    }
  }, [manualRefreshing, opsQuery])

  // 7. 抽屉联动（点击单行打开共用 AdminOperationDrawer，支持单调更新写回与失踪非终态自动收敛）
  const activeBatchItemsInPage = useMemo(
    () =>
      items.filter(
        (op) => op.kind === 'batch_job' && isAdminOperationActive(op.status),
      ),
    [items],
  )

  const handleOpenOperationDetail = useCallback(
    (op: AdminOperationHeader) => {
      const latest = mergeAdminOperationHeader(
        monotonicHeaderById.get(op.operationId),
        op,
      )
      upsertMonotonicHeaders([latest])
      setDrawerState({
        epoch: session.sessionEpoch,
        open: true,
        mode: latest.kind === 'batch_job' ? 'batch' : 'single',
        selectedOperationId: latest.operationId,
        fallbackOperation: latest,
        returnFocusOpId: latest.operationId,
      })
    },
    [monotonicHeaderById, upsertMonotonicHeaders, session.sessionEpoch],
  )

  const isCleanActiveView =
    statusFilter === 'active' &&
    moduleFilter === 'all' &&
    actorFilter === 'all' &&
    !startDate &&
    !endDate &&
    !committedSearch.trim() &&
    !searchInput.trim() &&
    activeHandoff === null &&
    page === 1

  const handleJumpToGlobalActive = () => {
    clearSearchDebounceTimer()
    if (isCleanActiveView) {
      if (activeBatchItemsInPage.length > 0) {
        handleOpenOperationDetail(activeBatchItemsInPage[0]!)
      }
      void handleManualRefresh()
      return
    }
    setSearchInput('')
    setCommittedSearch('')
    setCredentialSearchBlocked(false)
    setHandoffState(null)
    setAutoOpenTargetOpId(null)
    onUpdateUrlSearch(
      buildTaskLogsUrlSearch({
        module: 'all',
        status: 'active',
        actorType: 'all',
        startDate: '',
        endDate: '',
        page: 1,
        pageSize,
      }),
    )
    listScrollRef.current?.scrollTo?.({ top: 0 })
  }

  const handleDrawerOpenChange = (nextOpen: boolean) => {
    if (!nextOpen) {
      const returnOpId = activeDrawer?.returnFocusOpId ?? null
      setDrawerState(null)
      if (typeof window !== 'undefined') {
        window.setTimeout(() => {
          if (mountedRef.current) {
            restoreTaskLogRowFocus(returnOpId)
          }
        }, 0)
      }
    }
  }

  const handleOperationUpdatedFromDrawer = useCallback(
    (updated: AdminOperationHeader) => {
      upsertMonotonicHeaders([updated])
      queryClient.setQueryData<AdminOperationListResult>(queryKey, (prev) => {
        if (!prev) return prev
        const idx = prev.items.findIndex(
          (item) => item.operationId === updated.operationId,
        )
        if (idx < 0) return prev
        const merged = mergeAdminOperationHeader(prev.items[idx], updated)
        if (merged === prev.items[idx]) return prev
        const nextItems = [...prev.items]
        nextItems[idx] = merged
        return {
          ...prev,
          items: nextItems,
        }
      })
      setDrawerState((prev) =>
        prev && prev.selectedOperationId === updated.operationId
          ? {
              ...prev,
              fallbackOperation: mergeAdminOperationHeader(
                prev.fallbackOperation?.operationId === updated.operationId
                  ? prev.fallbackOperation
                  : undefined,
                updated,
              ),
            }
          : prev,
      )
    },
    [upsertMonotonicHeaders, queryClient, queryKey],
  )

  const handleSelectOperationInDrawer = useCallback(
    (opId: string) => {
      const inPage = items.find((item) => item.operationId === opId)
      const cached = monotonicHeaderById.get(opId)
      const resolvedNext = inPage
        ? mergeAdminOperationHeader(cached, inPage)
        : cached
      if (resolvedNext) {
        upsertMonotonicHeaders([resolvedNext])
      }
      setDrawerState((prev) => {
        if (!prev) return prev
        const existingFallback =
          prev.fallbackOperation?.operationId === opId
            ? prev.fallbackOperation
            : undefined
        const nextFallback = resolvedNext
          ? mergeAdminOperationHeader(existingFallback, resolvedNext)
          : (existingFallback ?? null)
        return {
          ...prev,
          selectedOperationId: opId,
          fallbackOperation: nextFallback,
          mode: nextFallback
            ? nextFallback.kind === 'batch_job'
              ? 'batch'
              : 'single'
            : prev.mode,
        }
      })
    },
    [items, monotonicHeaderById, upsertMonotonicHeaders],
  )

  const drawerOperations = useMemo<AdminOperationHeader[]>(() => {
    if (!activeDrawer || !activeDrawer.open) return []
    const selectedId = activeDrawer.selectedOperationId
    let primaryOp: AdminOperationHeader | null = null
    if (selectedId) {
      const inPage = items.find((op) => op.operationId === selectedId)
      const cached = monotonicHeaderById.get(selectedId)
      const fallback =
        activeDrawer.fallbackOperation?.operationId === selectedId
          ? activeDrawer.fallbackOperation
          : undefined
      for (const candidate of [fallback, cached, inPage]) {
        if (candidate) {
          primaryOp = primaryOp
            ? mergeAdminOperationHeader(primaryOp, candidate)
            : candidate
        }
      }
    }

    if (activeDrawer.mode === 'batch') {
      const map = new Map<string, AdminOperationHeader>()
      for (const batch of activeBatchItemsInPage) {
        map.set(
          batch.operationId,
          mergeAdminOperationHeader(
            monotonicHeaderById.get(batch.operationId),
            batch,
          ),
        )
      }
      if (primaryOp) {
        const existing = map.get(primaryOp.operationId)
        map.set(
          primaryOp.operationId,
          mergeAdminOperationHeader(existing, primaryOp),
        )
      }
      return Array.from(map.values())
    }
    return primaryOp ? [primaryOp] : []
  }, [activeDrawer, items, monotonicHeaderById, activeBatchItemsInPage])

  // 当抽屉开启、选中操作离开当前页（例如活跃批次在 status=active 下刚完成）且本地快照仍为非终态时，
  // 自动调用一次详情接口将状态与计数收敛至真实终态（并移除可点击的「停止任务」）。
  const openDrawerSelectedId = activeDrawer?.open
    ? activeDrawer.selectedOperationId
    : null
  const selectedDrawerOp = useMemo(() => {
    if (!openDrawerSelectedId) return null
    return (
      drawerOperations.find((op) => op.operationId === openDrawerSelectedId) ??
      null
    )
  }, [openDrawerSelectedId, drawerOperations])
  const isSelectedOpInCurrentPage = Boolean(
    openDrawerSelectedId &&
      items.some((op) => op.operationId === openDrawerSelectedId),
  )
  const isSelectedOpNonTerminal = Boolean(
    selectedDrawerOp && !isAdminOperationTerminal(selectedDrawerOp.status),
  )
  const hasListData = Boolean(opsQuery.data)
  const listDataUpdatedAt = opsQuery.dataUpdatedAt

  useEffect(() => {
    if (
      !session.authenticated ||
      !openDrawerSelectedId ||
      !hasListData ||
      opsQuery.isFetching ||
      isSelectedOpInCurrentPage ||
      !isSelectedOpNonTerminal ||
      typeof dataSource.getAdminOperationDetail !== 'function'
    ) {
      return
    }
    const currentEpoch = session.sessionEpoch
    const fetchKey = `${currentEpoch}|${openDrawerSelectedId}|${filterScopeKey}|${listDataUpdatedAt}`
    if (convergedMissingOpKeyRef.current === fetchKey) return
    convergedMissingOpKeyRef.current = fetchKey

    const controller = new AbortController()
    let settled = false
    void dataSource
      .getAdminOperationDetail(openDrawerSelectedId, controller.signal)
      .then((res) => {
        settled = true
        if (
          controller.signal.aborted ||
          !mountedRef.current ||
          sessionEpochRef.current !== currentEpoch
        ) {
          return
        }
        handleOperationUpdatedFromDrawer(res.operation)
        setClockTickMs(Date.now())
      })
      .catch((err) => {
        settled = true
        if (isAbortError(err)) return
      })

    return () => {
      controller.abort()
      if (!settled && convergedMissingOpKeyRef.current === fetchKey) {
        convergedMissingOpKeyRef.current = null
      }
    }
  }, [
    session.authenticated,
    session.sessionEpoch,
    openDrawerSelectedId,
    hasListData,
    opsQuery.isFetching,
    isSelectedOpInCurrentPage,
    isSelectedOpNonTerminal,
    filterScopeKey,
    listDataUpdatedAt,
    dataSource,
    handleOperationUpdatedFromDrawer,
  ])

  // 8. 派生视图指标与错误态
  const hasActiveFilters =
    moduleFilter !== 'all' ||
    statusFilter !== 'all' ||
    actorFilter !== 'all' ||
    Boolean(startDate) ||
    Boolean(endDate) ||
    committedSearch.trim().length > 0 ||
    activeHandoff !== null

  const statPillItems = useMemo(
    () => buildTaskLogStatPills(summary),
    [summary],
  )

  const isInitialLoading = opsQuery.isPending && !opsQuery.data
  const showSkeleton = useDelayedLoading(isInitialLoading, 150)
  const isInitialError = opsQuery.isError && !opsQuery.data
  const isRefreshError = opsQuery.isError && Boolean(opsQuery.data)
  const safeErrorMessage = opsQuery.error
    ? resolveSafeTaskLogsErrorMessage(opsQuery.error)
    : ''
  const isEmpty = !isInitialLoading && !isInitialError && items.length === 0

  const showDuration = columnVisibility.visible.duration !== false
  const showSource = !isMidNarrow && columnVisibility.visible.source !== false
  const colCount = 6 + (showDuration ? 1 : 0) + (showSource ? 1 : 0)

  const thClass =
    'h-9 bg-[var(--card)] px-2.5 text-[12px] font-medium tracking-wide whitespace-nowrap text-[var(--muted-foreground)] shadow-[inset_0_-1px_0_var(--border)]'

  return (
    <div
      className={cn(
        'flex w-full min-w-0 flex-col gap-3',
        !isMobile && 'min-h-0 flex-1 [@media(max-height:480px)]:gap-1.5',
      )}
    >
      {/* 跨页交接定位横幅（J05 / J07 / J10 / J13 / J14） */}
      {activeHandoff && (
        <div
          role="status"
          aria-live="polite"
          data-slot="task-logs-handoff-banner"
          className="flex shrink-0 flex-wrap items-center justify-between gap-2 rounded-xl border border-[var(--primary-soft-border)] bg-[var(--primary-soft)]/70 px-3.5 py-2 text-[12.5px] text-[var(--foreground)]"
        >
          <div className="flex min-w-0 flex-wrap items-center gap-1.5">
            <span className="font-medium text-[var(--primary-text)]">
              从{activeHandoff.sourceLabel}定位
            </span>
            <span className="text-[var(--muted-foreground)]">·</span>
            {activeHandoff.operationId ? (
              <span className="flex min-w-0 flex-wrap items-center gap-1">
                <span className="shrink-0">操作 ID</span>
                <code className="font-mono-tech min-w-0 break-all rounded bg-[var(--card)] px-1.5 py-0.5 text-[11.5px]">
                  {activeHandoff.operationId}
                </code>
              </span>
            ) : (
              <span className="flex min-w-0 flex-wrap items-center gap-1">
                <span className="shrink-0">
                  {formatAdminTargetTypeLabel(activeHandoff.targetType ?? '')}
                </span>
                <code className="font-mono-tech min-w-0 break-all rounded bg-[var(--card)] px-1.5 py-0.5 text-[11.5px]">
                  {activeHandoff.targetId}
                </code>
              </span>
            )}
          </div>

          <div className="flex shrink-0 items-center gap-1.5">
            {activeHandoff.canNavigateBack && onNavigateBackToSource && (
              <Button
                variant="outline"
                size="sm"
                onClick={() =>
                  void onNavigateBackToSource(activeHandoff.returnPath)
                }
                className="h-7 gap-1 px-2.5 text-[12px]"
              >
                <ArrowLeft
                  className="size-3.5"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
                <span>返回{activeHandoff.sourceLabel}</span>
              </Button>
            )}
            <Button
              variant="ghost"
              size="sm"
              onClick={() => {
                setHandoffState(null)
                setAutoOpenTargetOpId(null)
              }}
              className="h-7 gap-1 px-2 text-[12px]"
            >
              <X className="size-3.5" strokeWidth={1.75} aria-hidden="true" />
              <span>清除定位</span>
            </Button>
          </div>
        </div>
      )}

      {/* DawmUI v4.4 两行工具栏（零原生 <select>、零原生日期输入） */}
      <section
        aria-label="任务日志筛选与工具栏"
        className="flex shrink-0 flex-col gap-2"
      >
        <div
          className={cn(
            'dk-toolbar-box space-y-2 rounded-xl border border-[var(--border)] bg-[var(--card)] px-3 py-2.5 shadow-[var(--shadow-sm)]',
            !isMobile && '[@media(max-height:480px)]:space-y-1 [@media(max-height:480px)]:py-1',
          )}
        >
          {/* Row 1：左筛选簇（时间范围 / 模块 / 状态 / 来源 / 搜索 / 清除），右全局活跃作业状态胶囊 */}
          <div className="flex flex-wrap items-center gap-2">
            <div className="dk-tb-filters flex min-w-0 flex-1 flex-wrap items-center gap-2">
              <CalendarDateRangePicker
                startDate={startDate}
                endDate={endDate}
                onChange={handleDateRangeChange}
                todayDay={todayDay}
                placeholder="全部时间"
                ariaLabel="操作时间范围"
              />

              <SearchableSelect
                value={moduleFilter}
                onValueChange={handleModuleChange}
                options={MODULE_SELECT_OPTIONS}
                allOption={{ value: 'all', label: '全部模块' }}
                placeholder="全部模块"
                searchPlaceholder="搜索模块…"
                ariaLabel="筛选模块"
                filtered={moduleFilter !== 'all'}
                className="w-[124px] shrink-0"
              />

              <Select value={statusFilter} onValueChange={handleStatusChange}>
                <SelectTrigger
                  size="sm"
                  filtered={statusFilter !== 'all'}
                  aria-label="筛选操作状态"
                  className="w-[116px] shrink-0 px-2.5 text-[12.5px]"
                >
                  <SelectValue placeholder="全部状态" />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="all">全部状态</SelectItem>
                  {TASK_LOGS_STATUS_OPTIONS.map((opt) => (
                    <SelectItem key={opt.value} value={opt.value}>
                      {opt.label}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>

              <Select value={actorFilter} onValueChange={handleActorChange}>
                <SelectTrigger
                  size="sm"
                  filtered={actorFilter !== 'all'}
                  aria-label="筛选来源身份"
                  className="w-[136px] shrink-0 px-2.5 text-[12.5px]"
                >
                  <SelectValue placeholder="全部来源" />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="all">全部来源</SelectItem>
                  {TASK_LOGS_ACTOR_OPTIONS.map((opt) => (
                    <SelectItem key={opt.value} value={opt.value}>
                      {opt.label}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>

              <ExpandableSearchInput
                inputRef={searchInputRef}
                value={searchInput}
                ariaLabel="搜索任务日志"
                placeholder="搜索作业 ID、对象或摘要…"
                clearLabel="清空任务日志搜索"
                dataSlot="task-logs-search"
                onCompositionStart={() => {
                  isComposingRef.current = true
                }}
                onCompositionEnd={(event) => {
                  isComposingRef.current = false
                  const val = event.currentTarget.value
                  setSearchInput(val)
                  scheduleSearchCommit(val)
                }}
                onChange={(nextVal) => {
                  setSearchInput(nextVal)
                  if (!isComposingRef.current) {
                    scheduleSearchCommit(nextVal)
                  }
                }}
                onClear={() => {
                  setSearchInput('')
                  commitSearchText('')
                }}
                onKeyDown={(event) => {
                  if (
                    event.key === 'Enter' &&
                    !isComposingRef.current &&
                    !event.nativeEvent.isComposing
                  ) {
                    event.preventDefault()
                    commitSearchText(searchInput)
                  }
                }}
              />

              <ClearFiltersButton
                visible={hasActiveFilters}
                label="清除筛选条件"
                focusAfterClearRef={searchInputRef}
                onClear={handleClearFilters}
              />
            </div>

            {/* Row 1 右：全局进行中作业状态胶囊（独立读取 globalActive，不受当前筛选限制） */}
            {globalActiveCount > 0 && (
              <div className="dk-tb-actions ml-auto flex shrink-0 items-center gap-1.5">
                <button
                  type="button"
                  data-slot="global-active-pill"
                  aria-label={`查看全局进行中作业（当前 ${globalActiveCount} 项）`}
                  onClick={handleJumpToGlobalActive}
                  className="inline-flex h-8 cursor-pointer items-center gap-1.5 rounded-lg border border-[var(--primary-soft-border)] bg-[var(--primary-soft)] px-2.5 text-[12px] font-medium text-[var(--primary-text)] transition-colors hover:bg-[var(--primary-soft)]/80 focus-visible:outline-2 focus-visible:outline-[var(--focus-ring)] num-tabular"
                >
                  <Activity
                    className="size-3.5 shrink-0 animate-pulse"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                  <span>进行中作业 {globalActiveCount}</span>
                </button>
              </div>
            )}
          </div>

          {/* Row 2：左当前范围只读统计胶囊（严格同查询），右显隐列与手动刷新 */}
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div role="status" aria-live="polite" className="min-w-0 max-w-full">
              <StatPills
                ariaLabel="当前范围任务日志统计"
                items={statPillItems}
                loading={isInitialLoading}
              />
            </div>

            <div className="dk-toolbar-maint ml-auto flex shrink-0 items-center gap-1.5">
              <RefreshIconButton
                compact
                fetching={manualRefreshing}
                stale={isRefreshError}
                onRefresh={handleManualRefresh}
                label="刷新任务日志"
              />
              {!isMobile && (
                <TableColumnMenu
                  columns={TASK_LOGS_COLUMN_OPTIONS}
                  visible={columnVisibility.visible}
                  defaultVisible={TASK_LOGS_DEFAULT_COLUMNS}
                  onToggle={columnVisibility.setColumnVisible}
                  onReset={columnVisibility.reset}
                />
              )}
            </div>
          </div>
        </div>
      </section>

      {/* 凭据搜索拦截提示 */}
      {credentialSearchBlocked && (
        <div
          role="alert"
          className="flex shrink-0 items-center justify-between gap-2 rounded-xl border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)] px-3 py-2 text-[12px] text-[var(--foreground)]"
        >
          <span className="flex items-center gap-1.5">
            <ShieldAlert
              className="size-4 shrink-0 text-[var(--status-limited)]"
              strokeWidth={1.75}
              aria-hidden="true"
            />
            <span>
              不支持使用令牌、Cookie 或密码等凭据原文检索任务日志，请改用操作 ID、目标名称或关键词。
            </span>
          </span>
          <Button
            variant="ghost"
            size="sm"
            onClick={() => {
              setSearchInput('')
              setCommittedSearch('')
              setCredentialSearchBlocked(false)
            }}
            className="h-6 px-2 text-[11.5px]"
          >
            清空
          </Button>
        </div>
      )}

      {/* 同范围刷新失败保留旧值警示 */}
      {isRefreshError && (
        <div
          role="alert"
          className="flex shrink-0 items-center justify-between gap-3 rounded-xl border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)] px-3 py-2 text-[12.5px]"
        >
          <div className="flex min-w-0 items-start gap-2">
            <AlertTriangle
              className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
              strokeWidth={1.75}
              aria-hidden="true"
            />
            <div className="min-w-0 space-y-0.5">
              <p className="font-medium text-[var(--foreground)]">
                {isPollPausedByErrors
                  ? '连续刷新失败，已暂停自动轮询，当前展示为上次缓存记录'
                  : '刷新失败，当前展示为上次缓存记录'}
              </p>
              <p className="min-w-0 break-words text-[12px] text-[var(--muted-foreground)]">
                {safeErrorMessage}
              </p>
            </div>
          </div>
          <Button
            variant="outline"
            size="sm"
            disabled={manualRefreshing}
            onClick={() => void handleManualRefresh()}
          >
            重试
          </Button>
        </div>
      )}

      {/* 主列表区域：桌面固定表头 + 表体滚动；移动单列卡片流 */}
      <div
        className={cn(
          'relative min-w-0',
          !isMobile && 'flex min-h-0 flex-1 flex-col',
        )}
      >
        <div
          ref={listScrollRef}
          role="region"
          aria-label="任务日志列表"
          aria-busy={isInitialLoading}
          className={cn(
            'flex min-w-0 flex-col',
            !isMobile &&
              'console-scroll min-h-0 flex-1 overflow-auto overscroll-contain',
            !isMobile &&
              !isInitialError &&
              'rounded-xl border border-[var(--border)] bg-[var(--card)] shadow-[var(--shadow-sm)]',
          )}
        >
          {isInitialError ? (
            <div
              role="alert"
              className="flex flex-1 flex-col items-center justify-center gap-3 rounded-xl border border-[var(--status-abnormal-border)] bg-[var(--card)] px-6 py-10 text-center shadow-[var(--shadow-sm)]"
            >
              <div className="inline-flex h-10 w-10 items-center justify-center rounded-full bg-[var(--status-abnormal-bg)] text-[var(--status-abnormal)]">
                <AlertTriangle
                  className="h-5 w-5"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
              </div>
              <div className="space-y-1">
                <h2 className="text-[15px] font-semibold text-[var(--foreground)]">
                  任务日志读取失败
                </h2>
                <p className="max-w-md text-[12px] text-[var(--muted-foreground)]">
                  {safeErrorMessage}
                </p>
              </div>
              <Button
                variant="primary"
                size="sm"
                disabled={manualRefreshing}
                onClick={() => void handleManualRefresh()}
              >
                重试
              </Button>
            </div>
          ) : isMobile ? (
            isInitialLoading ? (
              showSkeleton ? (
                <div className="grid grid-cols-1 gap-3" aria-hidden="true">
                  {Array.from({ length: 4 }, (_, idx) => (
                    <div
                      key={`tl-card-skel-${idx}`}
                      data-skeleton="true"
                      className="space-y-2.5 rounded-xl border border-[var(--border)] bg-[var(--card)] p-3.5 shadow-[var(--shadow-sm)]"
                    >
                      <div className="flex justify-between gap-2">
                        <div className="console-skeleton h-4 w-32 rounded" />
                        <div className="console-skeleton h-5 w-16 rounded" />
                      </div>
                      <div className="console-skeleton h-3.5 w-3/4 rounded" />
                      <div className="console-skeleton h-7 w-24 rounded" />
                    </div>
                  ))}
                </div>
              ) : (
                <div className="min-h-[200px]" aria-busy="true" />
              )
            ) : isEmpty ? (
              <EmptyState
                variant="fill"
                tone="neutral"
                icon={<ClipboardList strokeWidth={1.75} />}
                title={
                  activeHandoff
                    ? '未找到目标操作记录'
                    : hasActiveFilters
                      ? '没有符合条件的任务日志'
                      : '暂无管理操作记录'
                }
                description={
                  activeHandoff
                    ? '该操作可能已被清理、属于逻辑恢复前的历史代次或暂无记录，已避免展示无关条目。'
                    : hasActiveFilters
                      ? '请调整或清除上方筛选条件后重试'
                      : '管理员写操作、账号并行批次与关键安全事件将在此按时间倒序记录。'
                }
                className="min-h-[30dvh]"
              />
            ) : (
              <div className="grid grid-cols-1 gap-3">
                {items.map((op) => {
                  const batchBadge = formatBatchCountsBadge(op)
                  const isUnauth =
                    op.actorType === 'unauthenticated_security' ||
                    op.kind === 'security_event'
                  const opActive = isAdminOperationActive(op.status)
                  const deleted = isTargetDeletedOperation(op)

                  return (
                    <article
                      key={op.operationId}
                      data-task-log-card={op.operationId}
                      className="dk-mob-dl-card gap-2.5 p-3.5 shadow-[var(--shadow-sm)]"
                    >
                      <div className="flex items-start justify-between gap-2">
                        <div className="min-w-0 flex-1 space-y-1">
                          <div className="flex min-w-0 flex-wrap items-center gap-1.5">
                            <span className="inline-flex h-5 shrink-0 items-center rounded bg-[var(--elevated)] px-1.5 text-[11px] font-medium text-[var(--muted-foreground)]">
                              {formatAdminModuleLabel(op.module)}
                            </span>
                            <span className="min-w-0 break-all text-[13.5px] font-semibold text-[var(--foreground)]">
                              {formatAdminActionLabel(op.action, op.module)}
                            </span>
                            {isUnauth && (
                              <span className="inline-flex h-5 items-center gap-1 rounded border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] px-1.5 text-[10.5px] font-medium text-[var(--status-abnormal)]">
                                <ShieldAlert
                                  className="size-3 shrink-0"
                                  strokeWidth={1.75}
                                  aria-hidden="true"
                                />
                                <span>未认证安全事件</span>
                              </span>
                            )}
                          </div>
                          <div className="text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                            {formatTaskLogTimeUtc8(op.createdAtMs)}
                          </div>
                        </div>
                        <span
                          className={cn(
                            'inline-flex h-5 shrink-0 items-center gap-1 rounded-md border px-2 text-[11px] font-medium',
                            taskLogStatusBadgeClass(op.status),
                          )}
                        >
                          {opActive && (
                            <Loader2
                              className="size-3 animate-spin"
                              aria-hidden="true"
                            />
                          )}
                          <span>
                            {formatAdminOperationStatusLabel(op.status)}
                          </span>
                        </span>
                      </div>

                      <div className="min-w-0 space-y-1 text-[12.5px] text-[var(--foreground)]">
                        <div className="flex min-w-0 flex-wrap items-center gap-1.5">
                          <span className="min-w-0 break-all font-medium">
                            {op.targetLabel || op.summary || op.operationId}
                          </span>
                          {batchBadge && (
                            <span className="inline-flex h-5 shrink-0 items-center rounded bg-[var(--elevated)] px-1.5 text-[11px] font-medium text-[var(--muted-foreground)] num-tabular">
                              {batchBadge}
                            </span>
                          )}
                          {deleted && (
                            <span className="inline-flex h-5 shrink-0 items-center rounded border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)] px-1.5 text-[10.5px] text-[var(--status-limited)]">
                              已删除快照
                            </span>
                          )}
                        </div>
                        {op.summary && op.summary !== op.targetLabel && (
                          <p className="min-w-0 break-all text-[12px] text-[var(--muted-foreground)]">
                            {op.summary}
                          </p>
                        )}
                      </div>

                      <div className="flex min-w-0 flex-wrap items-center justify-between gap-2 border-t border-[var(--border)] pt-2 text-[11.5px] text-[var(--muted-foreground)]">
                        <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1 num-tabular">
                          <span>
                            耗时：{formatAdminOperationDuration(op, clockTickMs)}
                          </span>
                          <span className="font-mono-tech min-w-0 break-all">
                            {op.sourceIp || '—'}
                          </span>
                        </div>
                        <Button
                          variant="outline"
                          size="sm"
                          data-task-log-trigger={op.operationId}
                          onClick={() => handleOpenOperationDetail(op)}
                          className="h-7 gap-1 px-2.5 text-[12px]"
                        >
                          <Eye
                            className="size-3.5"
                            strokeWidth={1.75}
                            aria-hidden="true"
                          />
                          <span>查看详情</span>
                        </Button>
                      </div>
                    </article>
                  )
                })}
              </div>
            )
          ) : (
            <>
              <table className="w-full shrink-0 border-separate border-spacing-0 text-left">
                <thead className="sticky top-0 z-10 bg-[var(--card)] shadow-[inset_0_-1px_0_var(--border)]">
                  <tr>
                    <th scope="col" className={cn(thClass, 'w-[162px] px-3')}>
                      时间（UTC+8）
                    </th>
                    <th scope="col" className={cn(thClass, 'w-[96px]')}>
                      模块
                    </th>
                    <th scope="col" className={cn(thClass, 'w-[144px]')}>
                      动作
                    </th>
                    <th scope="col" className={thClass}>
                      目标 / 范围
                    </th>
                    <th scope="col" className={cn(thClass, 'w-[116px]')}>
                      结果
                    </th>
                    {showDuration && (
                      <th scope="col" className={cn(thClass, 'w-[104px]')}>
                        耗时
                      </th>
                    )}
                    {showSource && (
                      <th scope="col" className={cn(thClass, 'w-[164px]')}>
                        来源 IP / 身份
                      </th>
                    )}
                    <th
                      scope="col"
                      className="dk-col-pin h-9 w-[88px] bg-[var(--card)] px-2 text-center text-[12px] font-medium tracking-wide whitespace-nowrap text-[var(--muted-foreground)] shadow-[inset_0_-1px_0_var(--border)] [thead_&]:bg-[var(--card)]"
                    >
                      详情
                    </th>
                  </tr>
                </thead>

                <tbody>
                  {isInitialLoading
                    ? showSkeleton &&
                      Array.from({ length: 6 }, (_, idx) => (
                        <tr
                          key={`tl-skel-${idx}`}
                          data-skeleton="true"
                          aria-hidden="true"
                          className="dk-sticky-row h-10 [&:not(:last-child)>td]:border-b"
                        >
                          {Array.from({ length: colCount }, (__, colIdx) => (
                            <td
                              key={`col-${colIdx}`}
                              className={cn(
                                'h-10 border-[var(--border)] px-3 align-middle',
                                colIdx === colCount - 1 &&
                                  'dk-col-pin px-2 text-center',
                              )}
                            >
                              <div
                                className={cn(
                                  'console-skeleton h-3.5 rounded',
                                  colIdx === colCount - 1
                                    ? 'mx-auto w-14'
                                    : 'w-3/4',
                                )}
                              />
                            </td>
                          ))}
                        </tr>
                      ))
                    : items.map((op) => {
                        const batchBadge = formatBatchCountsBadge(op)
                        const isUnauth =
                          op.actorType === 'unauthenticated_security' ||
                          op.kind === 'security_event'
                        const opActive = isAdminOperationActive(op.status)
                        const deleted = isTargetDeletedOperation(op)
                        const reasonLabel = formatAccountJobReasonLabel(
                          op.reasonCode,
                        )

                        return (
                          <tr
                            key={op.operationId}
                            data-task-log-row={op.operationId}
                            className="dk-sticky-row transition-colors [&:not(:last-child)>td]:border-b"
                          >
                            <td className="border-[var(--border)] px-3 py-2 align-middle whitespace-nowrap text-[12.5px] text-[var(--muted-foreground)] num-tabular">
                              {formatTaskLogTimeUtc8(op.createdAtMs)}
                            </td>

                            <td className="border-[var(--border)] px-2.5 py-2 align-middle whitespace-nowrap">
                              <span className="inline-flex h-5 items-center rounded bg-[var(--elevated)] px-1.5 text-[11.5px] font-medium text-[var(--foreground)]">
                                {formatAdminModuleLabel(op.module)}
                              </span>
                            </td>

                            <td className="border-[var(--border)] px-2.5 py-2 align-middle">
                              <div className="flex flex-wrap items-center gap-1.5">
                                <span className="text-[13px] font-medium text-[var(--foreground)]">
                                  {formatAdminActionLabel(op.action, op.module)}
                                </span>
                                {isUnauth && !showSource && (
                                  <span
                                    title="未认证安全事件"
                                    className="inline-flex h-4 items-center gap-0.5 rounded border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] px-1 text-[10px] font-medium text-[var(--status-abnormal)]"
                                  >
                                    <ShieldAlert
                                      className="size-2.5"
                                      strokeWidth={1.75}
                                      aria-hidden="true"
                                    />
                                    <span>安全事件</span>
                                  </span>
                                )}
                              </div>
                            </td>

                            <td className="max-w-[340px] border-[var(--border)] px-2.5 py-2 align-middle">
                              <div className="min-w-0 space-y-0.5">
                                <div className="flex flex-wrap items-center gap-1.5">
                                  <span
                                    className="truncate text-[13px] font-medium text-[var(--foreground)]"
                                    title={op.targetLabel || op.summary}
                                  >
                                    {op.targetLabel ||
                                      op.summary ||
                                      op.operationId}
                                  </span>
                                  {batchBadge && (
                                    <span
                                      title={`批次成功/总计：${batchBadge}`}
                                      className="inline-flex h-5 shrink-0 items-center rounded bg-[var(--elevated)] px-1.5 text-[11px] font-medium text-[var(--muted-foreground)] num-tabular"
                                    >
                                      {batchBadge}
                                    </span>
                                  )}
                                  {deleted && (
                                    <span className="inline-flex h-5 shrink-0 items-center rounded border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)] px-1.5 text-[10.5px] font-medium text-[var(--status-limited)]">
                                      已删除快照
                                    </span>
                                  )}
                                </div>
                                <div className="dk-copyable text-[11px] leading-tight text-[var(--subtle-foreground)]">
                                  {op.summary &&
                                  op.summary !== op.targetLabel ? (
                                    <span
                                      className="max-w-[240px] truncate"
                                      title={op.summary}
                                    >
                                      {op.summary}
                                    </span>
                                  ) : (
                                    <span
                                      className="font-mono-tech max-w-[180px] truncate"
                                      title={op.operationId}
                                    >
                                      {op.operationId}
                                    </span>
                                  )}
                                  <MicroCopyButton
                                    value={op.operationId}
                                    label={`复制操作 ID ${op.operationId}`}
                                    copiedText="已复制操作 ID"
                                  />
                                </div>
                              </div>
                            </td>

                            <td className="border-[var(--border)] px-2.5 py-2 align-middle whitespace-nowrap">
                              <div className="space-y-0.5">
                                <span
                                  className={cn(
                                    'inline-flex h-5 items-center gap-1 rounded-md border px-2 text-[11px] font-medium',
                                    taskLogStatusBadgeClass(op.status),
                                  )}
                                >
                                  {opActive && (
                                    <Loader2
                                      className="size-3 animate-spin"
                                      aria-hidden="true"
                                    />
                                  )}
                                  <span>
                                    {formatAdminOperationStatusLabel(op.status)}
                                  </span>
                                </span>
                                {reasonLabel && op.status !== 'succeeded' && (
                                  <div
                                    className="max-w-[120px] truncate text-[11px] text-[var(--muted-foreground)]"
                                    title={reasonLabel}
                                  >
                                    {reasonLabel}
                                  </div>
                                )}
                              </div>
                            </td>

                            {showDuration && (
                              <td className="border-[var(--border)] px-2.5 py-2 align-middle whitespace-nowrap text-[12px] text-[var(--muted-foreground)] num-tabular">
                                {formatAdminOperationDuration(op, clockTickMs)}
                              </td>
                            )}

                            {showSource && (
                              <td className="border-[var(--border)] px-2.5 py-2 align-middle whitespace-nowrap">
                                <div className="space-y-0.5">
                                  <div className="flex items-center gap-1 text-[11.5px]">
                                    {isUnauth ? (
                                      <span className="inline-flex items-center gap-1 font-medium text-[var(--status-abnormal)]">
                                        <ShieldAlert
                                          className="size-3 shrink-0"
                                          strokeWidth={1.75}
                                          aria-hidden="true"
                                        />
                                        <span>
                                          {formatAdminActorTypeLabel(
                                            op.actorType,
                                          )}
                                        </span>
                                      </span>
                                    ) : (
                                      <span className="inline-flex items-center gap-1 text-[var(--foreground)]">
                                        <UserCheck
                                          className="size-3 shrink-0 text-[var(--muted-foreground)]"
                                          strokeWidth={1.75}
                                          aria-hidden="true"
                                        />
                                        <span>
                                          {formatAdminActorTypeLabel(
                                            op.actorType,
                                          )}
                                        </span>
                                      </span>
                                    )}
                                  </div>
                                  <div className="font-mono-tech text-[11px] text-[var(--subtle-foreground)]">
                                    {op.sourceIp || '—'}
                                  </div>
                                </div>
                              </td>
                            )}

                            <td className="dk-col-pin border-[var(--border)] px-2 py-2 align-middle text-center">
                              <Button
                                variant="ghost"
                                size="sm"
                                data-task-log-trigger={op.operationId}
                                aria-label={`查看操作详情 ${op.operationId}`}
                                onClick={() => handleOpenOperationDetail(op)}
                                className="h-7 gap-1 px-2 text-[12px] hover:text-[var(--primary-text)]"
                              >
                                <Eye
                                  className="size-3.5"
                                  strokeWidth={1.75}
                                  aria-hidden="true"
                                />
                                <span>详情</span>
                              </Button>
                            </td>
                          </tr>
                        )
                      })}
                </tbody>
              </table>

              {isEmpty && (
                <EmptyState
                  variant="table"
                  tone="neutral"
                  icon={<ClipboardList strokeWidth={1.75} />}
                  title={
                    activeHandoff
                      ? '未找到目标操作记录'
                      : hasActiveFilters
                        ? '没有符合条件的任务日志'
                        : '暂无管理操作记录'
                  }
                  description={
                    activeHandoff
                      ? '该操作可能已被清理、属于逻辑恢复前的历史代次或暂无记录，已避免展示无关条目。'
                      : hasActiveFilters
                        ? '请调整或清除上方筛选条件后重试'
                        : '管理员写操作、账号并行批次与关键安全事件将在此按时间倒序记录。'
                  }
                />
              )}
            </>
          )}
        </div>
      </div>

      {/* 固定底部分页条：严格遵循 DawmUI v4.4 页长 50 / 200 / 500 */}
      <DataTablePagination
        page={page}
        pageSize={pageSize}
        total={total}
        itemCount={items.length}
        pageSizes={ALLOWED_TASK_LOGS_PAGE_SIZES}
        disabled={!opsQuery.data}
        ariaLabel="任务日志分页"
        navAriaLabel="任务日志分页导航"
        onPageChange={handlePageChange}
        onPageSizeChange={handlePageSizeChange}
      />

      {/* 与 C02 共用详情抽屉：同步变更/安全事件走安全差异视图，批量作业走守恒计数与有界分页视图 */}
      <AdminOperationDrawer
        open={Boolean(activeDrawer?.open)}
        onOpenChange={handleDrawerOpenChange}
        mode={activeDrawer?.mode ?? 'single'}
        operations={drawerOperations}
        selectedOperationId={activeDrawer?.selectedOperationId ?? null}
        onSelectOperation={handleSelectOperationInDrawer}
        onOperationUpdated={handleOperationUpdatedFromDrawer}
        onRefreshOperations={handleManualRefresh}
        pollError={isRefreshError ? safeErrorMessage : null}
        clockTickMs={clockTickMs}
        activeBatchCount={globalActiveCount}
        onOpenActiveBatches={
          globalActiveCount > 0
            ? () => {
                setDrawerState(null)
                handleJumpToGlobalActive()
              }
            : undefined
        }
        isMobile={isMobile}
      />
    </div>
  )
}
