import * as React from 'react'
import {
  AlertTriangle,
  ChevronDown,
  Download,
  Eye,
  FunnelX,
  Inbox,
  Info,
  Search,
  ShieldAlert,
  SlidersHorizontal,
  Trash2,
  X,
} from 'lucide-react'
import { toast } from 'sonner'
import { isAbortError } from '@/api/http'
import { CalendarDateRangePicker } from '@/components/console/CalendarDateRangePicker'
import { ConfirmActionDialog } from '@/components/console/ConfirmActionDialog'
import { DataTablePagination } from '@/components/console/DataTablePagination'
import { StatPills, type StatPillItem } from '@/components/console/StatPills'
import {
  TableColumnMenu,
  usePersistedColumnVisibility,
  type TableColumnMenuOption,
} from '@/components/console/TableColumnMenu'
import { useTableSelection } from '@/components/console/useTableSelection'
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
  Popover,
  PopoverContent,
  PopoverTrigger,
} from '@/components/ui/popover'
import { RefreshButton } from '@/components/ui/refresh-button'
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
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from '@/components/ui/tooltip'
import {
  ConsoleServiceError,
  type SystemLogItem,
  type SystemLogsResponse,
} from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import { useDelayedLoading } from '@/hooks/useDelayedLoading'
import {
  useIsMidNarrowViewport,
  useIsMobileViewport,
} from '@/hooks/useMediaQuery'
import { formatTaskChannelLabel } from '@/features/image-tasks/imageTasksMeta'
import type {
  F4ChannelFilter,
  LogsStatusFilter,
  LogsTypeFilter,
} from '@/lib/f4Query'
import {
  ALLOWED_SYSTEM_LOGS_PAGE_SIZES,
  DEFAULT_SYSTEM_LOGS_PAGE_SIZE,
  parseSystemLogsPageSize,
  writeSystemLogsPageSizePreference,
  type SystemLogsPageSize,
} from '@/lib/preferences'
import {
  buildLogsUrlSearch,
  resolveNormalizedLogsSearch,
  type LogsUrlSearch,
} from '@/lib/routes'
import { cn } from '@/lib/utils'
import { LogDetailDrawer } from './LogDetailDrawer'
import {
  createScopedFetchingStore,
  formatLogDurationMs,
  formatLogScopeLabel,
  formatLogStatusMeta,
  formatLogTimestampUtc8,
  formatLogTypeLabel,
  resolveSafeLogErrorMessage,
  stripForbiddenTokensDeep,
  triggerJsonBlobDownload,
} from './logsFormat'

export interface SystemLogsPanelProps {
  urlSearch: LogsUrlSearch
  onUpdateUrlSearch: (
    next: LogsUrlSearch,
    options?: { replace?: boolean },
  ) => void
  onOpenImageTask: (
    taskId: string,
    expected?: {
      expectedChannel?: string
      expectedCallerKind?: string
    },
  ) => void
  /** 共享图片任务详情弹窗是否开启（用于逐层 Esc 锁定下层详情抽屉） */
  hasUpperOverlay?: boolean
}

interface DeleteConfirmState {
  readonly scopeKey: string
  readonly mode: 'single' | 'batch'
  readonly ids: string[]
}

interface WriteFeedbackNotice {
  readonly tone: 'info' | 'warning' | 'danger'
  readonly title: string
  readonly message: string
}

const ALL_VALUE = '__all__'
const EMPTY_ITEMS: readonly SystemLogItem[] = []

const SYSTEM_LOGS_COLUMNS: readonly TableColumnMenuOption[] = [
  { id: 'time', label: '时间（UTC+8）', locked: true },
  { id: 'typeChannel', label: '类型 / 渠道' },
  { id: 'status', label: '状态', locked: true },
  { id: 'endpointModel', label: '接口 / 模型' },
  { id: 'accountDuration', label: '账号 / 耗时' },
  { id: 'summary', label: '摘要' },
  { id: 'actions', label: '操作', locked: true },
]

const DEFAULT_SYSTEM_LOGS_COLUMNS: Record<string, boolean> = {
  typeChannel: true,
  endpointModel: true,
  accountDuration: true,
  summary: true,
}

function sortFacetEntries(
  facet: Record<string, number>,
): Array<[string, number]> {
  return Object.entries(facet)
    .filter(([key]) => key.trim().length > 0)
    .sort(([a], [b]) => a.localeCompare(b))
}

/**
 * 系统日志台账面板（`/logs` 默认子视图）：
 * - URL 仅同步 `type/channel/status/start_date/end_date/page/page_size`，主动改页长才写本地偏好；
 * - `endpoint/model/account/search` 驻留内存（搜索 250ms 防抖），绝不写入 URL；
 * - 严格按服务端 `total/hasMore/facets/stats/*Scope` 呈现，绝不在前端重算；
 * - 仅 `hasServerId && Boolean(id)` 可选可删，取消零写，仅提交 `{ ids }`，删后修剪选择与空末页回退。
 */
