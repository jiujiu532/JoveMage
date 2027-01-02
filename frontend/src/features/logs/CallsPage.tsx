import * as React from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import {
  AlertTriangle,
  ArrowLeft,
  ChevronRight,
  Clock,
  FileSearch,
  Info,
  Trash2,
  X,
} from 'lucide-react'
import { toast } from 'sonner'
import { isAbortError } from '@/api/http'
import {
  containsEmbeddedCredential,
  looksLikeCredentialString,
} from '@/api/schemas'
import {
  CalendarDateRangePicker,
  type CalendarDateRangeValue,
} from '@/components/console/CalendarDateRangePicker'
import { ClearFiltersButton } from '@/components/console/ClearFiltersButton'
import { ConfirmActionDialog } from '@/components/console/ConfirmActionDialog'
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
import { useTableSelection } from '@/components/console/useTableSelection'
import {
  consumeLegacyTasksRedirectNotice,
  type LegacyTasksRedirectNotice,
} from '@/components/layout/consoleRouteNav'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import type {
  CallRecordSummary,
  CallRecordsListQuery,
  CallRecordsListResult,
} from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import { useDelayedLoading } from '@/hooks/useDelayedLoading'
import { useIsMobileViewport } from '@/hooks/useMediaQuery'
import { onForcedNavigationBypass } from '@/hooks/useUnsavedGuard'
import {
  consumeConsoleHandoff,
  hasPendingReturnSnapshot,
  peekConsoleHandoffTargetPath,
  useConsoleReturnRestore,
  type ConsoleHandoffFlowId,
} from '@/lib/consoleHandoff'
import { validateTaskIdDraft } from '@/lib/f4Query'
import { isPageAvailable } from '@/lib/navRegistry'
import {
  ALLOWED_CALLS_PAGE_SIZES,
  DEFAULT_CALLS_PAGE_SIZE,
  parseCallsPageSize,
  writeCallsPageSizePreference,
  type CallsPageSize,
} from '@/lib/preferences'
import {
  buildCallsUrlSearch,
  parseCallsUrlSearch,
  resolveNormalizedCallsSearch,
  type CallsUrlLine,
  type CallsUrlOperation,
  type CallsUrlSearch,
  type CallsUrlStatus,
} from '@/lib/routes'
import { cn } from '@/lib/utils'
import {
  CallDetailDrawer,
  type CallDrawerTarget,
} from './CallDetailDrawer'
import {
  CALLS_CHANNEL_OPTIONS,
  CALLS_HTTP_STATUS_OPTIONS,
  CALLS_OPERATION_OPTIONS,
  CALLS_SEARCH_DEBOUNCE_MS,
  CALLS_SLOW_THRESHOLD_OPTIONS,
  CALLS_STATUS_OPTIONS,
  buildCallsStatPills,
  dateRangeToUtc8Ms,
  formatCallChannelLineDisplay,
  formatCallDurationMs,
  formatCallFinalStatusMeta,
  formatCallHttpStatusMeta,
  formatCallOperationLabel,
  formatCallTimeUtc8,
  getCallsLineOptionsForChannel,
  hasHttpVsFinalOutcomeDivergence,
  isCallsLineAllowedForChannel,
  resolveSafeCallsErrorMessage,
  utc8DayStartMs,
} from './callsFormat'

export type CallsReturnSourcePath =
  | '/'
  | '/monitor'
  | '/accounts'
  | '/keys'
  | '/gallery'

export interface CallsPageProps {
  urlSearch: CallsUrlSearch
  onUpdateUrlSearch: (
    next: CallsUrlSearch,
    options?: { replace?: boolean },
  ) => void | Promise<unknown>
  onHandoffToGallery: (
    taskId: string,
    imageIndex?: number,
    focusCallId?: string,
  ) => void
  onHandoffToDebugPending: (taskId: string, focusCallId?: string) => void
  onNavigateBackToSource?: (
    path: CallsReturnSourcePath,
  ) => void | Promise<unknown>
  todayDay?: string
}

interface ActiveCallsHandoff {
  readonly handoffSeq: number
  readonly epoch: number
  readonly flowId: Extract<
    ConsoleHandoffFlowId,
    'J01' | 'J03' | 'J04' | 'J06' | 'J08'
  >
  readonly sourceLabel: string
  readonly returnPath: CallsReturnSourcePath
  readonly canNavigateBack: boolean
  readonly callId?: string
  readonly legacyTaskId?: string
  readonly sourceKind?: 'call' | 'legacy_task' | 'admin_diagnostic'
  readonly accountId?: string
  readonly apiKeyId?: string
  readonly allowBoundedRecheck?: boolean
  /** J08 仅带 legacyTaskId 时先查 /api/calls?task_id=... 的解析状态 */
  readonly j08LookupState?: 'pending' | 'single' | 'multiple' | 'legacy_fallback'
  readonly j08MatchedCount?: number
}

type CleanupScopeMode = 'selected' | 'before'
type CleanupBeforePreset = '7d' | '30d' | '90d' | 'custom'

const EMPTY_ITEMS: readonly CallRecordSummary[] = []

const CALLS_DEFAULT_COLUMNS: Record<string, boolean> = {
  apiKey: true,
  operation: true,
  model: true,
  channelLine: true,
  account: true,
  httpStatus: true,
  duration: true,
}

const CALLS_COLUMN_OPTIONS: readonly TableColumnMenuOption[] = [
  { id: 'time', label: '开始时间（UTC+8）', locked: true },
  { id: 'apiKey', label: '应用密钥' },
  { id: 'operation', label: '操作' },
  { id: 'model', label: '模型' },
  { id: 'channelLine', label: '渠道 / 线路' },
  { id: 'account', label: '账号' },
  { id: 'httpStatus', label: 'HTTP' },
  { id: 'duration', label: '耗时' },
  { id: 'finalStatus', label: '最终状态', locked: true },
  { id: 'actions', label: '详情', locked: true },
]

function isCredentialSearchValue(value: string): boolean {
  return looksLikeCredentialString(value) || containsEmbeddedCredential(value)
}

function generateCleanupIdempotencyKey(): string {
  if (
    typeof crypto !== 'undefined' &&
    typeof crypto.randomUUID === 'function'
  ) {
    return `calls-del-${crypto.randomUUID()}`
  }
  return `calls-del-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 10)}`
}

function computePresetBeforeMs(preset: '7d' | '30d' | '90d'): number {
  const days = preset === '7d' ? 7 : preset === '30d' ? 30 : 90
  return Math.max(1, Date.now() - days * 24 * 60 * 60 * 1000)
}

function describeCleanupScope(
  mode: CleanupScopeMode,
  selectedCount: number,
  beforePreset: CleanupBeforePreset,
  customBeforeDate: string,
): { valid: boolean; label: string; beforeMs?: number } {
  if (mode === 'selected') {
    return {
      valid: selectedCount > 0,
      label: `已勾选的 ${selectedCount} 条调用日志记录`,
    }
  }
  if (beforePreset === 'custom') {
    const ms = utc8DayStartMs(customBeforeDate)
    if (!ms) {
      return {
        valid: false,
        label: '请选择有效的截止日期（UTC+8）',
      }
    }
    return {
      valid: true,
      label: `早于 ${customBeforeDate} 00:00:00 (UTC+8) 的全部调用日志记录`,
      beforeMs: ms,
    }
  }
  const ms = computePresetBeforeMs(beforePreset)
  const daysLabel =
    beforePreset === '7d'
      ? '7 天前'
      : beforePreset === '30d'
        ? '30 天前'
        : '90 天前'
  return {
    valid: true,
    label: `早于 ${daysLabel}（${formatCallTimeUtc8(ms)} UTC+8 之前）的调用日志记录`,
    beforeMs: ms,
  }
}

/**
 * C04 统一「调用日志」主页面（承接 `/logs`）：
 * - DawmUI v4.4 两行扁平工具栏（零原生 `<select>` / `<input type="date">`）；
 * - 捕获降级警示条（D3）、旧 `/logs/tasks` 参数归一化提示条、J01/J03/J04/J06/J08 内存交接提示条；
 * - 受控「历史执行回查」（精确 task_id 只读回查旧执行账本）与显式「清理调用日志」（强制二次声明不触碰账本/防重/用量/产物/审计）；
 * - 13px 桌面轻字段表格 + 移动端卡片流、50/200/500 分页、150ms 延迟骨架、越界页码自动回落、统一 4 分区单抽屉。
 */