export function SystemLogsPanel({
  urlSearch,
  onUpdateUrlSearch,
  onOpenImageTask,
  hasUpperOverlay = false,
}: SystemLogsPanelProps) {
  const { dataSource } = useConsoleServices()
  const session = useAuthSession()
  const isMobile = useIsMobileViewport()
  const isMidNarrow = useIsMidNarrowViewport()

  const canDelete = typeof dataSource.deleteSystemLogs === 'function'

  const columnVis = usePersistedColumnVisibility(
    'system-logs',
    DEFAULT_SYSTEM_LOGS_COLUMNS,
  )
  const showTypeChannel = columnVis.isVisible('typeChannel')
  const showEndpointModel = columnVis.isVisible('endpointModel')
  const showAccountDuration =
    !isMidNarrow && columnVis.isVisible('accountDuration')
  const showSummary = columnVis.isVisible('summary')
  const visibleColumnCount =
    4 +
    (showTypeChannel ? 1 : 0) +
    (showEndpointModel ? 1 : 0) +
    (showAccountDuration ? 1 : 0) +
    (showSummary ? 1 : 0)

  // 1. URL 白名单参数与页长偏好规范化（带参链接不覆写本地偏好）
  const logType: LogsTypeFilter = urlSearch.type ?? 'call'
  const channel: F4ChannelFilter = urlSearch.channel ?? 'all'
  const status: LogsStatusFilter = urlSearch.status ?? 'all'
  const startDate = urlSearch.start_date ?? ''
  const endDate = urlSearch.end_date ?? ''
  const urlPage = urlSearch.page ?? 1
  const normalizedResolution = resolveNormalizedLogsSearch(urlSearch)
  const pageSize: SystemLogsPageSize =
    urlSearch.page_size ??
    normalizedResolution.normalized.page_size ??
    DEFAULT_SYSTEM_LOGS_PAGE_SIZE

  const lastNormalizedSigRef = React.useRef<string | null>(null)
  React.useEffect(() => {
    if (urlSearch.page_size !== undefined) {
      lastNormalizedSigRef.current = null
      return
    }
    const sig = `${urlSearch.type ?? ''}|${urlSearch.channel ?? ''}|${urlSearch.status ?? ''}|${urlSearch.start_date ?? ''}|${urlSearch.end_date ?? ''}|${urlSearch.page ?? ''}`
    if (lastNormalizedSigRef.current === sig) return
    const { normalized, needsReplace } = resolveNormalizedLogsSearch(urlSearch)
    if (needsReplace) {
      lastNormalizedSigRef.current = sig
      onUpdateUrlSearch(normalized, { replace: true })
    }
  }, [urlSearch, onUpdateUrlSearch])

  // 2. 页内内存筛选（不入 URL）
  const [endpoint, setEndpoint] = React.useState('')
  const [model, setModel] = React.useState('')
  const [account, setAccount] = React.useState('')
  const [searchInput, setSearchInput] = React.useState('')
  const [committedSearch, setCommittedSearch] = React.useState('')
  const committedSearchRef = React.useRef(committedSearch)
  const isComposingRef = React.useRef(false)
  const searchDebounceTimerRef = React.useRef<number | null>(null)

  const listScrollRef = React.useRef<HTMLDivElement | null>(null)
  const detailTriggerRef = React.useRef<HTMLElement | null>(null)

  // 3. 作用域隔离的读取状态（跨范围切换绝不借用旧页数据；同条件刷新失败保留旧页并锁定写操作）
  const scopeKey = [
    session.sessionEpoch,
    logType,
    channel,
    status,
    startDate,
    endDate,
    endpoint,
    model,
    account,
    committedSearch,
    urlPage,
    pageSize,
  ].join('|')

  const [snapshotEntry, setSnapshotEntry] = React.useState<{
    scopeKey: string
    data: SystemLogsResponse | null
  }>({ scopeKey: '', data: null })
  const [errorEntry, setErrorEntry] = React.useState<{
    scopeKey: string
    message: string | null
  }>({ scopeKey: '', message: null })
  const [fetchingStore] = React.useState(createScopedFetchingStore)
  const fetchingScope = React.useSyncExternalStore(
    fetchingStore.subscribe,
    fetchingStore.getSnapshot,
  )

  const [selectedDetailScoped, setSelectedDetailScoped] = React.useState<{
    scopeKey: string
    log: SystemLogItem
  } | null>(null)
  const [deleteConfirmScoped, setDeleteConfirmScoped] =
    React.useState<DeleteConfirmState | null>(null)
  const [isDeleting, setIsDeleting] = React.useState(false)
  const [writeNotice, setWriteNotice] =
    React.useState<WriteFeedbackNotice | null>(null)
  const [moreFilterOpen, setMoreFilterOpen] = React.useState(false)
  const [exportMenuOpen, setExportMenuOpen] = React.useState(false)
  const [mobileFilterOpen, setMobileFilterOpen] = React.useState(false)

  const reqSeqRef = React.useRef(0)
  const activeFetchAbortRef = React.useRef<AbortController | null>(null)
  const deleteAbortRef = React.useRef<AbortController | null>(null)
  const deletingRef = React.useRef(false)
  const mountedRef = React.useRef(true)
  const sessionEpochRef = React.useRef(session.sessionEpoch)
  const urlPageRef = React.useRef(urlPage)

  React.useLayoutEffect(() => {
    sessionEpochRef.current = session.sessionEpoch
    urlPageRef.current = urlPage
    committedSearchRef.current = committedSearch
  })

  const hasListApi = typeof dataSource.listSystemLogs === 'function'

  const snapshot =
    session.authenticated && snapshotEntry.scopeKey === scopeKey
      ? snapshotEntry.data
      : null
  const loadError = !hasListApi
    ? '当前数据源未装配系统日志读取能力。'
    : session.authenticated && errorEntry.scopeKey === scopeKey
      ? errorEntry.message
      : null
  const isFetching =
    session.authenticated && hasListApi && fetchingScope === scopeKey

  const activeDetailLog =
    session.authenticated && selectedDetailScoped?.scopeKey === scopeKey
      ? selectedDetailScoped.log
      : null
  const activeDeleteConfirm =
    session.authenticated && deleteConfirmScoped?.scopeKey === scopeKey
      ? deleteConfirmScoped
      : null

  const abortActiveFetch = React.useCallback(() => {
    reqSeqRef.current += 1
    if (activeFetchAbortRef.current) {
      activeFetchAbortRef.current.abort()
      activeFetchAbortRef.current = null
    }
    fetchingStore.set('')
  }, [fetchingStore])

  React.useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
      abortActiveFetch()
      deleteAbortRef.current?.abort()
      deleteAbortRef.current = null
      if (searchDebounceTimerRef.current !== null) {
        window.clearTimeout(searchDebounceTimerRef.current)
        searchDebounceTimerRef.current = null
      }
    }
  }, [abortActiveFetch])

  // 搜索输入 250ms 防抖，变更后回到第 1 页（严禁在 state updater 内部调用 onUpdateUrlSearch）
  const commitSearchTerm = React.useCallback(
    (nextValue: string) => {
      const normalized = nextValue.trim()
      if (committedSearchRef.current === normalized) return
      committedSearchRef.current = normalized
      setCommittedSearch(normalized)
      if (urlPageRef.current > 1) {
        onUpdateUrlSearch(
          buildLogsUrlSearch({
            type: logType,
            channel,
            status,
            startDate,
            endDate,
            page: 1,
            pageSize,
          }),
          { replace: true },
        )
      }
    },
    [
      channel,
      endDate,
      logType,
      onUpdateUrlSearch,
      pageSize,
      startDate,
      status,
    ],
  )

  const scheduleSearchCommit = React.useCallback(
    (nextValue: string) => {
      if (searchDebounceTimerRef.current !== null) {
        window.clearTimeout(searchDebounceTimerRef.current)
      }
      searchDebounceTimerRef.current = window.setTimeout(() => {
        searchDebounceTimerRef.current = null
        commitSearchTerm(nextValue)
      }, 250)
    },
    [commitSearchTerm],
  )

  // 4. 发起系统日志列表请求
  const fetchLogs = React.useCallback(
    (targetScopeKey: string): Promise<SystemLogsResponse | null> => {
      if (!session.authenticated) return Promise.resolve(null)
      const listFn = dataSource.listSystemLogs
      if (typeof listFn !== 'function') return Promise.resolve(null)

      abortActiveFetch()
      const seq = reqSeqRef.current + 1
      reqSeqRef.current = seq
      const requestEpoch = sessionEpochRef.current
      const controller = new AbortController()
      activeFetchAbortRef.current = controller

      fetchingStore.set(targetScopeKey)

      return (async () => {
        try {
          const offset = Math.max(0, (urlPage - 1) * pageSize)
          const res = await listFn(
            {
              type: logType,
              channel: channel !== 'all' ? channel : undefined,
              status: status !== 'all' ? status : undefined,
              endpoint: endpoint || undefined,
              model: model || undefined,
              account: account || undefined,
              search: committedSearch || undefined,
              startDate: startDate || undefined,
              endDate: endDate || undefined,
              limit: pageSize,
              offset,
            },
            controller.signal,
          )

          if (
            !mountedRef.current ||
            seq !== reqSeqRef.current ||
            controller.signal.aborted ||
            requestEpoch !== sessionEpochRef.current
          ) {
            return null
          }

          // 空末页或越界页（含 total === 0）自动无痕回正至第 1 页
          if (
            urlPage > 1 &&
            res.items.length === 0 &&
            (res.total === 0 || (urlPage - 1) * pageSize >= res.total)
          ) {
            onUpdateUrlSearch(
              buildLogsUrlSearch({
                type: logType,
                channel,
                status,
                startDate,
                endDate,
                page: 1,
                pageSize,
              }),
              { replace: true },
            )
            return res
          }

          setSnapshotEntry({ scopeKey: targetScopeKey, data: res })
          setErrorEntry({ scopeKey: targetScopeKey, message: null })
          return res
        } catch (err) {
          if (
            !mountedRef.current ||
            seq !== reqSeqRef.current ||
            controller.signal.aborted ||
            isAbortError(err) ||
            requestEpoch !== sessionEpochRef.current
          ) {
            return null
          }
          setErrorEntry({
            scopeKey: targetScopeKey,
            message: resolveSafeLogErrorMessage(
              err,
              '系统日志列表读取失败，请稍后重试。',
            ),
          })
          return null
        } finally {
          if (activeFetchAbortRef.current === controller) {
            activeFetchAbortRef.current = null
          }
          if (seq === reqSeqRef.current) {
            fetchingStore.set('')
          }
        }
      })()
    },
    [
      abortActiveFetch,
      account,
      channel,
      committedSearch,
      dataSource.listSystemLogs,
      endDate,
      endpoint,
      fetchingStore,
      logType,
      model,
      onUpdateUrlSearch,
      pageSize,
      session.authenticated,
      startDate,
      status,
      urlPage,
    ],
  )

  React.useEffect(() => {
    if (!session.authenticated) {
      abortActiveFetch()
      return
    }
    void fetchLogs(scopeKey)
    return () => {
      abortActiveFetch()
    }
  }, [abortActiveFetch, fetchLogs, scopeKey, session.authenticated])

  // 5. 仅具备服务端真实 ID 的行允许勾选与删除（严禁使用前端占位 rowKey）
  const items = snapshot?.items ?? EMPTY_ITEMS
  const deletableIds = React.useMemo(
    () =>
      items
        .filter(
          (item): item is SystemLogItem & { id: string } =>
            item.hasServerId && typeof item.id === 'string' && item.id.length > 0,
        )
        .map((item) => item.id),
    [items],
  )

  const selection = useTableSelection({
    visibleIds: deletableIds,
    resetKey: scopeKey,
  })
  const { clearSelection } = selection

  // 浏览器 pagehide 立即中止在途读/删请求、关闭抽屉与删除确认弹窗并清空选中与内存快照
  React.useEffect(() => {
    if (typeof window === 'undefined') return
    const handlePageHide = () => {
      abortActiveFetch()
      if (deleteAbortRef.current) {
        deleteAbortRef.current.abort()
        deleteAbortRef.current = null
      }
      deletingRef.current = false
      if (searchDebounceTimerRef.current !== null) {
        window.clearTimeout(searchDebounceTimerRef.current)
        searchDebounceTimerRef.current = null
      }
      detailTriggerRef.current = null
      setIsDeleting(false)
      setSelectedDetailScoped(null)
      setDeleteConfirmScoped(null)
      setMoreFilterOpen(false)
      setExportMenuOpen(false)
      setMobileFilterOpen(false)
      clearSelection()
      setSnapshotEntry({ scopeKey: '', data: null })
      setErrorEntry({ scopeKey: '', message: null })
      setWriteNotice(null)
    }
    window.addEventListener('pagehide', handlePageHide)
    return () => {
      window.removeEventListener('pagehide', handlePageHide)
    }
  }, [abortActiveFetch, clearSelection])

  // 无上层抽屉/弹窗/浮层时，按 Esc 清空本页勾选（逐层 Esc 不穿透）
  React.useEffect(() => {
    if (
      selection.selectedCount === 0 ||
      activeDetailLog !== null ||
      activeDeleteConfirm !== null ||
      hasUpperOverlay ||
      moreFilterOpen ||
      exportMenuOpen ||
      mobileFilterOpen
    ) {
      return
    }
    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.key !== 'Escape' || event.defaultPrevented) return
      if (
        typeof document !== 'undefined' &&
        document.querySelector('[role="dialog"], [role="listbox"]')
      ) {
        return
      }
      event.preventDefault()
      clearSelection()
    }
    window.addEventListener('keydown', handleKeyDown)
    return () => {
      window.removeEventListener('keydown', handleKeyDown)
    }
  }, [
    activeDeleteConfirm,
    activeDetailLog,
    clearSelection,
    exportMenuOpen,
    hasUpperOverlay,
    mobileFilterOpen,
    moreFilterOpen,
    selection.selectedCount,
  ])

  const isInitialLoading = !snapshot && isFetching
  const showSkeleton = useDelayedLoading(isInitialLoading, 150)
  const isInitialError = !snapshot && Boolean(loadError)
  const isRefreshError = Boolean(snapshot && loadError)
  const writeLockedByStaleData = isRefreshError
  const deleteActionDisabled =
    !canDelete || writeLockedByStaleData || isDeleting

  // 6. 筛选变更处理
  const updateUrlFilters = React.useCallback(
    (patch: {
      type?: LogsTypeFilter
      channel?: F4ChannelFilter
      status?: LogsStatusFilter
      startDate?: string
      endDate?: string
      page?: number
      pageSize?: SystemLogsPageSize
    }) => {
      onUpdateUrlSearch(
        buildLogsUrlSearch({
          type: patch.type ?? logType,
          channel: patch.channel ?? channel,
          status: patch.status ?? status,
          startDate: patch.startDate ?? startDate,
          endDate: patch.endDate ?? endDate,
          page: patch.page ?? 1,
          pageSize: patch.pageSize ?? pageSize,
        }),
      )
      listScrollRef.current?.scrollTo?.({ top: 0 })
    },
    [
      channel,
      endDate,
      logType,
      onUpdateUrlSearch,
      pageSize,
      startDate,
      status,
    ],
  )

  const handlePageSizeChange = (rawSize: number) => {
    const valid = parseSystemLogsPageSize(rawSize)
    if (!valid) return
    writeSystemLogsPageSizePreference(valid)
    updateUrlFilters({ page: 1, pageSize: valid })
  }

  const handleMemoryFacetChange = (
    setter: React.Dispatch<React.SetStateAction<string>>,
    rawValue: string,
  ) => {
    const next = rawValue === ALL_VALUE ? '' : rawValue
    setter(next)
    if (urlPage > 1) {
      updateUrlFilters({ page: 1 })
    }
    listScrollRef.current?.scrollTo?.({ top: 0 })
  }

  const handleResetAdvancedFacets = () => {
    setEndpoint('')
    setModel('')
    setAccount('')
    if (urlPage > 1) {
      updateUrlFilters({ page: 1 })
    }
    listScrollRef.current?.scrollTo?.({ top: 0 })
  }

  const hasActiveFilters =
    logType !== 'call' ||
    channel !== 'all' ||
    status !== 'all' ||
    Boolean(startDate) ||
    Boolean(endDate) ||
    Boolean(endpoint) ||
    Boolean(model) ||
    Boolean(account) ||
    Boolean(committedSearch)

  const handleResetFilters = () => {
    if (searchDebounceTimerRef.current !== null) {
      window.clearTimeout(searchDebounceTimerRef.current)
      searchDebounceTimerRef.current = null
    }
    setEndpoint('')
    setModel('')
    setAccount('')
    committedSearchRef.current = ''
    setSearchInput('')
    setCommittedSearch('')
    onUpdateUrlSearch(
      buildLogsUrlSearch({
        type: 'call',
        channel: 'all',
        status: 'all',
        startDate: '',
        endDate: '',
        page: 1,
        pageSize,
      }),
    )
    listScrollRef.current?.scrollTo?.({ top: 0 })
  }

  // 7. 导出当前页脱敏 JSON（明确与勾选无关）
  const handleExportCurrentPage = () => {
    if (!snapshot) return
    const payload = {
      exported_at: new Date().toISOString(),
      page: urlPage,
      total: snapshot.total,
      logs: snapshot.items.map((item) =>
        stripForbiddenTokensDeep(item.rawWireItem),
      ),
    }
    const stamp = new Date().toISOString().replace(/[:.]/g, '-')
    triggerJsonBlobDownload(`system-logs-page-${urlPage}-${stamp}.json`, payload)
    toast.success(`已导出当前第 ${urlPage} 页脱敏日志（共 ${snapshot.items.length} 条）`)
  }

  // 8. 确认删除系统日志（仅真实 ID、单飞防重、按 removed 实报、409 刷新重核不自动重放）
  const handleConfirmDelete = async () => {
    if (!activeDeleteConfirm || deletingRef.current) return
    const deleteFn = dataSource.deleteSystemLogs
    if (!canDelete || typeof deleteFn !== 'function') return

    const idsToDelete = activeDeleteConfirm.ids.filter(Boolean)
    if (idsToDelete.length === 0) {
      setDeleteConfirmScoped(null)
      return
    }

    deletingRef.current = true
    setIsDeleting(true)
    const startEpoch = sessionEpochRef.current
    const currentItemCount = items.length
    const controller = new AbortController()
    deleteAbortRef.current = controller

    try {
      // 仅提交 { ids }，绝不虚构 expected_generation
      const res = await deleteFn({ ids: idsToDelete }, controller.signal)
      if (
        !mountedRef.current ||
        controller.signal.aborted ||
        startEpoch !== sessionEpochRef.current
      ) {
        return
      }

      setDeleteConfirmScoped(null)
      selection.clearSelection()

      const requestedCount = idsToDelete.length
      if (res.removed === 0) {
        const msg =
          '服务端命中 0 条可删日志，未删除任何记录（可能已被其他操作清理）。'
        toast.info(msg)
        setWriteNotice({
          tone: res.degraded ? 'warning' : 'info',
          title: '删除未命中任何日志记录',
          message: res.degraded
            ? `${msg} 同时检测到本次写入处于降级模式，建议刷新复核。`
            : msg,
        })
      } else if (res.removed < requestedCount) {
        const missingCount = requestedCount - res.removed
        const msg = `部分删除完成：已删除 ${res.removed} 条日志，另有 ${missingCount} 条未命中。`
        toast.warning(msg)
        setWriteNotice({
          tone: 'warning',
          title: res.degraded ? '部分删除完成（降级写入告警）' : '部分日志已删除',
          message: res.degraded
            ? `${msg} 服务端标记本次删除存在降级（degraded=true），请核对最新列表。`
            : msg,
        })
      } else {
        const msg = `已删除 ${res.removed} 条系统日志（不会影响图片任务、图库产物或累计计量）。`
        if (res.degraded) {
          toast.warning(`${msg}（写入处于降级模式）`)
          setWriteNotice({
            tone: 'warning',
            title: '删除已完成（降级写入告警）',
            message: `${msg} 服务端返回 degraded=true，建议稍后再次刷新确认持久化状态。`,
          })
        } else {
          toast.success(msg)
          setWriteNotice(null)
        }
      }

      // 删后刷新列表；若当前非第 1 页且本页已删空，自动回退上一页
      if (res.removed > 0 && urlPage > 1 && res.removed >= currentItemCount) {
        onUpdateUrlSearch(
          buildLogsUrlSearch({
            type: logType,
            channel,
            status,
            startDate,
            endDate,
            page: urlPage - 1,
            pageSize,
          }),
          { replace: true },
        )
      } else {
        await fetchLogs(scopeKey)
      }
    } catch (err) {
      if (
        !mountedRef.current ||
        controller.signal.aborted ||
        startEpoch !== sessionEpochRef.current ||
        isAbortError(err)
      ) {
        return
      }
      setDeleteConfirmScoped(null)

      if (
        err instanceof ConsoleServiceError &&
        (err.status === 409 || err.kind === 'conflict')
      ) {
        const conflictMsg =
          resolveSafeLogErrorMessage(
            err,
            '日志删除触发版本或并发冲突，已刷新列表供重新核对，系统不会自动重放该删除请求。',
          )
        setWriteNotice({
          tone: 'warning',
          title: '删除发生并发/版本冲突（409）',
          message: `${conflictMsg} 已自动重新拉取当前页，请核对后重新选择。`,
        })
        toast.warning('删除发生冲突（409），已刷新列表供重核')
        selection.clearSelection()
        await fetchLogs(scopeKey)
        return
      }

      if (err instanceof ConsoleServiceError && err.outcomeUnknown) {
        const unknownMsg = resolveSafeLogErrorMessage(
          err,
          '删除请求结果未知（网络中断或超时），请刷新列表核实实际删除情况，切勿盲目重复提交。',
        )
        setWriteNotice({
          tone: 'warning',
          title: '删除结果未知，请刷新核实',
          message: unknownMsg,
        })
        toast.warning('删除结果未知，请刷新列表核实')
        return
      }

      const errMsg = resolveSafeLogErrorMessage(err, '删除系统日志失败。')
      setWriteNotice({
        tone: 'danger',
        title: '删除系统日志失败',
        message: errMsg,
      })
      toast.error(errMsg)
    } finally {
      if (deleteAbortRef.current === controller) {
        deleteAbortRef.current = null
      }
      deletingRef.current = false
      if (mountedRef.current) {
        setIsDeleting(false)
      }
    }
  }

  // Facet 下拉选项（后端按当前筛选返回）
  const endpointOptions = React.useMemo(() => {
    const entries = sortFacetEntries(snapshot?.facets.endpoints ?? {})
    if (endpoint && !entries.some(([k]) => k === endpoint)) {
      entries.unshift([endpoint, 0])
    }
    return entries
  }, [endpoint, snapshot?.facets.endpoints])

  const modelOptions = React.useMemo(() => {
    const entries = sortFacetEntries(snapshot?.facets.models ?? {})
    if (model && !entries.some(([k]) => k === model)) {
      entries.unshift([model, 0])
    }
    return entries
  }, [model, snapshot?.facets.models])

  const accountOptions = React.useMemo(() => {
    const entries = sortFacetEntries(snapshot?.facets.accounts ?? {})
    if (account && !entries.some(([k]) => k === account)) {
      entries.unshift([account, 0])
    }
    return entries
  }, [account, snapshot?.facets.accounts])

  const endpointSelectOptions = React.useMemo<SearchableSelectOption[]>(
    () =>
      endpointOptions.map(([ep, cnt]) => ({
        value: ep,
        label: ep,
        hint: cnt > 0 ? String(cnt) : undefined,
      })),
    [endpointOptions],
  )

  const modelSelectOptions = React.useMemo<SearchableSelectOption[]>(
    () =>
      modelOptions.map(([m, cnt]) => ({
        value: m,
        label: m,
        hint: cnt > 0 ? String(cnt) : undefined,
      })),
    [modelOptions],
  )

  const accountSelectOptions = React.useMemo<SearchableSelectOption[]>(
    () =>
      accountOptions.map(([accId, cnt]) => ({
        value: accId,
        label: accId,
        hint: cnt > 0 ? String(cnt) : undefined,
      })),
    [accountOptions],
  )

  const advancedFacetCount =
    (endpoint ? 1 : 0) + (model ? 1 : 0) + (account ? 1 : 0)
  const mobileSheetFilterCount =
    (logType !== 'call' ? 1 : 0) +
    (channel !== 'all' ? 1 : 0) +
    (status !== 'all' ? 1 : 0) +
    (startDate || endDate ? 1 : 0) +
    advancedFacetCount

  const isEmpty = Boolean(snapshot && snapshot.items.length === 0)

  const statPillItems = React.useMemo<StatPillItem[]>(
    () =>
      snapshot
        ? [
            { id: 'total', label: '共', value: snapshot.total, tone: 'primary' },
            {
              id: 'success',
              label: '成功',
              value: snapshot.stats.success,
              tone: 'ok',
            },
            {
              id: 'failed',
              label: '失败',
              value: snapshot.stats.failed,
              tone: 'err',
            },
            {
              id: 'limited',
              label: '限流',
              value: snapshot.stats.limited,
              tone: 'warn',
            },
            {
              id: 'image',
              label: '生图',
              value: snapshot.stats.image,
              tone: 'info',
            },
          ]
        : [],
    [snapshot],
  )

  const exportDropdown = (
    <Popover open={exportMenuOpen} onOpenChange={setExportMenuOpen}>
      <PopoverTrigger asChild>
        <Button
          variant="outline"
          size="sm"
          disabled={!snapshot}
          aria-label="导出系统日志"
          className="h-7 gap-1 px-2.5 text-[12px]"
        >
          <Download className="size-3.5" aria-hidden="true" />
          <span>导出</span>
          <ChevronDown className="size-3" aria-hidden="true" />
        </Button>
      </PopoverTrigger>
      <PopoverContent
        align="end"
        sideOffset={6}
        aria-label="系统日志导出菜单"
        className="w-64 p-1.5"
      >
        <button
          type="button"
          disabled={!snapshot}
          onClick={() => {
            setExportMenuOpen(false)
            handleExportCurrentPage()
          }}
          className="flex w-full cursor-pointer flex-col items-start gap-0.5 rounded-lg px-2.5 py-2 text-left transition-colors hover:bg-[var(--elevated)] disabled:cursor-not-allowed disabled:opacity-50"
        >
          <span className="flex items-center gap-1.5 text-[12.5px] font-medium text-[var(--foreground)]">
            <Download
              className="size-3.5 text-[var(--primary-text)]"
              aria-hidden="true"
            />
            <span>导出当前页 JSON</span>
          </span>
          <span className="pl-5 text-[11px] text-[var(--muted-foreground)] num-tabular">
            第 {urlPage} 页 · 共 {snapshot?.items.length ?? 0} 条脱敏记录（与勾选无关）
          </span>
        </button>
      </PopoverContent>
    </Popover>
  )

  const refreshButton = (
    <RefreshButton
      label="刷新系统日志"
      onRefresh={() => fetchLogs(scopeKey)}
    />
  )

  const clearAllButton = hasActiveFilters && (
    <Tooltip>
      <TooltipTrigger asChild>
        <Button
          variant="ghost"
          size="icon-sm"
          aria-label="清除全部系统日志筛选"
          onClick={handleResetFilters}
          className="shrink-0 text-[var(--primary-text)] hover:bg-[var(--primary-soft)]"
        >
          <FunnelX className="size-4" aria-hidden="true" />
        </Button>
      </TooltipTrigger>
      <TooltipContent side="bottom">清除全部筛选</TooltipContent>
    </Tooltip>
  )

  return (
    <div
      className={cn(
        'flex min-w-0 flex-col gap-2.5',
        !isMobile && 'h-full min-h-0 flex-1',
      )}
    >
      {/* DawmUI 四象限工具栏：桌面双行 .dk-toolbar-box（无横线）；移动端紧凑双行 + 底部筛选 Sheet */}
      <section
        aria-label="系统日志筛选与操作工具栏"
        className="flex shrink-0 flex-col gap-2"
      >
        {isMobile ? (
          <>
            <div className="flex items-center gap-2">
              <div className="relative min-w-0 flex-1">
                <Search
                  className="pointer-events-none absolute left-2.5 top-1/2 size-3.5 -translate-y-1/2 text-[var(--muted-foreground)]"
                  aria-hidden="true"
                />
                <Input
                  value={searchInput}
                  aria-label="页内关键词搜索"
                  placeholder="搜索摘要、模型、接口…"
                  className="pl-8 pr-8"
                  onCompositionStart={() => {
                    isComposingRef.current = true
                  }}
                  onCompositionEnd={(e) => {
                    isComposingRef.current = false
                    const val = e.currentTarget.value
                    setSearchInput(val)
                    scheduleSearchCommit(val)
                  }}
                  onChange={(e) => {
                    const val = e.target.value
                    setSearchInput(val)
                    if (!isComposingRef.current) {
                      scheduleSearchCommit(val)
                    }
                  }}
                  onKeyDown={(e) => {
                    if (
                      e.key === 'Enter' &&
                      !isComposingRef.current &&
                      !e.nativeEvent.isComposing
                    ) {
                      e.preventDefault()
                      if (searchDebounceTimerRef.current !== null) {
                        window.clearTimeout(searchDebounceTimerRef.current)
                        searchDebounceTimerRef.current = null
                      }
                      commitSearchTerm(searchInput)
                    }
                  }}
                />
                {searchInput.length > 0 && (
                  <button
                    type="button"
                    aria-label="清空日志搜索"
                    onClick={() => {
                      if (searchDebounceTimerRef.current !== null) {
                        window.clearTimeout(searchDebounceTimerRef.current)
                        searchDebounceTimerRef.current = null
                      }
                      setSearchInput('')
                      commitSearchTerm('')
                    }}
                    className="absolute right-1.5 top-1/2 inline-flex size-6 -translate-y-1/2 cursor-pointer items-center justify-center rounded-md text-[var(--muted-foreground)] hover:bg-[var(--elevated)] hover:text-[var(--foreground)]"
                  >
                    <X className="size-3.5" aria-hidden="true" />
                  </button>
                )}
              </div>

              <Button
                variant={mobileSheetFilterCount > 0 ? 'subtle' : 'secondary'}
                size="md"
                onClick={() => setMobileFilterOpen(true)}
                aria-label={
                  mobileSheetFilterCount > 0
                    ? `筛选（已选 ${mobileSheetFilterCount} 项）`
                    : '筛选'
                }
                className="shrink-0 px-3"
              >
                <SlidersHorizontal className="size-3.5" aria-hidden="true" />
                <span>筛选</span>
                {mobileSheetFilterCount > 0 && (
                  <span className="inline-flex h-4 min-w-4 items-center justify-center rounded-full bg-[var(--primary-solid)] px-1 text-[11px] font-semibold text-[var(--primary-solid-foreground)] num-tabular">
                    {mobileSheetFilterCount}
                  </span>
                )}
              </Button>

              {refreshButton}
            </div>

            <div className="flex items-center justify-between gap-2 rounded-xl border border-[var(--border)] bg-[var(--card)] px-3 py-2">
              <label className="inline-flex shrink-0 cursor-pointer select-none items-center gap-2 text-[12px] font-medium text-[var(--foreground)]">
                <Checkbox
                  checked={
                    selection.allVisibleSelected
                      ? true
                      : selection.someVisibleSelected
                        ? 'indeterminate'
                        : false
                  }
                  disabled={deleteActionDisabled || deletableIds.length === 0}
                  aria-label="全选本页可删日志"
                  onCheckedChange={(checked) =>
                    selection.toggleAllVisible(checked === true)
                  }
                />
                <span>全选本页</span>
              </label>

              <div
                role="status"
                aria-live="polite"
                data-testid="system-logs-stats"
                className="console-scroll min-w-0 flex-1 overflow-x-auto whitespace-nowrap text-[11.5px] text-[var(--muted-foreground)] num-tabular"
              >
                {snapshot ? (
                  <span>
                    共{' '}
                    <strong className="text-[var(--foreground)]">
                      {snapshot.total}
                    </strong>{' '}
                    条 · 成功{' '}
                    <strong className="text-[var(--status-normal)]">
                      {snapshot.stats.success}
                    </strong>{' '}
                    · 失败{' '}
                    <strong className="text-[var(--status-abnormal)]">
                      {snapshot.stats.failed}
                    </strong>{' '}
                    · 限流{' '}
                    <strong className="text-[var(--status-limited)]">
                      {snapshot.stats.limited}
                    </strong>{' '}
                    · 生图{' '}
                    <strong className="text-[var(--foreground)]">
                      {snapshot.stats.image}
                    </strong>{' '}
                    ({formatLogScopeLabel(snapshot.totalScope)})
                    {snapshot.hasMore ? ' · 还有后续页' : ''}
                  </span>
                ) : (
                  <span>{isInitialError ? '统计暂不可用' : '加载统计中…'}</span>
                )}
              </div>

              <div className="shrink-0">{exportDropdown}</div>
            </div>
          </>
        ) : (
          <div className="dk-toolbar-box space-y-2 rounded-xl border border-[var(--border)] bg-[var(--card)] px-3 py-2.5 shadow-[var(--shadow-sm)] [@media(max-height:480px)]:space-y-1 [@media(max-height:480px)]:py-1">
            {/* Row 1：日期范围 → 弹性搜索 → 类型 / 渠道 / 状态 → L2 更多筛选 Popover → 按需 FunnelX */}
            <div className="flex flex-wrap items-center gap-2">
              <CalendarDateRangePicker
                startDate={startDate}
                endDate={endDate}
                onChange={({ startDate: s, endDate: e }) =>
                  updateUrlFilters({ startDate: s, endDate: e, page: 1 })
                }
                ariaLabel="日志日期范围"
                className="max-w-[200px] shrink-0"
              />

              <div className="relative w-[196px] min-w-0 transition-[width] duration-200 ease-out focus-within:w-[248px]">
                <Search
                  className="pointer-events-none absolute left-2.5 top-1/2 size-3.5 -translate-y-1/2 text-[var(--muted-foreground)]"
                  aria-hidden="true"
                />
                <Input
                  value={searchInput}
                  aria-label="页内关键词搜索"
                  placeholder="搜索摘要、模型、接口…"
                  className="h-8 pl-8 pr-7 text-[12.5px]"
                  onCompositionStart={() => {
                    isComposingRef.current = true
                  }}
                  onCompositionEnd={(e) => {
                    isComposingRef.current = false
                    const val = e.currentTarget.value
                    setSearchInput(val)
                    scheduleSearchCommit(val)
                  }}
                  onChange={(e) => {
                    const val = e.target.value
                    setSearchInput(val)
                    if (!isComposingRef.current) {
                      scheduleSearchCommit(val)
                    }
                  }}
                  onKeyDown={(e) => {
                    if (
                      e.key === 'Enter' &&
                      !isComposingRef.current &&
                      !e.nativeEvent.isComposing
                    ) {
                      e.preventDefault()
                      if (searchDebounceTimerRef.current !== null) {
                        window.clearTimeout(searchDebounceTimerRef.current)
                        searchDebounceTimerRef.current = null
                      }
                      commitSearchTerm(searchInput)
                    }
                  }}
                />
                {searchInput.length > 0 && (
                  <button
                    type="button"
                    aria-label="清空日志搜索"
                    onClick={() => {
                      if (searchDebounceTimerRef.current !== null) {
                        window.clearTimeout(searchDebounceTimerRef.current)
                        searchDebounceTimerRef.current = null
                      }
                      setSearchInput('')
                      commitSearchTerm('')
                    }}
                    className="absolute right-1 top-1/2 inline-flex size-6 -translate-y-1/2 cursor-pointer items-center justify-center rounded-md text-[var(--muted-foreground)] hover:bg-[var(--hover)] hover:text-[var(--foreground)]"
                  >
                    <X className="size-3.5" aria-hidden="true" />
                  </button>
                )}
              </div>

              <Select
                value={logType}
                onValueChange={(v) =>
                  updateUrlFilters({ type: v as LogsTypeFilter, page: 1 })
                }
              >
                <SelectTrigger
                  aria-label="筛选日志类型"
                  className="h-8 w-[100px] shrink-0 px-2 text-[12.5px]"
                >
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="call">调用日志</SelectItem>
                  <SelectItem value="account">账号日志</SelectItem>
                  <SelectItem value="all">全部类型</SelectItem>
                </SelectContent>
              </Select>

              <Select
                value={channel}
                onValueChange={(v) =>
                  updateUrlFilters({ channel: v as F4ChannelFilter, page: 1 })
                }
              >
                <SelectTrigger
                  aria-label="筛选渠道"
                  className="h-8 w-[104px] shrink-0 px-2 text-[12.5px]"
                >
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="all">全部渠道</SelectItem>
                  <SelectItem value="chatgpt">ChatGPT</SelectItem>
                  <SelectItem value="vivify">Vivify</SelectItem>
                  <SelectItem value="igly">igly</SelectItem>
                </SelectContent>
              </Select>

              <Select
                value={status}
                onValueChange={(v) =>
                  updateUrlFilters({ status: v as LogsStatusFilter, page: 1 })
                }
              >
                <SelectTrigger
                  aria-label="筛选状态"
                  className="h-8 w-[98px] shrink-0 px-2 text-[12.5px]"
                >
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="all">全部状态</SelectItem>
                  <SelectItem value="success">成功</SelectItem>
                  <SelectItem value="failed">失败</SelectItem>
                  <SelectItem value="limited">限流</SelectItem>
                </SelectContent>
              </Select>

              {/* L2 渐进披露 Popover：动态分面筛选（接口路径 / 模型 / 账号 ID） */}
              <Popover open={moreFilterOpen} onOpenChange={setMoreFilterOpen}>
                <PopoverTrigger asChild>
                  <Button
                    variant={advancedFacetCount > 0 ? 'subtle' : 'outline'}
                    size="sm"
                    aria-label="更多筛选条件"
                    className="h-8 shrink-0 gap-1.5 px-2.5 text-[12px]"
                  >
                    <SlidersHorizontal
                      className="size-3.5"
                      aria-hidden="true"
                    />
                    <span>更多</span>
                    {advancedFacetCount > 0 && (
                      <span className="inline-flex h-4 min-w-4 items-center justify-center rounded-full bg-[var(--primary-solid)] px-1 text-[10.5px] font-semibold text-[var(--primary-solid-foreground)] num-tabular">
                        {advancedFacetCount}
                      </span>
                    )}
                  </Button>
                </PopoverTrigger>
                <PopoverContent
                  align="end"
                  sideOffset={6}
                  aria-label="更多筛选条件面板"
                  className="w-[300px] space-y-3 p-3"
                >
                  <div className="flex items-center justify-between gap-2">
                    <span className="text-[12px] font-semibold text-[var(--foreground)]">
                      更多筛选（页内）
                    </span>
                    {advancedFacetCount > 0 && (
                      <button
                        type="button"
                        onClick={handleResetAdvancedFacets}
                        className="cursor-pointer text-[11.5px] font-medium text-[var(--primary-text)] hover:underline"
                      >
                        清空高级筛选
                      </button>
                    )}
                  </div>

                  <div className="space-y-1">
                    <span className="block text-[11.5px] font-medium text-[var(--muted-foreground)]">
                      接口路径
                    </span>
                    <SearchableSelect
                      value={endpoint || ALL_VALUE}
                      onValueChange={(v) =>
                        handleMemoryFacetChange(setEndpoint, v)
                      }
                      options={endpointSelectOptions}
                      allOption={{ value: ALL_VALUE, label: '全部接口' }}
                      searchThreshold={8}
                      ariaLabel="筛选接口路径"
                      placeholder="全部接口"
                      searchPlaceholder="搜索接口路径…"
                      className="w-full"
                    />
                  </div>

                  <div className="space-y-1">
                    <span className="block text-[11.5px] font-medium text-[var(--muted-foreground)]">
                      模型
                    </span>
                    <SearchableSelect
                      value={model || ALL_VALUE}
                      onValueChange={(v) =>
                        handleMemoryFacetChange(setModel, v)
                      }
                      options={modelSelectOptions}
                      allOption={{ value: ALL_VALUE, label: '全部模型' }}
                      searchThreshold={8}
                      ariaLabel="筛选模型"
                      placeholder="全部模型"
                      searchPlaceholder="搜索模型…"
                      className="w-full"
                    />
                  </div>

                  <div className="space-y-1">
                    <span className="block text-[11.5px] font-medium text-[var(--muted-foreground)]">
                      账号 ID
                    </span>
                    <SearchableSelect
                      value={account || ALL_VALUE}
                      onValueChange={(v) =>
                        handleMemoryFacetChange(setAccount, v)
                      }
                      options={accountSelectOptions}
                      allOption={{ value: ALL_VALUE, label: '全部账号' }}
                      searchThreshold={8}
                      ariaLabel="按账号 ID 筛选"
                      placeholder="全部账号"
                      searchPlaceholder="搜索账号 ID…"
                      className="w-full"
                    />
                    <p className="text-[11px] text-[var(--muted-foreground)]">
                      按服务端 account_id 匹配（非邮箱）
                    </p>
                  </div>
                </PopoverContent>
              </Popover>

              <div className="size-8 shrink-0">{clearAllButton}</div>
            </div>

            {/* Row 2：无横线，左独立 28px 彩色竖条统计胶囊 + 口径提示，右齐高维护簇（刷新 → 视图列显隐 → 导出下拉） */}
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div
                role="status"
                aria-live="polite"
                data-testid="system-logs-stats"
                className="flex min-w-0 flex-wrap items-center gap-2"
              >
                {snapshot ? (
                  <>
                    <StatPills
                      items={statPillItems}
                      ariaLabel="系统日志统计"
                    />
                    <span className="inline-flex h-7 shrink-0 items-center rounded-full border border-[var(--border)] bg-[var(--elevated)]/70 px-2.5 text-[11.5px] font-medium text-[var(--muted-foreground)]">
                      {formatLogScopeLabel(snapshot.totalScope)}
                    </span>
                    {snapshot.hasMore && (
                      <Badge
                        variant="info"
                        className="h-6 shrink-0 px-2 text-[11px]"
                      >
                        还有后续页
                      </Badge>
                    )}
                    <Tooltip>
                      <TooltipTrigger asChild>
                        <button
                          type="button"
                          aria-label="查看统计与分面口径说明"
                          className="inline-flex size-6 shrink-0 cursor-pointer items-center justify-center rounded-full text-[var(--subtle-foreground)] transition-colors hover:bg-[var(--hover)] hover:text-[var(--foreground)]"
                        >
                          <Info className="size-3.5" aria-hidden="true" />
                        </button>
                      </TooltipTrigger>
                      <TooltipContent
                        side="bottom"
                        className="max-w-xs text-[11.5px] leading-relaxed"
                      >
                        总数口径：{formatLogScopeLabel(snapshot.totalScope)}；统计口径：
                        {formatLogScopeLabel(snapshot.statsScope)}；分面口径：
                        {formatLogScopeLabel(snapshot.facetsScope)}（均按服务端返回直出）。
                      </TooltipContent>
                    </Tooltip>
                  </>
                ) : (
                  <span className="inline-flex h-7 items-center rounded-full border border-[var(--border)] bg-[var(--card)] px-3 text-[12px] text-[var(--muted-foreground)]">
                    {isInitialError ? '统计暂不可用' : '加载统计中…'}
                  </span>
                )}
              </div>

              <div className="dk-toolbar-maint flex shrink-0 items-center gap-1.5">
                {refreshButton}
                <TableColumnMenu
                  columns={SYSTEM_LOGS_COLUMNS}
                  visible={columnVis.visible}
                  defaultVisible={DEFAULT_SYSTEM_LOGS_COLUMNS}
                  onToggle={columnVis.setColumnVisible}
                  onReset={columnVis.reset}
                />
                {exportDropdown}
              </div>
            </div>
          </div>
        )}
      </section>

      {/* 同条件刷新失败告警（保留旧页但禁用写动作） */}
      {isRefreshError && (
        <div
          role="alert"
          className="flex shrink-0 items-center justify-between gap-3 rounded-xl border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)] px-3 py-2 text-[12px]"
        >
          <div className="flex min-w-0 items-start gap-2">
            <AlertTriangle
              className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
              aria-hidden="true"
            />
            <div className="min-w-0 space-y-0.5">
              <p className="font-medium text-[var(--foreground)]">
                刷新失败，当前展示上次成功结果（删除操作已安全锁定，刷新恢复后解锁）
              </p>
              <p className="text-[var(--muted-foreground)]">{loadError}</p>
            </div>
          </div>
          <Button
            variant="outline"
            size="sm"
            onClick={() => void fetchLogs(scopeKey)}
          >
            重试
          </Button>
        </div>
      )}

      {/* 写反馈告警（409 冲突 / 零命中 / 部分删除 / 降级写入 / 未知结果） */}
      {writeNotice && (
        <div
          role="alert"
          className={cn(
            'flex shrink-0 items-start justify-between gap-3 rounded-xl border px-3 py-2 text-[12px]',
            writeNotice.tone === 'danger'
              ? 'border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] text-[var(--foreground)]'
              : writeNotice.tone === 'warning'
                ? 'border-[var(--status-limited-border)] bg-[var(--status-limited-bg)] text-[var(--foreground)]'
                : 'border-[var(--status-info-border)] bg-[var(--status-info-bg)]/60 text-[var(--foreground)]',
          )}
        >
          <div className="flex min-w-0 items-start gap-2">
            <ShieldAlert
              className="mt-0.5 size-4 shrink-0"
              aria-hidden="true"
            />
            <div className="min-w-0 space-y-0.5">
              <p className="font-semibold">{writeNotice.title}</p>
              <p className="text-[var(--muted-foreground)]">
                {writeNotice.message}
              </p>
            </div>
          </div>
          <button
            type="button"
            aria-label="关闭通知"
            onClick={() => setWriteNotice(null)}
            className="inline-flex size-6 shrink-0 cursor-pointer items-center justify-center rounded-md text-[var(--muted-foreground)] hover:bg-[var(--hover)]"
          >
            <X className="size-3.5" aria-hidden="true" />
          </button>
        </div>
      )}

      {/* 主列表区域：桌面固定吸顶表头 + .console-scroll 表体滚动；移动/短横屏单列卡片流 */}
      <div
        className={cn(
          'relative min-w-0',
          !isMobile && 'flex min-h-0 flex-1 flex-col',
        )}
      >
        <div
          ref={listScrollRef}
          role="region"
          aria-label="系统日志列表"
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
              className="flex flex-1 flex-col items-center justify-center gap-3 rounded-xl border border-[var(--status-abnormal-border)] bg-[var(--card)] px-6 py-10 text-center"
            >
              <div className="inline-flex size-10 items-center justify-center rounded-full bg-[var(--status-abnormal-bg)] text-[var(--status-abnormal)]">
                <AlertTriangle className="size-5" aria-hidden="true" />
              </div>
              <div className="space-y-1">
                <h2 className="text-[14.5px] font-semibold text-[var(--foreground)]">
                  系统日志读取失败
                </h2>
                <p className="max-w-md text-[12px] text-[var(--muted-foreground)]">
                  {loadError}
                </p>
              </div>
              <Button
                variant="primary"
                size="sm"
                onClick={() => void fetchLogs(scopeKey)}
              >
                重试
              </Button>
            </div>
          ) : isEmpty ? (
            <div
              className={cn(
                'flex min-h-[200px] flex-1 flex-col items-center justify-center gap-1.5 px-4 py-10 text-center',
                isMobile &&
                  'rounded-xl border border-[var(--border)] bg-[var(--card)]',
              )}
            >
              <Inbox
                className="size-8 text-[var(--subtle-foreground)]"
                aria-hidden="true"
              />
              <p className="text-[14px] font-medium text-[var(--foreground)]">
                {hasActiveFilters ? '没有符合条件的系统日志' : '暂无系统日志'}
              </p>
              <p className="text-[12px] text-[var(--muted-foreground)]">
                {hasActiveFilters
                  ? '请调整上方筛选条件或点击清除筛选重试'
                  : '新产生的接口调用或账号事件将显示在此处'}
              </p>
            </div>
          ) : isMobile ? (
            <div className="space-y-2.5">
              {isInitialLoading
                ? showSkeleton &&
                  Array.from({ length: 4 }, (_, idx) => (
                    <div
                      key={`log-card-skel-${idx}`}
                      className="console-skeleton h-28 rounded-xl"
                    />
                  ))
                : items.map((item) => {
                    const statusMeta = formatLogStatusMeta(
                      item.status,
                      item.detail.statusCode ?? item.detail.httpStatus,
                    )
                    const rowDeletable = item.hasServerId && Boolean(item.id)
                    const rowId = item.id ?? ''
                    return (
                      <article
                        key={item.rowKey}
                        data-log-row={item.rowKey}
                        className="rounded-xl border border-[var(--border)] bg-[var(--card)] p-3 shadow-[var(--shadow-sm)]"
                      >
                        <div className="flex items-start justify-between gap-2">
                          <div className="flex min-w-0 items-center gap-2">
                            {rowDeletable && (
                              <Checkbox
                                checked={selection.isSelected(rowId)}
                                disabled={deleteActionDisabled}
                                aria-label={`选择日志 ${rowId}`}
                                onCheckedChange={(checked) =>
                                  selection.toggleOne(rowId, checked === true)
                                }
                              />
                            )}
                            <div className="flex flex-wrap items-center gap-1.5">
                              <Badge variant={statusMeta.variant}>
                                {statusMeta.label}
                              </Badge>
                              <Badge variant="neutral">
                                {formatLogTypeLabel(item.type)}
                              </Badge>
                              {item.channel && (
                                <Badge variant="primary">
                                  {formatTaskChannelLabel(item.channel)}
                                </Badge>
                              )}
                            </div>
                          </div>
                          <span className="shrink-0 text-[11px] text-[var(--muted-foreground)] num-tabular">
                            {formatLogDurationMs(item.durationMs)}
                          </span>
                        </div>

                        <p className="mt-2 line-clamp-2 break-words text-[12.5px] text-[var(--foreground)]">
                          {item.summary || item.endpoint || '—'}
                        </p>

                        <div className="mt-2 flex flex-wrap items-center gap-x-3 gap-y-1 text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                          <span>{formatLogTimestampUtc8(item.timestamp)}</span>
                          {item.model && (
                            <span className="font-mono-tech">{item.model}</span>
                          )}
                          {item.account && (
                            <span className="truncate">{item.account}</span>
                          )}
                        </div>

                        <div className="mt-2.5 flex items-center justify-end gap-1.5 border-t border-[var(--border)]/70 pt-2">
                          <Button
                            variant="outline"
                            size="sm"
                            data-log-detail-trigger={item.rowKey}
                            onClick={(e) => {
                              detailTriggerRef.current = e.currentTarget
                              setSelectedDetailScoped({ scopeKey, log: item })
                            }}
                          >
                            <Eye className="size-3.5" aria-hidden="true" />
                            <span>详情</span>
                          </Button>
                          {rowDeletable && (
                            <Button
                              variant="ghost"
                              size="sm"
                              disabled={deleteActionDisabled}
                              aria-label={`删除日志 ${rowId}`}
                              onClick={() =>
                                setDeleteConfirmScoped({
                                  scopeKey,
                                  mode: 'single',
                                  ids: [rowId],
                                })
                              }
                              className="text-[var(--status-abnormal)] hover:bg-[var(--status-abnormal-bg)]"
                            >
                              <Trash2 className="size-3.5" aria-hidden="true" />
                              <span>删除</span>
                            </Button>
                          )}
                        </div>
                      </article>
                    )
                  })}
            </div>
          ) : (
            <table className="w-full shrink-0 border-separate border-spacing-0 text-left">
              <thead>
                <tr>
                  <th
                    scope="col"
                    className="sticky top-0 z-10 h-9 w-10 border-b border-[var(--border)] bg-[var(--elevated)] px-3 text-center"
                  >
                    <Checkbox
                      checked={
                        selection.allVisibleSelected
                          ? true
                          : selection.someVisibleSelected
                            ? 'indeterminate'
                            : false
                      }
                      disabled={
                        deleteActionDisabled || deletableIds.length === 0
                      }
                      aria-label="全选本页可删日志"
                      onCheckedChange={(checked) =>
                        selection.toggleAllVisible(checked === true)
                      }
                    />
                  </th>
                  <th
                    scope="col"
                    className="sticky top-0 z-10 h-9 border-b border-[var(--border)] bg-[var(--elevated)] px-2.5 text-[12px] font-medium whitespace-nowrap text-[var(--muted-foreground)]"
                  >
                    时间（UTC+8）
                  </th>
                  {showTypeChannel && (
                    <th
                      scope="col"
                      className="sticky top-0 z-10 h-9 border-b border-[var(--border)] bg-[var(--elevated)] px-2.5 text-[12px] font-medium whitespace-nowrap text-[var(--muted-foreground)]"
                    >
                      类型 / 渠道
                    </th>
                  )}
                  <th
                    scope="col"
                    className="sticky top-0 z-10 h-9 border-b border-[var(--border)] bg-[var(--elevated)] px-2.5 text-[12px] font-medium whitespace-nowrap text-[var(--muted-foreground)]"
                  >
                    状态
                  </th>
                  {showEndpointModel && (
                    <th
                      scope="col"
                      className="sticky top-0 z-10 h-9 border-b border-[var(--border)] bg-[var(--elevated)] px-2.5 text-[12px] font-medium whitespace-nowrap text-[var(--muted-foreground)]"
                    >
                      接口 / 模型
                    </th>
                  )}
                  {showAccountDuration && (
                    <th
                      scope="col"
                      className="sticky top-0 z-10 h-9 border-b border-[var(--border)] bg-[var(--elevated)] px-2.5 text-[12px] font-medium whitespace-nowrap text-[var(--muted-foreground)]"
                    >
                      账号 / 耗时
                    </th>
                  )}
                  {showSummary && (
                    <th
                      scope="col"
                      className="sticky top-0 z-10 h-9 border-b border-[var(--border)] bg-[var(--elevated)] px-2.5 text-[12px] font-medium whitespace-nowrap text-[var(--muted-foreground)]"
                    >
                      摘要
                    </th>
                  )}
                  <th
                    scope="col"
                    className="sticky top-0 right-0 z-20 h-9 w-[104px] border-b border-l border-[var(--border)] bg-[var(--elevated)] px-2.5 text-center text-[12px] font-medium whitespace-nowrap text-[var(--muted-foreground)] [border-left-style:dashed]"
                  >
                    操作
                  </th>
                </tr>
              </thead>

              <tbody>
                {isInitialLoading
                  ? showSkeleton &&
                    Array.from({ length: 6 }, (_, idx) => (
                      <tr key={`sys-log-skel-${idx}`} aria-hidden="true">
                        {Array.from(
                          { length: visibleColumnCount },
                          (__, colIdx) => (
                            <td
                              key={`c-${colIdx}`}
                              className="h-12 border-b border-[var(--border)] px-3"
                            >
                              <div className="console-skeleton h-4 w-3/4 rounded" />
                            </td>
                          ),
                        )}
                      </tr>
                    ))
                  : items.map((item) => {
                      const statusMeta = formatLogStatusMeta(
                        item.status,
                        item.detail.statusCode ?? item.detail.httpStatus,
                      )
                      const rowDeletable = item.hasServerId && Boolean(item.id)
                      const rowId = item.id ?? ''

                      return (
                        <tr
                          key={item.rowKey}
                          data-log-row={item.rowKey}
                          className="group/row transition-colors hover:bg-[var(--hover)] [&:not(:last-child)>td]:border-b"
                        >
                          <td className="border-[var(--border)] px-3 py-2 text-center align-middle">
                            {rowDeletable ? (
                              <Checkbox
                                checked={selection.isSelected(rowId)}
                                disabled={deleteActionDisabled}
                                aria-label={`选择日志 ${rowId}`}
                                onCheckedChange={(checked) =>
                                  selection.toggleOne(rowId, checked === true)
                                }
                              />
                            ) : (
                              <span
                                title="此行缺少服务端真实 ID，不可删除"
                                className="text-[11px] text-[var(--subtle-foreground)]"
                              >
                                —
                              </span>
                            )}
                          </td>

                          <td className="border-[var(--border)] px-2.5 py-2 align-middle whitespace-nowrap">
                            <span className="font-mono-tech text-[12px] text-[var(--foreground)] num-tabular">
                              {formatLogTimestampUtc8(item.timestamp)}
                            </span>
                          </td>

                          {showTypeChannel && (
                            <td className="border-[var(--border)] px-2.5 py-2 align-middle">
                              <div className="flex flex-wrap items-center gap-1">
                                <Badge variant="neutral">
                                  {formatLogTypeLabel(item.type)}
                                </Badge>
                                {item.channel && (
                                  <Badge variant="primary">
                                    {formatTaskChannelLabel(item.channel)}
                                  </Badge>
                                )}
                              </div>
                            </td>
                          )}

                          <td className="border-[var(--border)] px-2.5 py-2 align-middle">
                            <Badge variant={statusMeta.variant}>
                              {statusMeta.label}
                            </Badge>
                          </td>

                          {showEndpointModel && (
                            <td className="max-w-[220px] border-[var(--border)] px-2.5 py-2 align-middle">
                              <div className="space-y-0.5">
                                <div
                                  className="truncate font-mono-tech text-[12px] text-[var(--foreground)]"
                                  title={item.endpoint || undefined}
                                >
                                  {item.endpoint || '—'}
                                </div>
                                <div
                                  className="truncate font-mono-tech text-[11px] text-[var(--muted-foreground)]"
                                  title={item.model || undefined}
                                >
                                  {item.model || '—'}
                                </div>
                              </div>
                            </td>
                          )}

                          {showAccountDuration && (
                            <td className="max-w-[170px] border-[var(--border)] px-2.5 py-2 align-middle">
                              <div className="space-y-0.5">
                                <div
                                  className="truncate text-[12px] text-[var(--foreground)]"
                                  title={item.account || item.accountId || undefined}
                                >
                                  {item.account || item.accountId || '—'}
                                </div>
                                <div className="text-[11px] text-[var(--muted-foreground)] num-tabular">
                                  {formatLogDurationMs(item.durationMs)}
                                </div>
                              </div>
                            </td>
                          )}

                          {showSummary && (
                            <td className="max-w-[280px] border-[var(--border)] px-2.5 py-2 align-middle">
                              <div
                                className="truncate text-[12.5px] text-[var(--foreground)]"
                                title={item.summary || undefined}
                              >
                                {item.summary || '—'}
                              </div>
                            </td>
                          )}

                          <td className="sticky right-0 z-[2] border-l border-[var(--border)] bg-[var(--card)] px-2 py-2 text-center align-middle transition-colors [border-left-style:dashed] group-hover/row:bg-[var(--elevated)]">
                            <div className="inline-flex items-center justify-center gap-1">
                              <Tooltip>
                                <TooltipTrigger asChild>
                                  <Button
                                    variant="ghost"
                                    size="icon-sm"
                                    data-log-detail-trigger={item.rowKey}
                                    aria-label={`查看日志详情 ${item.id ?? item.rowKey}`}
                                    onClick={(e) => {
                                      detailTriggerRef.current = e.currentTarget
                                      setSelectedDetailScoped({
                                        scopeKey,
                                        log: item,
                                      })
                                    }}
                                    className="size-7 hover:text-[var(--primary-text)]"
                                  >
                                    <Eye
                                      className="size-3.5"
                                      aria-hidden="true"
                                    />
                                  </Button>
                                </TooltipTrigger>
                                <TooltipContent side="bottom">
                                  查看详情
                                </TooltipContent>
                              </Tooltip>

                              {rowDeletable && (
                                <Tooltip>
                                  <TooltipTrigger asChild>
                                    <Button
                                      variant="ghost"
                                      size="icon-sm"
                                      disabled={deleteActionDisabled}
                                      aria-label={`删除日志 ${rowId}`}
                                      onClick={() =>
                                        setDeleteConfirmScoped({
                                          scopeKey,
                                          mode: 'single',
                                          ids: [rowId],
                                        })
                                      }
                                      className="size-7 hover:text-[var(--status-abnormal)]"
                                    >
                                      <Trash2
                                        className="size-3.5"
                                        aria-hidden="true"
                                      />
                                    </Button>
                                  </TooltipTrigger>
                                  <TooltipContent side="bottom">
                                    删除此条日志
                                  </TooltipContent>
                                </Tooltip>
                              )}
                            </div>
                          </td>
                        </tr>
                      )
                    })}
              </tbody>
            </table>
          )}
        </div>
      </div>

      {/* 勾选本页真实 ID 后才按需浮现的 DawmUI 轻浮动操作栏 (.dk-bulk-dock) */}
      {selection.selectedCount > 0 && (
        <div
          data-testid="system-logs-bulk-dock"
          role="region"
          aria-label="本页已选日志操作栏"
          className="dk-bulk-dock shrink-0 pt-0.5"
        >
          <div className="mx-auto flex w-fit max-w-full flex-wrap items-center gap-2 rounded-full border border-[var(--border-strong)] bg-[var(--popover)]/95 px-3.5 py-1.5 shadow-[var(--shadow-md)] backdrop-blur">
            <span className="text-[12px] font-medium text-[var(--foreground)] num-tabular">
              已选 {selection.selectedCount} 条（本页）
            </span>
            <Button
              variant="destructive"
              size="sm"
              disabled={deleteActionDisabled}
              title={
                !canDelete
                  ? '当前数据源未装配系统日志删除能力'
                  : writeLockedByStaleData
                    ? '当前列表刷新失败可能已过期，请刷新后再删除'
                    : '仅删除本页已勾选且具备服务端真实 ID 的日志'
              }
              onClick={() => {
                if (selection.selectedList.length === 0) return
                setDeleteConfirmScoped({
                  scopeKey,
                  mode: 'batch',
                  ids: [...selection.selectedList],
                })
              }}
              className="h-7 px-2.5 text-[12px]"
            >
              <Trash2 className="size-3.5" aria-hidden="true" />
              <span>删除已选 ({selection.selectedCount})</span>
            </Button>
            <Button
              variant="ghost"
              size="sm"
              onClick={selection.clearSelection}
              className="h-7 px-2 text-[12px]"
            >
              取消选择
            </Button>
          </div>
        </div>
      )}

      {/* 固定底部分页条（唯一分页，系统日志页长 20/50/100/200/500） */}
      <DataTablePagination
        page={urlPage}
        pageSize={pageSize}
        total={snapshot?.total ?? 0}
        itemCount={items.length}
        pageSizes={ALLOWED_SYSTEM_LOGS_PAGE_SIZES}
        disabled={!snapshot}
        ariaLabel="系统日志列表分页"
        navAriaLabel="系统日志分页导航"
        onPageChange={(nextPage) => updateUrlFilters({ page: nextPage })}
        onPageSizeChange={handlePageSizeChange}
      />

      {/* 移动端底部筛选 Sheet（日期范围 + 类型/渠道/状态 + 高级分面） */}
      <Dialog
        open={mobileFilterOpen && isMobile}
        onOpenChange={setMobileFilterOpen}
      >
        <DialogContent side="bottom" className="p-0">
          <div className="border-b border-[var(--border)] px-5 py-4 pr-12">
            <DialogTitle>筛选系统日志</DialogTitle>
            <DialogDescription className="mt-1">
              日期与主条件同步页面地址，高级分面仅在当前页内生效。
            </DialogDescription>
          </div>

          <div className="console-scroll flex-1 space-y-4 overflow-y-auto px-5 py-4">
            <div className="space-y-1.5">
              <span className="block text-[12px] font-medium text-[var(--muted-foreground)]">
                日期范围
              </span>
              <CalendarDateRangePicker
                startDate={startDate}
                endDate={endDate}
                onChange={({ startDate: s, endDate: e }) =>
                  updateUrlFilters({ startDate: s, endDate: e, page: 1 })
                }
                ariaLabel="移动端日志日期范围"
                className="w-full justify-between"
              />
            </div>

            <div className="grid grid-cols-3 gap-2">
              <div className="space-y-1.5">
                <span className="block text-[12px] font-medium text-[var(--muted-foreground)]">
                  类型
                </span>
                <Select
                  value={logType}
                  onValueChange={(v) =>
                    updateUrlFilters({ type: v as LogsTypeFilter, page: 1 })
                  }
                >
                  <SelectTrigger aria-label="移动端筛选日志类型" className="w-full">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="call">调用日志</SelectItem>
                    <SelectItem value="account">账号日志</SelectItem>
                    <SelectItem value="all">全部类型</SelectItem>
                  </SelectContent>
                </Select>
              </div>

              <div className="space-y-1.5">
                <span className="block text-[12px] font-medium text-[var(--muted-foreground)]">
                  渠道
                </span>
                <Select
                  value={channel}
                  onValueChange={(v) =>
                    updateUrlFilters({ channel: v as F4ChannelFilter, page: 1 })
                  }
                >
                  <SelectTrigger aria-label="移动端筛选渠道" className="w-full">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="all">全部渠道</SelectItem>
                    <SelectItem value="chatgpt">ChatGPT</SelectItem>
                    <SelectItem value="vivify">Vivify</SelectItem>
                    <SelectItem value="igly">igly</SelectItem>
                  </SelectContent>
                </Select>
              </div>

              <div className="space-y-1.5">
                <span className="block text-[12px] font-medium text-[var(--muted-foreground)]">
                  状态
                </span>
                <Select
                  value={status}
                  onValueChange={(v) =>
                    updateUrlFilters({ status: v as LogsStatusFilter, page: 1 })
                  }
                >
                  <SelectTrigger aria-label="移动端筛选状态" className="w-full">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="all">全部状态</SelectItem>
                    <SelectItem value="success">成功</SelectItem>
                    <SelectItem value="failed">失败</SelectItem>
                    <SelectItem value="limited">限流</SelectItem>
                  </SelectContent>
                </Select>
              </div>
            </div>

            <div className="space-y-1.5">
              <span className="block text-[12px] font-medium text-[var(--muted-foreground)]">
                接口路径
              </span>
              <SearchableSelect
                value={endpoint || ALL_VALUE}
                onValueChange={(v) => handleMemoryFacetChange(setEndpoint, v)}
                options={endpointSelectOptions}
                allOption={{ value: ALL_VALUE, label: '全部接口' }}
                searchThreshold={8}
                ariaLabel="移动端筛选接口路径"
                placeholder="全部接口"
                searchPlaceholder="搜索接口路径…"
                className="w-full"
              />
            </div>

            <div className="space-y-1.5">
              <span className="block text-[12px] font-medium text-[var(--muted-foreground)]">
                模型
              </span>
              <SearchableSelect
                value={model || ALL_VALUE}
                onValueChange={(v) => handleMemoryFacetChange(setModel, v)}
                options={modelSelectOptions}
                allOption={{ value: ALL_VALUE, label: '全部模型' }}
                searchThreshold={8}
                ariaLabel="移动端筛选模型"
                placeholder="全部模型"
                searchPlaceholder="搜索模型…"
                className="w-full"
              />
            </div>

            <div className="space-y-1.5">
              <span className="block text-[12px] font-medium text-[var(--muted-foreground)]">
                账号 ID
              </span>
              <SearchableSelect
                value={account || ALL_VALUE}
                onValueChange={(v) => handleMemoryFacetChange(setAccount, v)}
                options={accountSelectOptions}
                allOption={{ value: ALL_VALUE, label: '全部账号' }}
                searchThreshold={8}
                ariaLabel="移动端按账号 ID 筛选"
                placeholder="全部账号"
                searchPlaceholder="搜索账号 ID…"
                className="w-full"
              />
              <p className="text-[11px] text-[var(--muted-foreground)]">
                按服务端 account_id 匹配（非邮箱）
              </p>
            </div>
          </div>

          <div className="flex items-center justify-between gap-2 border-t border-[var(--border)] px-5 py-3.5">
            <Button variant="ghost" size="sm" onClick={handleResetFilters}>
              重置
            </Button>
            <Button
              variant="primary"
              size="md"
              onClick={() => setMobileFilterOpen(false)}
            >
              完成
            </Button>
          </div>
        </DialogContent>
      </Dialog>

      {/* 系统日志脱敏详情抽屉 */}
      <LogDetailDrawer
        log={activeDetailLog}
        isMobile={isMobile}
        hasUpperOverlay={hasUpperOverlay || Boolean(activeDeleteConfirm)}
        triggerElementRef={detailTriggerRef}
        onClose={() => setSelectedDetailScoped(null)}
        onOpenImageTask={onOpenImageTask}
      />

      {/* 单删 / 本页已选批量删除二次确认框 */}
      <ConfirmActionDialog
        open={Boolean(activeDeleteConfirm)}
        onOpenChange={(nextOpen) => {
          if (!nextOpen && !isDeleting) {
            setDeleteConfirmScoped(null)
          }
        }}
        title={
          activeDeleteConfirm?.mode === 'batch'
            ? '确认删除本页已选系统日志？'
            : '确认删除该条系统日志？'
        }
        description="将按服务端真实日志 ID 执行删除操作，删除后无法从日志列表恢复。"
        summaryItems={
          activeDeleteConfirm
            ? [
                {
                  label: '待删除范围',
                  value:
                    activeDeleteConfirm.mode === 'batch'
                      ? '本页已勾选日志'
                      : '单条日志记录',
                },
                {
                  label: '真实日志 ID 数量',
                  value: `${activeDeleteConfirm.ids.length} 条`,
                  tone: 'danger',
                },
              ]
            : undefined
        }
        warningNote="删除日志不会删除图片任务、图库产物或累计计量。"
        confirmLabel="确认删除"
        submittingLabel="删除中…"
        confirmVariant="destructive"
        submitting={isDeleting}
        onConfirm={handleConfirmDelete}
      />
    </div>
  )
}