export function CallsPage({
  urlSearch,
  onUpdateUrlSearch,
  onHandoffToGallery,
  onHandoffToDebugPending,
  onNavigateBackToSource,
  todayDay,
}: CallsPageProps) {
  const { auth, dataSource } = useConsoleServices()
  const session = useAuthSession()
  const queryClient = useQueryClient()
  const isMobile = useIsMobileViewport()

  const columnVisibility = usePersistedColumnVisibility(
    'calls',
    CALLS_DEFAULT_COLUMNS,
  )

  // 1. URL 白名单参数与 50/200/500 页长归一化（绝不把定位 ID 或搜索词写入 URL）
  const operationFilter: 'all' | CallsUrlOperation =
    urlSearch.operation ?? 'all'
  const channelFilter: 'all' | 'chatgpt' | 'vivify' | 'igly' =
    urlSearch.channel ?? 'all'
  const lineFilter: 'all' | CallsUrlLine = urlSearch.line ?? 'all'
  const statusFilter: 'all' | CallsUrlStatus = urlSearch.status ?? 'all'
  const httpStatusFilter: number | null =
    urlSearch.http_status !== undefined ? urlSearch.http_status : null
  const minDurationFilter: number | null =
    urlSearch.min_duration_ms !== undefined ? urlSearch.min_duration_ms : null
  const startDate = urlSearch.start_date ?? ''
  const endDate = urlSearch.end_date ?? ''
  const page = urlSearch.page ?? 1
  const normalizedResolution = resolveNormalizedCallsSearch(urlSearch)
  const pageSize: CallsPageSize =
    urlSearch.page_size ??
    normalizedResolution.normalized.page_size ??
    DEFAULT_CALLS_PAGE_SIZE

  const lastNormalizedSigRef = React.useRef<string | null>(null)
  React.useEffect(() => {
    if (urlSearch.page_size !== undefined) {
      lastNormalizedSigRef.current = null
      return
    }
    // 存在同会话返回快照时跳过裸列表页长补齐，交由 useConsoleReturnRestore 一次性回写完整筛选与分页
    if (
      hasPendingReturnSnapshot('/logs', {
        sessionEpoch: session.sessionEpoch,
      })
    ) {
      return
    }
    const sig = JSON.stringify(urlSearch)
    if (lastNormalizedSigRef.current === sig) return
    const { normalized, needsReplace } =
      resolveNormalizedCallsSearch(urlSearch)
    if (needsReplace) {
      lastNormalizedSigRef.current = sig
      void onUpdateUrlSearch(normalized, { replace: true })
    }
  }, [urlSearch, onUpdateUrlSearch, session.sessionEpoch])

  // 2. 纯内存状态：搜索词（200ms 防抖）、跨页交接、旧重定向提示、单抽屉、回查弹层、清理弹层
  const [searchInput, setSearchInput] = React.useState('')
  const [committedSearch, setCommittedSearch] = React.useState('')
  const [credentialSearchBlocked, setCredentialSearchBlocked] =
    React.useState(false)
  const isComposingRef = React.useRef(false)
  const searchDebounceTimerRef = React.useRef<ReturnType<
    typeof setTimeout
  > | null>(null)
  const searchInputRef = React.useRef<HTMLInputElement | null>(null)
  const listScrollRef = React.useRef<HTMLDivElement | null>(null)
  const drawerTriggerRef = React.useRef<HTMLElement | null>(null)
  const handoffSeqRef = React.useRef(0)

  const [handoffState, setHandoffState] =
    React.useState<ActiveCallsHandoff | null>(null)
  const [handoffSettledEpoch, setHandoffSettledEpoch] = React.useState<
    number | null
  >(null)
  const [legacyRedirectNotice, setLegacyRedirectNotice] = React.useState<{
    epoch: number
    notice: LegacyTasksRedirectNotice
  } | null>(null)

  const [drawerState, setDrawerState] = React.useState<{
    epoch: number
    target: CallDrawerTarget
  } | null>(null)
  const [drawerRefreshVersion, setDrawerRefreshVersion] = React.useState(0)
  // 返回快照恢复目标（从 J11 /gallery 或 J12 /debug 返回时还原 URL 筛选与分页，待目标范围或末页回落就绪后再恢复滚动与焦点）
  const [pendingReturnTarget, setPendingReturnTarget] = React.useState<{
    epoch: number
    operation: 'all' | CallsUrlOperation
    channel: 'all' | 'chatgpt' | 'vivify' | 'igly'
    line: 'all' | CallsUrlLine
    status: 'all' | CallsUrlStatus
    httpStatus: number | null
    minDurationMs: number | null
    startDate: string
    endDate: string
    page: number
    pageSize: CallsPageSize
  } | null>(null)

  // 历史执行回查轻弹层
  const [legacyLookupOpen, setLegacyLookupOpen] = React.useState(false)
  const [legacyTaskIdDraft, setLegacyTaskIdDraft] = React.useState('')
  const [legacyTaskIdError, setLegacyTaskIdError] = React.useState<
    string | null
  >(null)

  // 显式清理调用日志弹层 + 二次确认
  const [cleanupDialogOpen, setCleanupDialogOpen] = React.useState(false)
  const [cleanupScopeMode, setCleanupScopeMode] =
    React.useState<CleanupScopeMode>('before')
  const [cleanupBeforePreset, setCleanupBeforePreset] =
    React.useState<CleanupBeforePreset>('30d')
  const [cleanupCustomDate, setCleanupCustomDate] = React.useState('')
  const [cleanupConfirmOpen, setCleanupConfirmOpen] = React.useState(false)
  const [cleanupSubmitting, setCleanupSubmitting] = React.useState(false)
  const cleanupAbortRef = React.useRef<AbortController | null>(null)

  const [manualRefreshing, setManualRefreshing] = React.useState(false)

  const mountedRef = React.useRef(true)
  const sessionEpochRef = React.useRef(session.sessionEpoch)
  const lastPageFallbackScopeRef = React.useRef<string | null>(null)
  React.useLayoutEffect(() => {
    sessionEpochRef.current = session.sessionEpoch
  })

  const clearSearchDebounceTimer = React.useCallback(() => {
    if (searchDebounceTimerRef.current !== null) {
      clearTimeout(searchDebounceTimerRef.current)
      searchDebounceTimerRef.current = null
    }
  }, [])

  React.useEffect(() => {
    mountedRef.current = true
    const wipeEphemeral = () => {
      clearSearchDebounceTimer()
      cleanupAbortRef.current?.abort()
      cleanupAbortRef.current = null
      lastPageFallbackScopeRef.current = null
      setSearchInput('')
      setCommittedSearch('')
      setCredentialSearchBlocked(false)
      setHandoffState(null)
      setHandoffSettledEpoch(null)
      setLegacyRedirectNotice(null)
      setDrawerState(null)
      setPendingReturnTarget(null)
      setLegacyLookupOpen(false)
      setLegacyTaskIdDraft('')
      setLegacyTaskIdError(null)
      setCleanupDialogOpen(false)
      setCleanupConfirmOpen(false)
      setCleanupSubmitting(false)
      setManualRefreshing(false)
    }
    let lastEpoch = auth.getSession().sessionEpoch
    let lastAuth = auth.getSession().authenticated
    const unsubAuth = auth.subscribe(() => {
      const next = auth.getSession()
      if (next.sessionEpoch !== lastEpoch || next.authenticated !== lastAuth) {
        lastEpoch = next.sessionEpoch
        lastAuth = next.authenticated
        wipeEphemeral()
      }
    })
    const unsubBypass = onForcedNavigationBypass(wipeEphemeral)
    const handlePageHide = () => wipeEphemeral()
    if (typeof window !== 'undefined') {
      window.addEventListener('pagehide', handlePageHide)
    }
    return () => {
      mountedRef.current = false
      clearSearchDebounceTimer()
      cleanupAbortRef.current?.abort()
      unsubAuth()
      unsubBypass()
      if (typeof window !== 'undefined') {
        window.removeEventListener('pagehide', handlePageHide)
      }
    }
  }, [auth, clearSearchDebounceTimer])

  // 3. 挂载消费跨页交接（J01 / J03 / J04 / J06 / J08）与旧 /logs/tasks 重定向提示（StrictMode 安全微任务）
  React.useEffect(() => {
    if (!session.authenticated) return
    let cancelled = false
    const currentEpoch = session.sessionEpoch
    void Promise.resolve().then(() => {
      if (cancelled) return

      const redirectNotice = consumeLegacyTasksRedirectNotice(currentEpoch)
      if (redirectNotice) {
        setLegacyRedirectNotice({
          epoch: currentEpoch,
          notice: redirectNotice,
        })
      }

      const consumed = consumeConsoleHandoff(
        ['J01', 'J03', 'J04', 'J06', 'J08'],
        { sessionEpoch: currentEpoch },
      )
      setHandoffSettledEpoch(currentEpoch)
      if (!consumed) return

      const payload = consumed.payload
      handoffSeqRef.current += 1
      const handoffSeq = handoffSeqRef.current
      if (payload.flowId === 'J01') {
        const allowRecheck = payload.allowBoundedRecheck !== false
        setHandoffState({
          handoffSeq,
          epoch: currentEpoch,
          flowId: 'J01',
          sourceLabel: '概览',
          returnPath: '/',
          canNavigateBack: isPageAvailable('overview'),
          callId: payload.callId,
          legacyTaskId: payload.legacyTaskId,
          allowBoundedRecheck: allowRecheck,
        })
        if (payload.callId) {
          setDrawerState({
            epoch: currentEpoch,
            target: {
              kind: 'call',
              callId: payload.callId,
              allowBoundedRecheck: allowRecheck,
            },
          })
        } else if (payload.legacyTaskId) {
          setDrawerState({
            epoch: currentEpoch,
            target: {
              kind: 'legacy_task',
              taskId: payload.legacyTaskId,
              sourceKind: 'legacy_task',
            },
          })
        }
      } else if (payload.flowId === 'J03') {
        setHandoffState({
          handoffSeq,
          epoch: currentEpoch,
          flowId: 'J03',
          sourceLabel: '实时监控',
          returnPath: '/monitor',
          canNavigateBack: isPageAvailable('monitor'),
          callId: payload.callId,
          allowBoundedRecheck: payload.allowBoundedRecheck !== false,
        })
        setDrawerState({
          epoch: currentEpoch,
          target: {
            kind: 'call',
            callId: payload.callId,
            allowBoundedRecheck: payload.allowBoundedRecheck !== false,
          },
        })
      } else if (payload.flowId === 'J04') {
        setHandoffState({
          handoffSeq,
          epoch: currentEpoch,
          flowId: 'J04',
          sourceLabel: '账号管理',
          returnPath: '/accounts',
          canNavigateBack: isPageAvailable('accounts'),
          accountId: payload.accountId,
        })
      } else if (payload.flowId === 'J06') {
        setHandoffState({
          handoffSeq,
          epoch: currentEpoch,
          flowId: 'J06',
          sourceLabel: 'API 密钥',
          returnPath: '/keys',
          canNavigateBack: isPageAvailable('keys'),
          apiKeyId: payload.keyId,
        })
      } else if (payload.flowId === 'J08') {
        const isAdminDiagnostic = payload.sourceKind === 'admin_diagnostic'
        const needsTaskCallsLookup =
          !isAdminDiagnostic &&
          !payload.callId &&
          Boolean(payload.legacyTaskId)
        setHandoffState({
          handoffSeq,
          epoch: currentEpoch,
          flowId: 'J08',
          sourceLabel: '图片管理',
          returnPath: '/gallery',
          canNavigateBack: isPageAvailable('gallery'),
          callId: payload.callId,
          legacyTaskId: payload.legacyTaskId,
          sourceKind: payload.sourceKind,
          ...(needsTaskCallsLookup ? { j08LookupState: 'pending' } : {}),
        })
        if (payload.callId && !isAdminDiagnostic) {
          setDrawerState({
            epoch: currentEpoch,
            target: { kind: 'call', callId: payload.callId },
          })
        } else if (isAdminDiagnostic && payload.legacyTaskId) {
          setDrawerState({
            epoch: currentEpoch,
            target: {
              kind: 'legacy_task',
              taskId: payload.legacyTaskId,
              sourceKind: 'admin_diagnostic',
            },
          })
        }
        // 注：仅带 legacyTaskId 且非 admin_diagnostic 时，先走 GET /api/calls?task_id=...
        // 待首轮返回后按 1 条 / ≥2 条多请求共享 / 0 条精准决策，绝不提前盲开历史账本或猜测唯一发起者
      }
    })
    return () => {
      cancelled = true
    }
  }, [session.authenticated, session.sessionEpoch])

  const needsHandoffSettle =
    session.authenticated &&
    handoffSettledEpoch !== session.sessionEpoch &&
    peekConsoleHandoffTargetPath() === '/logs'

  const activeHandoff =
    session.authenticated && handoffState?.epoch === session.sessionEpoch
      ? handoffState
      : null
  const activeLegacyRedirectNotice =
    session.authenticated &&
    legacyRedirectNotice?.epoch === session.sessionEpoch
      ? legacyRedirectNotice.notice
      : null
  const activeDrawerTarget =
    session.authenticated && drawerState?.epoch === session.sessionEpoch
      ? drawerState.target
      : null

  // 4. 构建查询参数与作用域键
  const apiQuery = React.useMemo<CallRecordsListQuery>(() => {
    const query: CallRecordsListQuery = {
      page,
      pageSize,
    }
    if (operationFilter !== 'all') query.operation = operationFilter
    if (channelFilter !== 'all') query.channel = channelFilter
    if (lineFilter !== 'all') query.line = lineFilter
    if (statusFilter !== 'all') query.status = statusFilter
    if (httpStatusFilter !== null) query.httpStatus = httpStatusFilter
    if (minDurationFilter !== null) query.minDurationMs = minDurationFilter

    const { startMs, endMs } = dateRangeToUtc8Ms(startDate, endDate)
    if (startMs !== undefined) query.startMs = startMs
    if (endMs !== undefined) query.endMs = endMs

    if (activeHandoff?.callId) {
      query.callId = activeHandoff.callId
    }
    if (
      activeHandoff?.flowId === 'J08' &&
      !activeHandoff.callId &&
      activeHandoff.legacyTaskId &&
      activeHandoff.sourceKind !== 'admin_diagnostic'
    ) {
      query.taskId = activeHandoff.legacyTaskId
    }
    if (activeHandoff?.accountId) {
      query.accountId = activeHandoff.accountId
    }
    if (activeHandoff?.apiKeyId) {
      query.apiKeyId = activeHandoff.apiKeyId
    }

    const cleanQ = committedSearch.trim()
    if (cleanQ) {
      query.q = cleanQ
    }

    return query
  }, [
    page,
    pageSize,
    operationFilter,
    channelFilter,
    lineFilter,
    statusFilter,
    httpStatusFilter,
    minDurationFilter,
    startDate,
    endDate,
    activeHandoff,
    committedSearch,
  ])

  const filterScopeKey = React.useMemo(
    () =>
      JSON.stringify({
        op: apiQuery.operation ?? '',
        ch: apiQuery.channel ?? '',
        ln: apiQuery.line ?? '',
        st: apiQuery.status ?? '',
        hs: apiQuery.httpStatus ?? '',
        md: apiQuery.minDurationMs ?? '',
        sd: startDate,
        ed: endDate,
        p: page,
        ps: pageSize,
        q: apiQuery.q ?? '',
        cid: apiQuery.callId ?? '',
        tid: apiQuery.taskId ?? '',
        aid: apiQuery.accountId ?? '',
        kid: apiQuery.apiKeyId ?? '',
      }),
    [apiQuery, startDate, endDate, page, pageSize],
  )

  const fallbackScopeKey = React.useMemo(
    () =>
      JSON.stringify({
        e: session.sessionEpoch,
        op: apiQuery.operation ?? '',
        ch: apiQuery.channel ?? '',
        ln: apiQuery.line ?? '',
        st: apiQuery.status ?? '',
        hs: apiQuery.httpStatus ?? '',
        md: apiQuery.minDurationMs ?? '',
        sd: startDate,
        ed: endDate,
        ps: pageSize,
        q: apiQuery.q ?? '',
        cid: apiQuery.callId ?? '',
        tid: apiQuery.taskId ?? '',
        aid: apiQuery.accountId ?? '',
        kid: apiQuery.apiKeyId ?? '',
      }),
    [session.sessionEpoch, apiQuery, startDate, endDate, pageSize],
  )

  const queryKey = React.useMemo(
    () => ['calls-list', session.sessionEpoch, filterScopeKey] as const,
    [session.sessionEpoch, filterScopeKey],
  )

  const callsQuery = useQuery<CallRecordsListResult>({
    queryKey,
    queryFn: ({ signal }) => {
      if (typeof dataSource.listCalls !== 'function') {
        throw new Error('当前数据源未提供调用日志列表接口。')
      }
      return dataSource.listCalls(apiQuery, signal)
    },
    enabled:
      session.authenticated &&
      !needsHandoffSettle &&
      typeof dataSource.listCalls === 'function',
    retry: false,
    refetchOnWindowFocus: false,
  })

  const items = callsQuery.data?.items ?? EMPTY_ITEMS
  const total = callsQuery.data?.total ?? 0
  const summary = callsQuery.data?.summary
  const captureHealth = callsQuery.data?.captureHealth
  const isInitialLoading = callsQuery.isPending && !callsQuery.data
  const showSkeleton = useDelayedLoading(isInitialLoading, 150)
  const isRefreshError = Boolean(callsQuery.isError && callsQuery.data)
  const loadErrorMessage = callsQuery.isError
    ? resolveSafeCallsErrorMessage(callsQuery.error)
    : ''

  // 当前页多选（作用域变动自动清选、列表刷新与当前页取交集）
  const visibleCallIds = React.useMemo(
    () => items.map((item) => item.callId),
    [items],
  )
  const selection = useTableSelection({
    visibleIds: visibleCallIds,
    resetKey: `${session.sessionEpoch}|${filterScopeKey}`,
  })

  // J08 图库「查看来源」仅带 legacyTaskId 时：按 task_id 查完 /api/calls 首轮结果后精准决策
  const pendingJ08TaskId =
    activeHandoff?.flowId === 'J08' &&
    !activeHandoff.callId &&
    activeHandoff.legacyTaskId &&
    activeHandoff.sourceKind !== 'admin_diagnostic' &&
    activeHandoff.j08LookupState === 'pending'
      ? activeHandoff.legacyTaskId
      : null

  React.useEffect(() => {
    if (
      !pendingJ08TaskId ||
      !activeHandoff ||
      apiQuery.taskId !== pendingJ08TaskId ||
      callsQuery.isFetching ||
      !callsQuery.isSuccess ||
      !callsQuery.data
    ) {
      return
    }
    const seq = activeHandoff.handoffSeq
    const epoch = activeHandoff.epoch
    const matchedItems = callsQuery.data.items
    const matchedTotal = Math.max(callsQuery.data.total, matchedItems.length)

    let cancelled = false
    void Promise.resolve().then(() => {
      if (cancelled || !mountedRef.current || sessionEpochRef.current !== epoch) {
        return
      }
      if (matchedTotal === 1 && matchedItems.length === 1) {
        const singleCallId = matchedItems[0]!.callId
        setHandoffState((prev) =>
          prev && prev.handoffSeq === seq
            ? { ...prev, j08LookupState: 'single', j08MatchedCount: 1 }
            : prev,
        )
        setDrawerState({
          epoch,
          target: { kind: 'call', callId: singleCallId },
        })
      } else if (matchedTotal >= 2) {
        // 多请求共享同一执行任务：保持列表展示全部关联调用，绝不猜测唯一发起者
        setHandoffState((prev) =>
          prev && prev.handoffSeq === seq
            ? {
                ...prev,
                j08LookupState: 'multiple',
                j08MatchedCount: matchedTotal,
              }
            : prev,
        )
      } else if (matchedTotal === 0) {
        // 无调用记录的历史执行任务：回退打开历史执行账本只读抽屉
        setHandoffState((prev) =>
          prev && prev.handoffSeq === seq
            ? {
                ...prev,
                j08LookupState: 'legacy_fallback',
                j08MatchedCount: 0,
              }
            : prev,
        )
        setDrawerState({
          epoch,
          target: {
            kind: 'legacy_task',
            taskId: pendingJ08TaskId,
            sourceKind: 'legacy_task',
          },
        })
      }
    })
    return () => {
      cancelled = true
    }
  }, [
    pendingJ08TaskId,
    activeHandoff,
    apiQuery.taskId,
    callsQuery.isFetching,
    callsQuery.isSuccess,
    callsQuery.data,
  ])

  // 返回快照恢复匹配与 DOM 就绪门禁
  const activeReturnTarget =
    pendingReturnTarget && pendingReturnTarget.epoch === session.sessionEpoch
      ? pendingReturnTarget
      : null
  const maxAvailablePageForReturn = callsQuery.data
    ? Math.max(1, Math.ceil(callsQuery.data.total / Math.max(1, pageSize)))
    : null
  const isCurrentPageOutOfBounds =
    maxAvailablePageForReturn !== null && page > maxAvailablePageForReturn
  const returnPageMatched =
    !activeReturnTarget ||
    (!isCurrentPageOutOfBounds &&
      (page === activeReturnTarget.page ||
        (maxAvailablePageForReturn !== null &&
          activeReturnTarget.page > maxAvailablePageForReturn &&
          page === maxAvailablePageForReturn)))
  const returnTargetMatched =
    !activeReturnTarget ||
    (operationFilter === activeReturnTarget.operation &&
      channelFilter === activeReturnTarget.channel &&
      lineFilter === activeReturnTarget.line &&
      statusFilter === activeReturnTarget.status &&
      httpStatusFilter === activeReturnTarget.httpStatus &&
      minDurationFilter === activeReturnTarget.minDurationMs &&
      startDate === activeReturnTarget.startDate &&
      endDate === activeReturnTarget.endDate &&
      pageSize === activeReturnTarget.pageSize &&
      returnPageMatched)
  const returnDomReady =
    Boolean(callsQuery.data) && !callsQuery.isFetching && returnTargetMatched

  useConsoleReturnRestore('/logs', {
    sessionEpoch: session.sessionEpoch,
    ready: session.authenticated && !needsHandoffSettle,
    domReady: returnDomReady,
    onRestoreSnapshot: (snapshot) => {
      const parsedFilters = parseCallsUrlSearch({
        operation: snapshot.filters.operation,
        channel: snapshot.filters.channel,
        line: snapshot.filters.line,
        status: snapshot.filters.status,
        http_status: snapshot.filters.http_status,
        min_duration_ms: snapshot.filters.min_duration_ms,
        start_date: snapshot.filters.start_date,
        end_date: snapshot.filters.end_date,
      })
      const nextPageSize =
        snapshot.pageSize !== undefined
          ? (parseCallsPageSize(snapshot.pageSize) ?? pageSize)
          : pageSize
      const nextPage =
        typeof snapshot.page === 'number' && snapshot.page >= 1
          ? snapshot.page
          : 1
      const targetUrlSearch = buildCallsUrlSearch({
        operation: parsedFilters.operation ?? 'all',
        channel: parsedFilters.channel ?? 'all',
        line: parsedFilters.line ?? 'all',
        status: parsedFilters.status ?? 'all',
        httpStatus:
          parsedFilters.http_status !== undefined
            ? parsedFilters.http_status
            : null,
        minDurationMs:
          parsedFilters.min_duration_ms !== undefined
            ? parsedFilters.min_duration_ms
            : null,
        startDate: parsedFilters.start_date ?? '',
        endDate: parsedFilters.end_date ?? '',
        page: nextPage,
        pageSize: nextPageSize,
      })

      setPendingReturnTarget({
        epoch: sessionEpochRef.current,
        operation: targetUrlSearch.operation ?? 'all',
        channel: targetUrlSearch.channel ?? 'all',
        line: targetUrlSearch.line ?? 'all',
        status: targetUrlSearch.status ?? 'all',
        httpStatus:
          targetUrlSearch.http_status !== undefined
            ? targetUrlSearch.http_status
            : null,
        minDurationMs:
          targetUrlSearch.min_duration_ms !== undefined
            ? targetUrlSearch.min_duration_ms
            : null,
        startDate: targetUrlSearch.start_date ?? '',
        endDate: targetUrlSearch.end_date ?? '',
        page: targetUrlSearch.page ?? 1,
        pageSize: targetUrlSearch.page_size ?? nextPageSize,
      })
      void onUpdateUrlSearch(targetUrlSearch, { replace: true })

      // 从 J12 待核验返回后立即触发只读重拉以同步最新最终执行状态（不改写首次 HTTP）
      setDrawerRefreshVersion((prev) => prev + 1)
      void queryClient.invalidateQueries({
        queryKey: ['calls-list', sessionEpochRef.current],
      })
    },
  })

  React.useEffect(() => {
    if (!activeReturnTarget || !returnDomReady) return
    let cancelled = false
    void Promise.resolve().then(() => {
      if (!cancelled) setPendingReturnTarget(null)
    })
    return () => {
      cancelled = true
    }
  }, [activeReturnTarget, returnDomReady])

  // 越界页码自动 replace 回落至有效末页
  React.useEffect(() => {
    if (!callsQuery.data || callsQuery.isFetching) return
    const safeTotalPages = Math.max(
      1,
      Math.ceil(callsQuery.data.total / Math.max(1, pageSize)),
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
      buildCallsUrlSearch({
        operation: operationFilter,
        channel: channelFilter,
        line: lineFilter,
        status: statusFilter,
        httpStatus: httpStatusFilter,
        minDurationMs: minDurationFilter,
        startDate,
        endDate,
        page: safeTotalPages,
        pageSize,
      }),
      { replace: true },
    )
  }, [
    callsQuery.data,
    callsQuery.isFetching,
    page,
    pageSize,
    fallbackScopeKey,
    operationFilter,
    channelFilter,
    lineFilter,
    statusFilter,
    httpStatusFilter,
    minDurationFilter,
    startDate,
    endDate,
    onUpdateUrlSearch,
  ])

  // 5. 筛选与分页交互
  const updateUrlFilters = React.useCallback(
    (overrides: {
      operation?: 'all' | CallsUrlOperation
      channel?: 'all' | 'chatgpt' | 'vivify' | 'igly'
      line?: 'all' | CallsUrlLine
      status?: 'all' | CallsUrlStatus
      httpStatus?: number | null
      minDurationMs?: number | null
      startDate?: string
      endDate?: string
      page?: number
      pageSize?: CallsPageSize
    }) => {
      void onUpdateUrlSearch(
        buildCallsUrlSearch({
          operation: overrides.operation ?? operationFilter,
          channel: overrides.channel ?? channelFilter,
          line: overrides.line ?? lineFilter,
          status: overrides.status ?? statusFilter,
          httpStatus:
            overrides.httpStatus !== undefined
              ? overrides.httpStatus
              : httpStatusFilter,
          minDurationMs:
            overrides.minDurationMs !== undefined
              ? overrides.minDurationMs
              : minDurationFilter,
          startDate: overrides.startDate ?? startDate,
          endDate: overrides.endDate ?? endDate,
          page: overrides.page ?? 1,
          pageSize: overrides.pageSize ?? pageSize,
        }),
      )
    },
    [
      operationFilter,
      channelFilter,
      lineFilter,
      statusFilter,
      httpStatusFilter,
      minDurationFilter,
      startDate,
      endDate,
      pageSize,
      onUpdateUrlSearch,
    ],
  )

  const handleDateRangeChange = (next: CalendarDateRangeValue) => {
    updateUrlFilters({
      startDate: next.startDate,
      endDate: next.endDate,
      page: 1,
    })
  }

  const commitSearchValue = React.useCallback(
    (rawVal: string) => {
      const trimmed = rawVal.trim()
      if (trimmed && isCredentialSearchValue(trimmed)) {
        setCredentialSearchBlocked(true)
        return
      }
      setCredentialSearchBlocked(false)
      setCommittedSearch(trimmed)
      if (page !== 1) {
        updateUrlFilters({ page: 1 })
      }
    },
    [page, updateUrlFilters],
  )

  const handleSearchChange = (nextVal: string) => {
    setSearchInput(nextVal)
    clearSearchDebounceTimer()
    const trimmed = nextVal.trim()
    if (trimmed && isCredentialSearchValue(trimmed)) {
      setCredentialSearchBlocked(true)
      return
    }
    setCredentialSearchBlocked(false)
    if (isComposingRef.current) return
    searchDebounceTimerRef.current = setTimeout(() => {
      searchDebounceTimerRef.current = null
      commitSearchValue(nextVal)
    }, CALLS_SEARCH_DEBOUNCE_MS)
  }

  const handleSearchClear = () => {
    clearSearchDebounceTimer()
    setSearchInput('')
    setCommittedSearch('')
    setCredentialSearchBlocked(false)
    if (page !== 1) {
      updateUrlFilters({ page: 1 })
    }
  }

  const handleClearAllFilters = () => {
    clearSearchDebounceTimer()
    setSearchInput('')
    setCommittedSearch('')
    setCredentialSearchBlocked(false)
    setHandoffState(null)
    void onUpdateUrlSearch(
      buildCallsUrlSearch({
        page: 1,
        pageSize,
      }),
    )
  }

  const handlePageChange = (nextPage: number) => {
    if (nextPage === page) return
    listScrollRef.current?.scrollTo({ top: 0 })
    updateUrlFilters({ page: nextPage })
  }

  const handlePageSizeChange = (nextSize: number) => {
    const parsed = parseCallsPageSize(nextSize)
    if (!parsed) return
    writeCallsPageSizePreference(parsed)
    listScrollRef.current?.scrollTo({ top: 0 })
    updateUrlFilters({ page: 1, pageSize: parsed })
  }

  const handleManualRefresh = async () => {
    setManualRefreshing(true)
    try {
      await callsQuery.refetch()
    } finally {
      if (mountedRef.current) {
        setManualRefreshing(false)
      }
    }
  }

  // 6. 受控「历史执行回查」提交
  const handleSubmitLegacyLookup = (event: React.FormEvent) => {
    event.preventDefault()
    const trimmed = legacyTaskIdDraft.trim()
    if (isCredentialSearchValue(trimmed)) {
      setLegacyTaskIdError('不支持输入凭据原文作为历史任务 ID。')
      return
    }
    const validation = validateTaskIdDraft(trimmed)
    if (!validation.valid || validation.isClear) {
      setLegacyTaskIdError(
        validation.valid ? '请输入精确的历史图片任务 ID（task_id）' : validation.error,
      )
      return
    }
    setLegacyTaskIdError(null)
    setLegacyLookupOpen(false)
    setLegacyTaskIdDraft('')
    setDrawerState({
      epoch: session.sessionEpoch,
      target: {
        kind: 'legacy_task',
        taskId: validation.taskId,
        sourceKind: 'legacy_task',
      },
    })
  }

  // 7. 显式「清理调用日志」
  const canDeleteCalls = typeof dataSource.deleteCalls === 'function'
  const cleanupDescriptor = describeCleanupScope(
    cleanupScopeMode,
    selection.selectedCount,
    cleanupBeforePreset,
    cleanupCustomDate,
  )

  const handleOpenCleanupDialog = () => {
    if (!canDeleteCalls || isRefreshError) return
    setCleanupScopeMode(selection.selectedCount > 0 ? 'selected' : 'before')
    setCleanupBeforePreset('30d')
    setCleanupCustomDate('')
    setCleanupDialogOpen(true)
  }

  const handleConfirmCleanup = async () => {
    if (
      cleanupSubmitting ||
      !canDeleteCalls ||
      typeof dataSource.deleteCalls !== 'function' ||
      !cleanupDescriptor.valid
    ) {
      return
    }
    cleanupAbortRef.current?.abort()
    const controller = new AbortController()
    cleanupAbortRef.current = controller
    const startEpoch = session.sessionEpoch

    setCleanupSubmitting(true)
    try {
      const res = await dataSource.deleteCalls(
        cleanupScopeMode === 'selected'
          ? {
              callIds: selection.selectedList,
              idempotencyKey: generateCleanupIdempotencyKey(),
            }
          : {
              beforeMs: cleanupDescriptor.beforeMs!,
              idempotencyKey: generateCleanupIdempotencyKey(),
            },
        controller.signal,
      )
      if (
        !mountedRef.current ||
        controller.signal.aborted ||
        sessionEpochRef.current !== startEpoch
      ) {
        return
      }
      setCleanupConfirmOpen(false)
      setCleanupDialogOpen(false)
      selection.clearSelection()
      toast.success(
        `已清理 ${res.removed} 条调用日志记录（任务账本、防重事实、用量、图片产物与管理审计均未受影响）`,
      )
      await callsQuery.refetch()
    } catch (err) {
      if (
        !mountedRef.current ||
        controller.signal.aborted ||
        isAbortError(err) ||
        sessionEpochRef.current !== startEpoch
      ) {
        return
      }
      toast.error(
        resolveSafeCallsErrorMessage(err, '清理调用日志失败，请核对后重试。'),
      )
    } finally {
      if (cleanupAbortRef.current === controller) {
        cleanupAbortRef.current = null
      }
      if (mountedRef.current) {
        setCleanupSubmitting(false)
      }
    }
  }

  const hasActiveFilters =
    operationFilter !== 'all' ||
    channelFilter !== 'all' ||
    lineFilter !== 'all' ||
    statusFilter !== 'all' ||
    httpStatusFilter !== null ||
    minDurationFilter !== null ||
    Boolean(startDate) ||
    Boolean(endDate) ||
    committedSearch.length > 0 ||
    activeHandoff !== null

  const statPills = React.useMemo(
    () => buildCallsStatPills(summary),
    [summary],
  )

  const totalDroppedCount = captureHealth
    ? captureHealth.droppedFull +
      captureHealth.droppedWriteFailed +
      captureHealth.droppedPaused
    : 0

  const showApiKeyCol = columnVisibility.visible.apiKey !== false
  const showOperationCol = columnVisibility.visible.operation !== false
  const showModelCol = columnVisibility.visible.model !== false
  const showChannelLineCol = columnVisibility.visible.channelLine !== false
  const showAccountCol = columnVisibility.visible.account !== false
  const showHttpCol = columnVisibility.visible.httpStatus !== false
  const showDurationCol = columnVisibility.visible.duration !== false

  const openCallDetail = (
    callId: string,
    triggerEl: HTMLElement | null,
  ) => {
    drawerTriggerRef.current = triggerEl
    setDrawerState({
      epoch: session.sessionEpoch,
      target: { kind: 'call', callId },
    })
  }

  return (
    <div
      data-testid="calls-page"
      className={cn(
        'flex min-w-0 flex-col',
        !isMobile && 'h-full min-h-0 flex-1',
      )}
    >
      {/* D3 捕获降级显式警示条：严禁隐藏日志缺口 */}
      {captureHealth?.degraded && (
        <div
          role="alert"
          data-testid="calls-capture-degraded-banner"
          className="mb-2.5 flex shrink-0 flex-wrap items-start gap-2 rounded-xl border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/60 px-3.5 py-2.5 text-[12.5px] text-[var(--foreground)]"
        >
          <AlertTriangle
            className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
            strokeWidth={1.75}
            aria-hidden="true"
          />
          <div className="min-w-0 flex-1 space-y-0.5">
            <div className="font-semibold text-[var(--status-abnormal)]">
              调用日志异步捕获存在降级丢弃（可能存在观测缺口，不影响业务与计量账本）
            </div>
            <p className="text-[12px] text-[var(--muted-foreground)] num-tabular">
              累计丢弃 {totalDroppedCount} 条（队列满 {captureHealth.droppedFull}{' '}
              · 写入失败 {captureHealth.droppedWriteFailed} · 维护暂停{' '}
              {captureHealth.droppedPaused}）
              {captureHealth.firstDegradedAtMs || captureHealth.lastDegradedAtMs
                ? ` · 最近降级窗口：${formatCallTimeUtc8(captureHealth.firstDegradedAtMs)} → ${formatCallTimeUtc8(captureHealth.lastDegradedAtMs)}`
                : ''}
            </p>
          </div>
        </div>
      )}

      {/* 旧 /logs/tasks 参数归一化温和提示条 */}
      {activeLegacyRedirectNotice && (
        <div
          role="status"
          data-testid="calls-legacy-redirect-banner"
          className="mb-2.5 flex shrink-0 items-start justify-between gap-2 rounded-xl border border-[var(--status-info-border)] bg-[var(--status-info-bg)]/50 px-3.5 py-2 text-[12px] text-[var(--foreground)]"
        >
          <div className="flex min-w-0 items-start gap-2">
            <Info
              className="mt-0.5 size-4 shrink-0 text-[var(--status-info)]"
              strokeWidth={1.75}
              aria-hidden="true"
            />
            <div className="min-w-0 space-y-0.5">
              <p className="font-medium">
                旧「图片任务」链接已切换至「调用日志（全部图片）」视图
              </p>
              <p className="text-[var(--muted-foreground)]">
                {[
                  ...activeLegacyRedirectNotice.normalizedNotes,
                  activeLegacyRedirectNotice.strippedSensitiveCount > 0
                    ? `已安全剥离 ${activeLegacyRedirectNotice.strippedSensitiveCount} 项非白名单或敏感查询参数`
                    : '',
                ]
                  .filter(Boolean)
                  .join('；') || '部分旧参数已按调用日志白名单安全归一化。'}
              </p>
            </div>
          </div>
          <Button
            type="button"
            variant="ghost"
            size="icon-sm"
            aria-label="关闭旧链接迁移提示"
            onClick={() => setLegacyRedirectNotice(null)}
            className="size-6 shrink-0"
          >
            <X className="size-3.5" strokeWidth={1.75} aria-hidden="true" />
          </Button>
        </div>
      )}

      {/* 跨页内存交接提示条（J01 / J03 / J04 / J06 / J08，绝不将定位 ID 写入 URL） */}
      {activeHandoff && (
        <div
          role="status"
          data-testid="calls-handoff-banner"
          className="mb-2.5 flex shrink-0 flex-wrap items-center justify-between gap-2 rounded-xl border border-[var(--primary-soft-border)] bg-[var(--primary-soft)]/45 px-3.5 py-2 text-[12px] text-[var(--foreground)]"
        >
          <div className="flex min-w-0 flex-wrap items-center gap-1.5">
            <Badge variant="primary">来自{activeHandoff.sourceLabel}</Badge>
            {activeHandoff.accountId && (
              <span className="min-w-0 break-all">
                已按不透明账号 ID 精确筛选：
                <code className="ml-1 min-w-0 break-all font-mono-tech">
                  {activeHandoff.accountId}
                </code>
              </span>
            )}
            {activeHandoff.apiKeyId && (
              <span className="min-w-0 break-all">
                已按稳定密钥 ID 精确筛选：
                <code className="ml-1 min-w-0 break-all font-mono-tech">
                  {activeHandoff.apiKeyId}
                </code>
              </span>
            )}
            {activeHandoff.callId && (
              <span className="min-w-0 break-all">
                已精确定位调用记录：
                <code className="ml-1 min-w-0 break-all font-mono-tech">
                  {activeHandoff.callId}
                </code>
              </span>
            )}
            {!activeHandoff.callId && activeHandoff.legacyTaskId && (
              <span className="min-w-0 break-all">
                {activeHandoff.j08LookupState === 'multiple' ? (
                  <>
                    共有 {activeHandoff.j08MatchedCount ?? items.length}{' '}
                    笔请求关联该图片任务，已全部列出供核对（不猜测唯一发起者）：
                  </>
                ) : activeHandoff.j08LookupState === 'pending' ? (
                  <>正在按图片任务 ID 检索关联调用记录：</>
                ) : activeHandoff.j08LookupState === 'single' ? (
                  <>已按图片任务 ID 精确命中关联调用记录：</>
                ) : activeHandoff.sourceKind === 'admin_diagnostic' ? (
                  <>已打开管理员单图检测执行记录：</>
                ) : (
                  <>已打开历史执行账本：</>
                )}
                <code className="ml-1 min-w-0 break-all font-mono-tech">
                  {activeHandoff.legacyTaskId}
                </code>
              </span>
            )}
          </div>
          <div className="flex shrink-0 items-center gap-1.5">
            {activeHandoff.canNavigateBack && onNavigateBackToSource && (
              <Button
                type="button"
                variant="outline"
                size="sm"
                onClick={() =>
                  void onNavigateBackToSource(activeHandoff.returnPath)
                }
                className="h-7 gap-1 px-2.5 text-[11.5px]"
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
              type="button"
              variant="ghost"
              size="sm"
              onClick={() => setHandoffState(null)}
              className="h-7 px-2 text-[11.5px]"
            >
              清除定位筛选
            </Button>
          </div>
        </div>
      )}

      {/* 主表容器（桌面固定台账单表体滚动 + 底部分页常驻；移动端自然流） */}
      <section
        aria-label="调用日志列表"
        className={cn(
          'flex min-w-0 flex-col overflow-hidden rounded-xl border border-[var(--border)] bg-[var(--card)] shadow-[var(--elevation-sm)]',
          !isMobile && 'min-h-0 flex-1',
        )}
      >
        {/* DawmUI v4.4 两行扁平工具栏 */}
        <div
          role="region"
          aria-label="调用日志筛选与操作工具栏"
          className="flex shrink-0 flex-col gap-2 border-b border-[var(--border)] px-3.5 py-2.5"
        >
          {/* Row 1：左侧时间/枚举/搜索/清除 + 右侧历史执行回查/清理调用日志 */}
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex min-w-0 flex-1 flex-wrap items-center gap-1.5">
              <CalendarDateRangePicker
                startDate={startDate}
                endDate={endDate}
                todayDay={todayDay}
                ariaLabel="调用日志日期范围"
                onChange={handleDateRangeChange}
              />

              <div className="w-[106px] shrink-0">
                <Select
                  value={operationFilter}
                  onValueChange={(next) =>
                    updateUrlFilters({
                      operation: next as 'all' | CallsUrlOperation,
                      page: 1,
                    })
                  }
                >
                  <SelectTrigger
                    size="sm"
                    filtered={operationFilter !== 'all'}
                    aria-label="操作筛选"
                    className="w-full"
                  >
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {CALLS_OPERATION_OPTIONS.map((opt) => (
                      <SelectItem key={opt.value} value={opt.value}>
                        {opt.label}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>

              <div className="w-[106px] shrink-0">
                <Select
                  value={channelFilter}
                  onValueChange={(next) => {
                    const nextChannel = next as
                      | 'all'
                      | 'chatgpt'
                      | 'vivify'
                      | 'igly'
                    const nextLine = isCallsLineAllowedForChannel(
                      nextChannel,
                      lineFilter,
                    )
                      ? lineFilter
                      : 'all'
                    updateUrlFilters({
                      channel: nextChannel,
                      line: nextLine,
                      page: 1,
                    })
                  }}
                >
                  <SelectTrigger
                    size="sm"
                    filtered={channelFilter !== 'all'}
                    aria-label="渠道筛选"
                    className="w-full"
                  >
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {CALLS_CHANNEL_OPTIONS.map((opt) => (
                      <SelectItem key={opt.value} value={opt.value}>
                        {opt.label}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>

              <div className="w-[120px] shrink-0">
                <Select
                  value={
                    isCallsLineAllowedForChannel(channelFilter, lineFilter)
                      ? lineFilter
                      : 'all'
                  }
                  onValueChange={(next) =>
                    updateUrlFilters({
                      line: next as 'all' | CallsUrlLine,
                      page: 1,
                    })
                  }
                >
                  <SelectTrigger
                    size="sm"
                    filtered={lineFilter !== 'all'}
                    aria-label="线路筛选"
                    className="w-full"
                  >
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {getCallsLineOptionsForChannel(channelFilter).map((opt) => (
                      <SelectItem key={opt.value} value={opt.value}>
                        {opt.label}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>

              <div className="w-[108px] shrink-0">
                <Select
                  value={statusFilter}
                  onValueChange={(next) =>
                    updateUrlFilters({
                      status: next as 'all' | CallsUrlStatus,
                      page: 1,
                    })
                  }
                >
                  <SelectTrigger
                    size="sm"
                    filtered={statusFilter !== 'all'}
                    aria-label="最终状态筛选"
                    className="w-full"
                  >
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {CALLS_STATUS_OPTIONS.map((opt) => (
                      <SelectItem key={opt.value} value={opt.value}>
                        {opt.label}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>

              <div className="w-[110px] shrink-0">
                <Select
                  value={
                    httpStatusFilter !== null
                      ? String(httpStatusFilter)
                      : 'all'
                  }
                  onValueChange={(next) =>
                    updateUrlFilters({
                      httpStatus: next === 'all' ? null : Number(next),
                      page: 1,
                    })
                  }
                >
                  <SelectTrigger
                    size="sm"
                    filtered={httpStatusFilter !== null}
                    aria-label="HTTP 状态码筛选"
                    className="w-full"
                  >
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {CALLS_HTTP_STATUS_OPTIONS.map((opt) => (
                      <SelectItem key={opt.value} value={opt.value}>
                        {opt.label}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>

              <div className="w-[116px] shrink-0">
                <Select
                  value={
                    minDurationFilter !== null
                      ? String(minDurationFilter)
                      : 'all'
                  }
                  onValueChange={(next) =>
                    updateUrlFilters({
                      minDurationMs: next === 'all' ? null : Number(next),
                      page: 1,
                    })
                  }
                >
                  <SelectTrigger
                    size="sm"
                    filtered={minDurationFilter !== null}
                    aria-label="慢阈值筛选"
                    className="w-full"
                  >
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {CALLS_SLOW_THRESHOLD_OPTIONS.map((opt) => (
                      <SelectItem key={opt.value} value={opt.value}>
                        {opt.label}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>

              <ExpandableSearchInput
                asForm
                maxLength={128}
                inputRef={searchInputRef}
                value={searchInput}
                onChange={handleSearchChange}
                onSubmit={() => {
                  clearSearchDebounceTimer()
                  commitSearchValue(searchInput)
                }}
                onClear={handleSearchClear}
                onCompositionStart={() => {
                  isComposingRef.current = true
                }}
                onCompositionEnd={(event) => {
                  isComposingRef.current = false
                  handleSearchChange(event.currentTarget.value)
                }}
                placeholder="搜索 Call/Trace/Task/密钥名/模型"
                ariaLabel="搜索调用日志"
                clearLabel="清除搜索词"
                className={cn(
                  credentialSearchBlocked &&
                    '[&_input]:border-[var(--status-abnormal)]',
                )}
              />

              <ClearFiltersButton
                visible={hasActiveFilters}
                onClear={handleClearAllFilters}
                label="清除全部筛选"
                focusAfterClearRef={searchInputRef}
              />
            </div>

            {/* Row 1 右侧动作：历史执行回查 + 清理调用日志 */}
            <div className="flex shrink-0 flex-wrap items-center gap-1.5">
              {typeof dataSource.getImageTaskDetail === 'function' && (
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  onClick={() => {
                    setLegacyTaskIdDraft('')
                    setLegacyTaskIdError(null)
                    setLegacyLookupOpen(true)
                  }}
                  className="h-8 gap-1.5 px-2.5 text-[12px]"
                >
                  <FileSearch
                    className="size-3.5"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                  <span>历史执行回查</span>
                </Button>
              )}

              {canDeleteCalls && (
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  disabled={isRefreshError || cleanupSubmitting}
                  title={
                    isRefreshError
                      ? '当前列表刷新失败，快照已陈旧，已锁定清理入口'
                      : undefined
                  }
                  onClick={handleOpenCleanupDialog}
                  className="h-8 gap-1.5 px-2.5 text-[12px]"
                >
                  <Trash2
                    className="size-3.5"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                  <span>
                    清理调用日志
                    {selection.selectedCount > 0
                      ? ` (${selection.selectedCount})`
                      : ''}
                  </span>
                </Button>
              )}
            </div>
          </div>

          {credentialSearchBlocked && (
            <p
              role="alert"
              data-testid="calls-credential-search-blocked"
              className="text-[11.5px] text-[var(--status-abnormal)]"
            >
              检测到疑似凭据或令牌特征，已在本地拦截（0 出站），请改用安全名称、模型或调用/追踪标识检索。
            </p>
          )}

          {/* Row 2：左侧同条件只读统计胶囊 + 右侧刷新与列显隐 */}
          <div className="flex flex-wrap items-center justify-between gap-2">
            <StatPills
              loading={isInitialLoading}
              items={statPills}
              ariaLabel="当前范围调用统计"
            />

            <div className="flex shrink-0 items-center gap-1.5">
              <RefreshIconButton
                compact
                fetching={manualRefreshing}
                stale={isRefreshError}
                label="刷新调用日志"
                onRefresh={handleManualRefresh}
              />
              {!isMobile && (
                <TableColumnMenu
                  columns={CALLS_COLUMN_OPTIONS}
                  visible={columnVisibility.visible}
                  defaultVisible={CALLS_DEFAULT_COLUMNS}
                  onToggle={columnVisibility.setColumnVisible}
                  onReset={columnVisibility.reset}
                />
              )}
            </div>
          </div>
        </div>

        {/* 同条件刷新失败告警（保留旧快照并锁定清理） */}
        {isRefreshError && (
          <div
            role="alert"
            className="flex shrink-0 flex-wrap items-center justify-between gap-2 border-b border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/45 px-3.5 py-2 text-[12px] text-[var(--foreground)]"
          >
            <span>
              刷新失败：{loadErrorMessage}（已保留上次同条件快照并暂停清理操作）
            </span>
            <Button
              type="button"
              variant="outline"
              size="sm"
              onClick={() => void handleManualRefresh()}
              className="h-7 px-2.5 text-[11.5px]"
            >
              重试刷新
            </Button>
          </div>
        )}

        {/* 主体区域：延迟骨架 / 错误恢复 / 空态 / 13px 轻字段表或移动卡片流 */}
        {showSkeleton ? (
          <div
            aria-label="正在加载调用日志"
            className="flex-1 space-y-2 p-4"
          >
            {Array.from({ length: 6 }).map((_, idx) => (
              <div
                key={`calls-skel-${idx}`}
                className="console-skeleton h-9 rounded-lg"
              />
            ))}
          </div>
        ) : callsQuery.isError && !callsQuery.data ? (
          <div className="flex flex-1 items-center justify-center p-6">
            <EmptyState
              variant="table"
              tone="neutral"
              framed={false}
              title="调用日志读取失败"
              description={loadErrorMessage}
              action={
                <Button
                  type="button"
                  variant="secondary"
                  size="sm"
                  onClick={() => void handleManualRefresh()}
                >
                  重新加载
                </Button>
              }
            />
          </div>
        ) : !callsQuery.data ? (
          <div className="min-h-[240px] flex-1" aria-busy="true" />
        ) : items.length === 0 ? (
          <div className="flex flex-1 items-center justify-center p-6">
            <EmptyState
              variant="table"
              tone="neutral"
              framed={false}
              title={hasActiveFilters ? '当前筛选条件下无调用记录' : '暂无调用日志'}
              description={
                hasActiveFilters
                  ? '可放宽日期、状态、渠道筛选或清除定位条件后重新查看。'
                  : '有新的外部 /v1/models 或 /v1/images/* 请求进入后会在此展示。'
              }
              action={
                hasActiveFilters ? (
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    onClick={handleClearAllFilters}
                  >
                    清除全部筛选
                  </Button>
                ) : undefined
              }
            />
          </div>
        ) : isMobile ? (
          <div
            data-slot="calls-mobile-cards"
            className="divide-y divide-[var(--border)]/70"
          >
            {items.map((item) => {
              const httpMeta = formatCallHttpStatusMeta(item.httpStatus)
              const finalMeta = formatCallFinalStatusMeta(item.finalStatus)
              const diverged = hasHttpVsFinalOutcomeDivergence(item)
              return (
                <article
                  key={item.callId}
                  data-call-id={item.callId}
                  className="space-y-2 px-3.5 py-3 text-[12.5px]"
                >
                  <div className="flex items-start justify-between gap-2">
                    <div className="flex min-w-0 items-center gap-2">
                      <Checkbox
                        checked={selection.isSelected(item.callId)}
                        aria-label={`选择调用 ${item.callId}`}
                        onCheckedChange={() => selection.toggleOne(item.callId)}
                      />
                      <span className="truncate font-medium text-[var(--foreground)]">
                        {formatCallOperationLabel(item.operation)}
                      </span>
                      <Badge variant={httpMeta.variant} className="h-[19px] px-1.5 text-[10.5px]">
                        HTTP {httpMeta.label}
                      </Badge>
                    </div>
                    <div className="flex shrink-0 items-center gap-1">
                      <Badge variant={finalMeta.variant}>
                        {finalMeta.label}
                      </Badge>
                      {diverged && (
                        <Badge variant="info" className="h-[19px] px-1.5 text-[10px]">
                          事后恢复
                        </Badge>
                      )}
                    </div>
                  </div>

                  <div className="flex flex-wrap items-center justify-between gap-2 text-[12px]">
                    <span className="truncate font-mono-tech text-[var(--foreground)]">
                      {item.model || item.endpoint || '—'}
                    </span>
                    <span className="shrink-0 font-mono-tech text-[var(--muted-foreground)] num-tabular">
                      {formatCallDurationMs(item.durationMs)}
                    </span>
                  </div>

                  <div className="flex flex-wrap items-center justify-between gap-2 text-[11.5px] text-[var(--muted-foreground)]">
                    <span className="truncate num-tabular">
                      {formatCallTimeUtc8(item.startedAtMs)} ·{' '}
                      {item.callerKind === 'anonymous'
                        ? '匿名早拒'
                        : item.apiKeyName || item.apiKeyId || '—'}{' '}
                      ·{' '}
                      {formatCallChannelLineDisplay(
                        item.channelId,
                        item.lineId,
                      )}
                    </span>
                    <Button
                      type="button"
                      size="sm"
                      variant="ghost"
                      data-call-detail-trigger={item.callId}
                      data-return-focus-id={`call-detail-trigger:${item.callId}`}
                      onClick={(event) =>
                        openCallDetail(item.callId, event.currentTarget)
                      }
                      className="h-7 shrink-0 gap-0.5 px-2 text-[12px] text-[var(--primary-text)]"
                    >
                      <span>详情</span>
                      <ChevronRight
                        className="size-3.5"
                        strokeWidth={1.75}
                        aria-hidden="true"
                      />
                    </Button>
                  </div>
                </article>
              )
            })}
          </div>
        ) : (
          <div
            ref={listScrollRef}
            data-slot="table-scroll"
            className="console-scroll min-h-0 flex-1 overflow-auto"
          >
            <table className="w-full border-collapse text-left text-[13px] num-tabular">
              <thead className="sticky top-0 z-10 bg-[var(--card)] text-[12px] font-medium text-[var(--muted-foreground)] shadow-[inset_0_-1px_0_var(--border)]">
                <tr>
                  <th className="h-9 w-10 px-3 text-center">
                    <Checkbox
                      checked={
                        selection.allVisibleSelected
                          ? true
                          : selection.someVisibleSelected
                            ? 'indeterminate'
                            : false
                      }
                      aria-label="全选当前页调用日志"
                      onCheckedChange={() => selection.toggleAllVisible()}
                    />
                  </th>
                  <th className="h-9 px-2.5 whitespace-nowrap font-medium">
                    开始时间（UTC+8）
                  </th>
                  {showApiKeyCol && (
                    <th className="h-9 px-2.5 whitespace-nowrap font-medium">
                      应用密钥
                    </th>
                  )}
                  {showOperationCol && (
                    <th className="h-9 px-2.5 whitespace-nowrap font-medium">
                      操作
                    </th>
                  )}
                  {showModelCol && (
                    <th className="h-9 px-2.5 whitespace-nowrap font-medium">
                      模型
                    </th>
                  )}
                  {showChannelLineCol && (
                    <th className="h-9 px-2.5 whitespace-nowrap font-medium">
                      渠道 / 线路
                    </th>
                  )}
                  {showAccountCol && (
                    <th className="h-9 px-2.5 whitespace-nowrap font-medium">
                      账号
                    </th>
                  )}
                  {showHttpCol && (
                    <th className="h-9 px-2.5 whitespace-nowrap font-medium">
                      HTTP
                    </th>
                  )}
                  {showDurationCol && (
                    <th className="h-9 px-2.5 text-right whitespace-nowrap font-medium">
                      耗时
                    </th>
                  )}
                  <th className="h-9 px-2.5 whitespace-nowrap font-medium">
                    最终状态
                  </th>
                  <th className="h-9 px-3 text-right whitespace-nowrap font-medium">
                    详情
                  </th>
                </tr>
              </thead>
              <tbody className="divide-y divide-[var(--border)]/60">
                {items.map((item) => {
                  const httpMeta = formatCallHttpStatusMeta(item.httpStatus)
                  const finalMeta = formatCallFinalStatusMeta(item.finalStatus)
                  const diverged = hasHttpVsFinalOutcomeDivergence(item)
                  const keyLabel =
                    item.callerKind === 'anonymous'
                      ? '匿名早拒'
                      : item.apiKeyName || item.apiKeyId || '—'
                  const accountDisplay =
                    item.accountLabel || item.accountId || '—'
                  const channelLineDisplay = formatCallChannelLineDisplay(
                    item.channelId,
                    item.lineId,
                  )

                  return (
                    <tr
                      key={item.callId}
                      data-call-id={item.callId}
                      onClick={(event) => {
                        const targetEl = event.target as HTMLElement | null
                        if (
                          targetEl?.closest(
                            'button, [role="checkbox"], input, a',
                          )
                        ) {
                          return
                        }
                        const btn = event.currentTarget.querySelector<HTMLElement>(
                          '[data-call-detail-trigger]',
                        )
                        openCallDetail(item.callId, btn)
                      }}
                      className="h-10 cursor-pointer transition-colors hover:bg-[var(--hover)]"
                    >
                      <td className="w-10 px-3 text-center">
                        <Checkbox
                          checked={selection.isSelected(item.callId)}
                          aria-label={`选择调用 ${item.callId}`}
                          onCheckedChange={() =>
                            selection.toggleOne(item.callId)
                          }
                        />
                      </td>
                      <td className="px-2.5 whitespace-nowrap text-[12px] text-[var(--muted-foreground)]">
                        {formatCallTimeUtc8(item.startedAtMs)}
                      </td>
                      {showApiKeyCol && (
                        <td className="max-w-[140px] truncate px-2.5 text-[12.5px] text-[var(--foreground)]">
                          <span title={keyLabel}>{keyLabel}</span>
                        </td>
                      )}
                      {showOperationCol && (
                        <td className="px-2.5 whitespace-nowrap text-[12.5px] text-[var(--foreground)]">
                          {formatCallOperationLabel(item.operation)}
                        </td>
                      )}
                      {showModelCol && (
                        <td className="max-w-[170px] truncate px-2.5 font-mono-tech text-[12px] text-[var(--foreground)]">
                          <span title={item.model || '—'}>
                            {item.model || '—'}
                          </span>
                        </td>
                      )}
                      {showChannelLineCol && (
                        <td className="px-2.5 whitespace-nowrap text-[12.5px] text-[var(--foreground)]">
                          {channelLineDisplay}
                        </td>
                      )}
                      {showAccountCol && (
                        <td className="max-w-[140px] truncate px-2.5 font-mono-tech text-[12px] text-[var(--muted-foreground)]">
                          <span title={accountDisplay}>{accountDisplay}</span>
                        </td>
                      )}
                      {showHttpCol && (
                        <td className="px-2.5 whitespace-nowrap">
                          <Badge variant={httpMeta.variant}>
                            {httpMeta.label}
                          </Badge>
                        </td>
                      )}
                      {showDurationCol && (
                        <td className="px-2.5 text-right font-mono-tech text-[12px] whitespace-nowrap text-[var(--foreground)]">
                          {formatCallDurationMs(item.durationMs)}
                        </td>
                      )}
                      <td className="px-2.5 whitespace-nowrap">
                        <div className="inline-flex items-center gap-1.5">
                          <Badge variant={finalMeta.variant}>
                            {finalMeta.label}
                          </Badge>
                          {diverged && (
                            <Badge
                              variant="info"
                              title="图片最终执行状态与首次 HTTP 回包不同（已保留原始 HTTP 事实）"
                              className="h-[19px] px-1.5 text-[10.5px]"
                            >
                              已恢复
                            </Badge>
                          )}
                        </div>
                      </td>
                      <td className="px-3 text-right whitespace-nowrap">
                        <Button
                          type="button"
                          size="sm"
                          variant="ghost"
                          data-call-detail-trigger={item.callId}
                          data-return-focus-id={`call-detail-trigger:${item.callId}`}
                          aria-label={`查看调用详情 ${item.callId}`}
                          onClick={(event) => {
                            event.stopPropagation()
                            openCallDetail(item.callId, event.currentTarget)
                          }}
                          className="h-7 gap-0.5 px-2 text-[12px] text-[var(--primary-text)] hover:bg-[var(--primary-soft)] hover:text-[var(--primary-text)]"
                        >
                          <span>详情</span>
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
        )}

        {/* 底部常驻分页条（50 / 200 / 500） */}
        <DataTablePagination
          page={page}
          pageSize={pageSize}
          total={total}
          itemCount={items.length}
          pageSizes={ALLOWED_CALLS_PAGE_SIZES}
          disabled={callsQuery.isPending && !callsQuery.data}
          ariaLabel="调用日志分页"
          navAriaLabel="调用日志分页导航"
          onPageChange={handlePageChange}
          onPageSizeChange={handlePageSizeChange}
        />
      </section>

      {/* 统一 4 分区单抽屉（调用详情 + 历史执行账本只读视图） */}
      <CallDetailDrawer
        target={activeDrawerTarget}
        isMobile={isMobile}
        orderedCallIds={visibleCallIds}
        refreshVersion={drawerRefreshVersion}
        onSelectCallId={(nextCallId) => {
          setDrawerState({
            epoch: session.sessionEpoch,
            target: { kind: 'call', callId: nextCallId },
          })
        }}
        triggerElementRef={drawerTriggerRef}
        onClose={() => setDrawerState(null)}
        onOpenInGallery={(taskId, imageIndex) => {
          const focusCallId =
            activeDrawerTarget?.kind === 'call'
              ? activeDrawerTarget.callId
              : undefined
          setDrawerState(null)
          onHandoffToGallery(taskId, imageIndex, focusCallId)
        }}
        onOpenInPendingVerification={(taskId) => {
          const focusCallId =
            activeDrawerTarget?.kind === 'call'
              ? activeDrawerTarget.callId
              : undefined
          setDrawerState(null)
          onHandoffToDebugPending(taskId, focusCallId)
        }}
      />

      {/* 受控「历史执行回查」轻弹层（按精确 task_id 查旧 GET /api/image-tasks/:id） */}
      <Dialog
        open={legacyLookupOpen}
        onOpenChange={(nextOpen) => {
          setLegacyLookupOpen(nextOpen)
          if (!nextOpen) {
            setLegacyTaskIdError(null)
          }
        }}
      >
        <DialogContent
          side="center"
          data-testid="legacy-task-lookup-dialog"
          className="w-[min(460px,calc(100vw-24px))] p-5"
        >
          <DialogTitle>历史执行回查</DialogTitle>
          <DialogDescription className="mt-1">
            仅用于检索无调用日志行的历史图片执行账本（按精确 task_id 只读定位，不会伪造 HTTP 调用行或混入调用统计）。
          </DialogDescription>

          <form
            onSubmit={handleSubmitLegacyLookup}
            className="mt-4 space-y-3"
          >
            <div className="space-y-1.5">
              <label
                htmlFor="legacy-task-id-input"
                className="block text-[12.5px] font-medium text-[var(--foreground)]"
              >
                精确任务 ID（task_id）
              </label>
              <Input
                id="legacy-task-id-input"
                value={legacyTaskIdDraft}
                autoComplete="off"
                placeholder="例如：task-20260401-001"
                onChange={(event) => {
                  setLegacyTaskIdDraft(event.target.value)
                  if (legacyTaskIdError) setLegacyTaskIdError(null)
                }}
                className="font-mono-tech"
              />
              {legacyTaskIdError && (
                <p
                  role="alert"
                  className="text-[11.5px] text-[var(--status-abnormal)]"
                >
                  {legacyTaskIdError}
                </p>
              )}
            </div>

            <div className="flex items-center justify-end gap-2 pt-1">
              <Button
                type="button"
                variant="outline"
                size="sm"
                onClick={() => setLegacyLookupOpen(false)}
              >
                取消
              </Button>
              <Button type="submit" variant="primary" size="sm">
                只读定位查看
              </Button>
            </div>
          </form>
        </DialogContent>
      </Dialog>

      {/* 显式「清理调用日志」范围选择弹层（零原生 select / date 输入） */}
      <Dialog
        open={cleanupDialogOpen}
        onOpenChange={(nextOpen) => {
          if (cleanupSubmitting || cleanupConfirmOpen) return
          setCleanupDialogOpen(nextOpen)
        }}
      >
        <DialogContent
          side="center"
          data-testid="calls-cleanup-dialog"
          onEscapeKeyDown={(event) => {
            if (cleanupSubmitting || cleanupConfirmOpen) {
              event.preventDefault()
            }
          }}
          onPointerDownOutside={(event) => {
            if (cleanupSubmitting || cleanupConfirmOpen) {
              event.preventDefault()
            }
          }}
          onInteractOutside={(event) => {
            if (cleanupSubmitting || cleanupConfirmOpen) {
              event.preventDefault()
            }
          }}
          className="w-[min(500px,calc(100vw-24px))] p-5"
        >
          <DialogTitle>清理调用日志</DialogTitle>
          <DialogDescription className="mt-1">
            仅清理调用日志记录，绝不触碰任务账本、防重事实、用量、图片产物与管理审计。
          </DialogDescription>

          <div className="mt-4 space-y-4">
            <div className="space-y-2">
              <span className="block text-[12.5px] font-medium text-[var(--foreground)]">
                选择清理范围
              </span>
              <div className="grid grid-cols-1 gap-2 sm:grid-cols-2">
                <button
                  type="button"
                  disabled={selection.selectedCount === 0}
                  onClick={() => setCleanupScopeMode('selected')}
                  className={cn(
                    'flex cursor-pointer flex-col items-start gap-0.5 rounded-lg border px-3 py-2.5 text-left transition-colors disabled:cursor-not-allowed disabled:opacity-50',
                    cleanupScopeMode === 'selected'
                      ? 'border-[var(--primary)] bg-[var(--primary-soft)]/50'
                      : 'border-[var(--border)] hover:bg-[var(--hover)]',
                  )}
                >
                  <span className="text-[12.5px] font-medium text-[var(--foreground)]">
                    仅清理已勾选记录
                  </span>
                  <span className="text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                    当前页已勾选 {selection.selectedCount} 条
                  </span>
                </button>

                <button
                  type="button"
                  onClick={() => setCleanupScopeMode('before')}
                  className={cn(
                    'flex cursor-pointer flex-col items-start gap-0.5 rounded-lg border px-3 py-2.5 text-left transition-colors',
                    cleanupScopeMode === 'before'
                      ? 'border-[var(--primary)] bg-[var(--primary-soft)]/50'
                      : 'border-[var(--border)] hover:bg-[var(--hover)]',
                  )}
                >
                  <span className="text-[12.5px] font-medium text-[var(--foreground)]">
                    清理早于指定时间点
                  </span>
                  <span className="text-[11.5px] text-[var(--muted-foreground)]">
                    按保留窗口批量释放日志空间
                  </span>
                </button>
              </div>
            </div>

            {cleanupScopeMode === 'before' && (
              <div className="space-y-2.5">
                <span className="block text-[12px] font-medium text-[var(--muted-foreground)]">
                  选择截止时间点
                </span>
                <div className="flex flex-wrap gap-1.5">
                  {(
                    [
                      { value: '7d', label: '早于 7 天前' },
                      { value: '30d', label: '早于 30 天前' },
                      { value: '90d', label: '早于 90 天前' },
                      { value: 'custom', label: '自选 UTC+8 日期' },
                    ] as const
                  ).map((opt) => (
                    <Button
                      key={opt.value}
                      type="button"
                      size="sm"
                      variant={
                        cleanupBeforePreset === opt.value
                          ? 'primary'
                          : 'outline'
                      }
                      onClick={() => setCleanupBeforePreset(opt.value)}
                      className="h-7 px-2.5 text-[12px]"
                    >
                      <Clock
                        className="size-3.5"
                        strokeWidth={1.75}
                        aria-hidden="true"
                      />
                      <span>{opt.label}</span>
                    </Button>
                  ))}
                </div>

                {cleanupBeforePreset === 'custom' && (
                  <div className="space-y-1">
                    <CalendarDateRangePicker
                      startDate={cleanupCustomDate}
                      endDate={cleanupCustomDate}
                      todayDay={todayDay}
                      ariaLabel="选择清理截止日期"
                      onChange={(range) =>
                        setCleanupCustomDate(range.startDate || range.endDate)
                      }
                    />
                    <p className="text-[11.5px] text-[var(--muted-foreground)]">
                      将清理所选自然日 00:00:00 (UTC+8) 之前的调用日志记录。
                    </p>
                  </div>
                )}
              </div>
            )}

            <div className="flex items-center justify-end gap-2 border-t border-[var(--border)] pt-3">
              <Button
                type="button"
                variant="outline"
                size="sm"
                onClick={() => setCleanupDialogOpen(false)}
              >
                取消
              </Button>
              <Button
                type="button"
                variant="destructive"
                size="sm"
                disabled={!cleanupDescriptor.valid}
                onClick={() => setCleanupConfirmOpen(true)}
              >
                下一步：二次确认
              </Button>
            </div>
          </div>
        </DialogContent>
      </Dialog>

      {/* 清理调用日志强制二次确认弹窗 */}
      <ConfirmActionDialog
        open={cleanupConfirmOpen}
        onOpenChange={(nextOpen) => {
          if (!cleanupSubmitting) setCleanupConfirmOpen(nextOpen)
        }}
        title="确认清理调用日志"
        description="仅清理调用日志记录，绝不触碰任务账本、防重事实、用量、图片产物与管理审计。"
        warningNote="该操作将永久移除所选范围内的调用日志记录，且该清理行为本身会记入管理操作审计。"
        summaryItems={[
          { label: '清理范围', value: cleanupDescriptor.label },
          {
            label: '严格隔离保护',
            value: '任务账本 / 防重事实 / 用量 / 图片产物 / 管理审计 均不受影响',
          },
        ]}
        confirmVariant="destructive"
        confirmLabel="确认清理"
        submitting={cleanupSubmitting}
        onConfirm={() => void handleConfirmCleanup()}
      />
    </div>
  )
}
