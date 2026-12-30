import * as React from 'react'
import {
  AlertTriangle,
  Eye,
  FunnelX,
  Inbox,
  Info,
  Search,
  SlidersHorizontal,
  X,
} from 'lucide-react'
import { isAbortError } from '@/api/http'
import { CalendarDateRangePicker } from '@/components/console/CalendarDateRangePicker'
import { DataTablePagination } from '@/components/console/DataTablePagination'
import { StatPills, type StatPillItem } from '@/components/console/StatPills'
import {
  TableColumnMenu,
  usePersistedColumnVisibility,
  type TableColumnMenuOption,
} from '@/components/console/TableColumnMenu'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { RefreshButton } from '@/components/ui/refresh-button'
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
import type {
  ImageTaskSummaryItem,
  ImageTasksListResponse,
} from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import { useDelayedLoading } from '@/hooks/useDelayedLoading'
import {
  useIsMidNarrowViewport,
  useIsMobileViewport,
} from '@/hooks/useMediaQuery'
import {
  createScopedFetchingStore,
  resolveSafeLogErrorMessage,
} from '@/features/logs/logsFormat'
import {
  validateTaskIdDraft,
  type F4ChannelFilter,
  type ImageTaskStatusFilter,
} from '@/lib/f4Query'
import {
  ALLOWED_IMAGE_TASKS_PAGE_SIZES,
  DEFAULT_IMAGE_TASKS_PAGE_SIZE,
  parseImageTasksPageSize,
  writeImageTasksPageSizePreference,
  type ImageTasksPageSize,
} from '@/lib/preferences'
import {
  buildImageTasksUrlSearch,
  resolveNormalizedImageTasksSearch,
  type ImageTasksUrlSearch,
} from '@/lib/routes'
import { cn } from '@/lib/utils'
import {
  formatRecoveryReason,
  formatTaskCallerKindLabel,
  formatTaskChannelLabel,
  formatTaskElapsed,
  formatTaskOperationLabel,
  formatTaskTimestampUtc8,
  generationStateMeta,
  recoveryStateMeta,
  settlementStateMeta,
  storageSummaryMeta,
} from './imageTasksMeta'

export interface ImageTasksPanelProps {
  urlSearch: ImageTasksUrlSearch
  onUpdateUrlSearch: (
    next: ImageTasksUrlSearch,
    options?: { replace?: boolean },
  ) => void
  onOpenTaskDetail: (taskId: string) => void
}

const EMPTY_TASKS: readonly ImageTaskSummaryItem[] = []

const IMAGE_TASKS_COLUMNS: readonly TableColumnMenuOption[] = [
  { id: 'taskId', label: '任务 ID / 渠道与模型', locked: true },
  { id: 'generation', label: '生成状态', locked: true },
  { id: 'settlement', label: '计量状态' },
  { id: 'recovery', label: '恢复状态' },
  { id: 'storage', label: '逐图存储摘要' },
  { id: 'createdAt', label: '创建时间 / 耗时' },
  { id: 'actions', label: '操作', locked: true },
]

const DEFAULT_IMAGE_TASKS_COLUMNS: Record<string, boolean> = {
  settlement: true,
  recovery: true,
  storage: true,
  createdAt: true,
}

/**
 * 图片任务台账面板（`/logs/tasks`）：
 * - URL 白名单同步 `channel/status/start_date/end_date/page/page_size`（20/50/100，默认 20）；
 * - 精确任务号查询驻留内存草稿（绝不进入 URL），经 `validateTaskIdDraft` 校验，非法立即行内报错且零请求；
 * - 明确区分总任务数 `total`、快照时间 `asOf` 与「本页计数」，标注仅展示可见图片任务不含孤立防重记录；
 * - 每行独立呈现生成状态、计量状态、恢复状态与逐图存储摘要，不提供导出或日志删除。
 */
export function ImageTasksPanel({
  urlSearch,
  onUpdateUrlSearch,
  onOpenTaskDetail,
}: ImageTasksPanelProps) {
  const { dataSource } = useConsoleServices()
  const session = useAuthSession()
  const isMobile = useIsMobileViewport()
  const isMidNarrow = useIsMidNarrowViewport()

  const columnVis = usePersistedColumnVisibility(
    'image-tasks',
    DEFAULT_IMAGE_TASKS_COLUMNS,
  )
  const showSettlement = columnVis.isVisible('settlement')
  const showRecovery = columnVis.isVisible('recovery')
  const showStorage = columnVis.isVisible('storage')
  const showCreatedAt = !isMidNarrow && columnVis.isVisible('createdAt')
  const visibleColumnCount =
    3 +
    (showSettlement ? 1 : 0) +
    (showRecovery ? 1 : 0) +
    (showStorage ? 1 : 0) +
    (showCreatedAt ? 1 : 0)

  // 1. URL 白名单参数与页长偏好规范化（带参不覆写偏好）
  const channel: F4ChannelFilter = urlSearch.channel ?? 'all'
  const status: ImageTaskStatusFilter = urlSearch.status ?? 'all'
  const startDate = urlSearch.start_date ?? ''
  const endDate = urlSearch.end_date ?? ''
  const urlPage = urlSearch.page ?? 1
  const normalizedResolution = resolveNormalizedImageTasksSearch(urlSearch)
  const pageSize: ImageTasksPageSize =
    urlSearch.page_size ??
    normalizedResolution.normalized.page_size ??
    DEFAULT_IMAGE_TASKS_PAGE_SIZE

  const lastNormalizedSigRef = React.useRef<string | null>(null)
  React.useEffect(() => {
    if (urlSearch.page_size !== undefined) {
      lastNormalizedSigRef.current = null
      return
    }
    const sig = `${urlSearch.channel ?? ''}|${urlSearch.status ?? ''}|${urlSearch.start_date ?? ''}|${urlSearch.end_date ?? ''}|${urlSearch.page ?? ''}`
    if (lastNormalizedSigRef.current === sig) return
    const { normalized, needsReplace } =
      resolveNormalizedImageTasksSearch(urlSearch)
    if (needsReplace) {
      lastNormalizedSigRef.current = sig
      onUpdateUrlSearch(normalized, { replace: true })
    }
  }, [urlSearch, onUpdateUrlSearch])

  // 2. 精确任务号内存草稿（绝不入 URL / history / storage）
  const [taskIdDraft, setTaskIdDraft] = React.useState('')
  const [appliedTaskId, setAppliedTaskId] = React.useState('')
  const [taskIdError, setTaskIdError] = React.useState('')
  const [mobileFilterOpen, setMobileFilterOpen] = React.useState(false)

  const listScrollRef = React.useRef<HTMLDivElement | null>(null)

  // 3. 按 sessionEpoch + 查询作用域严格隔离快照与错误态
  const scopeKey = [
    session.sessionEpoch,
    channel,
    status,
    startDate,
    endDate,
    appliedTaskId,
    urlPage,
    pageSize,
  ].join('|')

  const [snapshotEntry, setSnapshotEntry] = React.useState<{
    scopeKey: string
    data: ImageTasksListResponse | null
  }>({ scopeKey: '', data: null })
  const [errorEntry, setErrorEntry] = React.useState<{
    scopeKey: string
    title?: string
    message: string | null
  }>({ scopeKey: '', message: null })
  const [fetchingStore] = React.useState(createScopedFetchingStore)
  const fetchingScope = React.useSyncExternalStore(
    fetchingStore.subscribe,
    fetchingStore.getSnapshot,
  )

  const reqSeqRef = React.useRef(0)
  const activeAbortRef = React.useRef<AbortController | null>(null)
  const mountedRef = React.useRef(true)
  const sessionEpochRef = React.useRef(session.sessionEpoch)

  React.useLayoutEffect(() => {
    sessionEpochRef.current = session.sessionEpoch
  })

  const abortActiveFetch = React.useCallback(() => {
    reqSeqRef.current += 1
    if (activeAbortRef.current) {
      activeAbortRef.current.abort()
      activeAbortRef.current = null
    }
    fetchingStore.set('')
  }, [fetchingStore])

  React.useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
      abortActiveFetch()
    }
  }, [abortActiveFetch])

  // 浏览器 pagehide 立即中止在途请求并清空内存任务快照与精确任务号草稿
  React.useEffect(() => {
    if (typeof window === 'undefined') return
    const handlePageHide = () => {
      abortActiveFetch()
      setSnapshotEntry({ scopeKey: '', data: null })
      setErrorEntry({ scopeKey: '', message: null })
      setTaskIdDraft('')
      setAppliedTaskId('')
      setTaskIdError('')
      setMobileFilterOpen(false)
    }
    window.addEventListener('pagehide', handlePageHide)
    return () => {
      window.removeEventListener('pagehide', handlePageHide)
    }
  }, [abortActiveFetch])

  const fetchTasks = React.useCallback(
    (targetScopeKey: string): Promise<void> => {
      if (!session.authenticated) return Promise.resolve()
      const listFn = dataSource.listImageTasks
      if (typeof listFn !== 'function') return Promise.resolve()

      abortActiveFetch()
      const seq = reqSeqRef.current + 1
      reqSeqRef.current = seq
      const requestEpoch = sessionEpochRef.current
      const controller = new AbortController()
      activeAbortRef.current = controller

      fetchingStore.set(targetScopeKey)

      return (async () => {
        try {
          const res = await listFn(
            {
              channel: channel !== 'all' ? channel : undefined,
              status: status !== 'all' ? status : undefined,
              startDate: startDate || undefined,
              endDate: endDate || undefined,
              taskId: appliedTaskId || undefined,
              page: urlPage,
              pageSize,
            },
            controller.signal,
          )

          if (
            !mountedRef.current ||
            seq !== reqSeqRef.current ||
            controller.signal.aborted ||
            requestEpoch !== sessionEpochRef.current
          ) {
            return
          }

          // 精确任务号查询响应二次校验：最多返回 1 条且 taskId 必须大小写精确一致，否则拒显并告警
          if (appliedTaskId) {
            const hasMultiple = res.items.length > 1
            const hasMismatch = res.items.some(
              (it) => it.taskId !== appliedTaskId,
            )
            if (hasMultiple || hasMismatch) {
              setSnapshotEntry({ scopeKey: targetScopeKey, data: null })
              setErrorEntry({
                scopeKey: targetScopeKey,
                title: hasMultiple
                  ? '精确任务号查询返回重复记录，已拒绝展示'
                  : '精确任务号核验错配，已拒绝展示',
                message:
                  hasMultiple && hasMismatch
                    ? `精确任务号查询（${appliedTaskId}）返回了 ${res.items.length} 条记录且包含与目标不一致的任务号，已拒绝展示。`
                    : hasMultiple
                      ? `精确任务号查询（${appliedTaskId}）返回了 ${res.items.length} 条重复记录，超出唯一目标预期，已拒绝展示。`
                      : `精确任务号查询返回的任务号与目标「${appliedTaskId}」不一致，已拒绝展示。`,
              })
              return
            }
          }

          // 若列表清空（total === 0）或总页数缩减导致当前页越界，自动无痕回正
          if (urlPage > 1 && res.items.length === 0) {
            const maxPage =
              res.total === 0
                ? 1
                : Math.max(1, Math.ceil(res.total / pageSize))
            if (res.total === 0 || urlPage > maxPage) {
              onUpdateUrlSearch(
                buildImageTasksUrlSearch({
                  channel,
                  status,
                  startDate,
                  endDate,
                  page: maxPage,
                  pageSize,
                }),
                { replace: true },
              )
              return
            }
          }

          setSnapshotEntry({ scopeKey: targetScopeKey, data: res })
          setErrorEntry({ scopeKey: targetScopeKey, message: null })
        } catch (err) {
          if (
            !mountedRef.current ||
            seq !== reqSeqRef.current ||
            controller.signal.aborted ||
            isAbortError(err) ||
            requestEpoch !== sessionEpochRef.current
          ) {
            return
          }
          setErrorEntry({
            scopeKey: targetScopeKey,
            message: resolveSafeLogErrorMessage(
              err,
              '图片任务列表读取失败，请稍后重试。',
            ),
          })
        } finally {
          if (activeAbortRef.current === controller) {
            activeAbortRef.current = null
          }
          if (seq === reqSeqRef.current) {
            fetchingStore.set('')
          }
        }
      })()
    },
    [
      abortActiveFetch,
      appliedTaskId,
      channel,
      dataSource.listImageTasks,
      endDate,
      fetchingStore,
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
    void fetchTasks(scopeKey)
    return () => {
      abortActiveFetch()
    }
  }, [abortActiveFetch, fetchTasks, scopeKey, session.authenticated])

  const hasListApi = typeof dataSource.listImageTasks === 'function'
  const snapshot =
    session.authenticated && snapshotEntry.scopeKey === scopeKey
      ? snapshotEntry.data
      : null
  const loadError = !hasListApi
    ? '当前数据源未装配图片任务查询能力。'
    : session.authenticated && errorEntry.scopeKey === scopeKey
      ? errorEntry.message
      : null
  const loadErrorTitle =
    session.authenticated && errorEntry.scopeKey === scopeKey && errorEntry.title
      ? errorEntry.title
      : '图片任务列表读取失败'
  const isFetching =
    session.authenticated && hasListApi && fetchingScope === scopeKey

  const items = snapshot?.items ?? EMPTY_TASKS
  const isInitialLoading = !snapshot && isFetching
  const showSkeleton = useDelayedLoading(isInitialLoading, 150)
  const isInitialError = !snapshot && Boolean(loadError)
  const isRefreshError = Boolean(snapshot && loadError)
  const isEmpty = Boolean(snapshot && items.length === 0)

  // 本页计数（与服务端 total 及 asOf 明确区分）
  const pageCounts = React.useMemo(() => {
    let succeeded = 0
    let pending = 0
    let resultSaved = 0
    let failed = 0
    for (const item of items) {
      const st = item.status.trim().toLowerCase()
      if (st === 'succeeded') succeeded += 1
      else if (st === 'pending_verification') pending += 1
      else if (st === 'result_saved') resultSaved += 1
      else if (st === 'failed') failed += 1
    }
    return { succeeded, pending, resultSaved, failed }
  }, [items])

  const statPillItems = React.useMemo<StatPillItem[]>(
    () =>
      snapshot
        ? [
            {
              id: 'total',
              label: '总任务',
              value: snapshot.total,
              tone: 'primary',
            },
            {
              id: 'succeeded',
              label: '成功',
              value: pageCounts.succeeded,
              tone: 'ok',
              title: '当前页生成成功任务数',
            },
            {
              id: 'pending',
              label: '待核验',
              value: pageCounts.pending,
              tone: 'warn',
              title: '当前页待核验任务数',
            },
            {
              id: 'resultSaved',
              label: '待结算',
              value: pageCounts.resultSaved,
              tone: 'info',
              title: '当前页已保存待结算任务数',
            },
            {
              id: 'failed',
              label: '失败',
              value: pageCounts.failed,
              tone: 'err',
              title: '当前页明确失败任务数',
            },
          ]
        : [],
    [pageCounts, snapshot],
  )

  const updateUrlFilters = React.useCallback(
    (patch: {
      channel?: F4ChannelFilter
      status?: ImageTaskStatusFilter
      startDate?: string
      endDate?: string
      page?: number
      pageSize?: ImageTasksPageSize
    }) => {
      onUpdateUrlSearch(
        buildImageTasksUrlSearch({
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
    [channel, endDate, onUpdateUrlSearch, pageSize, startDate, status],
  )

  const handlePageSizeChange = (rawSize: number) => {
    const valid = parseImageTasksPageSize(rawSize)
    if (!valid) return
    writeImageTasksPageSizePreference(valid)
    updateUrlFilters({ page: 1, pageSize: valid })
  }

  // 精确任务号查询提交（非法立即行内报错且零请求）
  const handleApplyTaskId = (event?: React.FormEvent) => {
    event?.preventDefault()
    const validation = validateTaskIdDraft(taskIdDraft)
    if (!validation.valid) {
      setTaskIdError(validation.error)
      return
    }
    setTaskIdError('')
    const nextApplied = validation.isClear ? '' : validation.taskId
    setAppliedTaskId(nextApplied)
    if (urlPage > 1) {
      updateUrlFilters({ page: 1 })
    }
    listScrollRef.current?.scrollTo?.({ top: 0 })
  }

  const handleClearTaskId = () => {
    setTaskIdDraft('')
    setTaskIdError('')
    if (appliedTaskId) {
      setAppliedTaskId('')
      if (urlPage > 1) {
        updateUrlFilters({ page: 1 })
      }
    }
  }

  const hasActiveFilters =
    channel !== 'all' ||
    status !== 'all' ||
    Boolean(startDate) ||
    Boolean(endDate) ||
    Boolean(appliedTaskId)

  const handleResetAllFilters = () => {
    setTaskIdDraft('')
    setAppliedTaskId('')
    setTaskIdError('')
    onUpdateUrlSearch(
      buildImageTasksUrlSearch({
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

  const mobileSheetFilterCount =
    (channel !== 'all' ? 1 : 0) +
    (status !== 'all' ? 1 : 0) +
    (startDate || endDate ? 1 : 0)

  const refreshButton = (
    <RefreshButton
      label="刷新图片任务列表"
      onRefresh={() => fetchTasks(scopeKey)}
    />
  )

  const clearAllButton = hasActiveFilters && (
    <Tooltip>
      <TooltipTrigger asChild>
        <Button
          variant="ghost"
          size="icon-sm"
          aria-label="清除全部任务筛选"
          onClick={handleResetAllFilters}
          className="shrink-0 text-[var(--primary-text)] hover:bg-[var(--primary-soft)]"
        >
          <FunnelX className="size-4" aria-hidden="true" />
        </Button>
      </TooltipTrigger>
      <TooltipContent side="bottom">清除全部筛选</TooltipContent>
    </Tooltip>
  )

  const scopeInfoButton = (
    <Tooltip>
      <TooltipTrigger asChild>
        <button
          type="button"
          aria-label="查看图片任务口径说明"
          title="仅展示可见图片任务，不含孤立防重记录；按 UTC+8 创建日期过滤"
          className="inline-flex size-4 shrink-0 cursor-pointer items-center justify-center rounded-full text-[var(--subtle-foreground)] hover:text-[var(--foreground)]"
        >
          <Info className="size-3.5" aria-hidden="true" />
        </button>
      </TooltipTrigger>
      <TooltipContent
        side="bottom"
        className="max-w-xs text-[11.5px] leading-relaxed"
      >
        仅展示可见图片任务，不含孤立防重记录；按 UTC+8 创建日期（含首尾）过滤
      </TooltipContent>
    </Tooltip>
  )

  return (
    <div
      className={cn(
        'flex min-w-0 flex-col gap-2.5',
        !isMobile && 'h-full min-h-0 flex-1',
      )}
    >
      {/* DawmUI 双行工具栏：桌面 .dk-toolbar-box（无横线）；移动端紧凑双行 + 底部筛选 Sheet */}
      <section
        aria-label="图片任务筛选与查询工具栏"
        className="flex shrink-0 flex-col gap-2"
      >
        {isMobile ? (
          <>
            <div className="flex items-center gap-2">
              <form
                onSubmit={handleApplyTaskId}
                className="flex min-w-0 flex-1 items-center gap-1.5"
              >
                <div className="relative min-w-0 flex-1">
                  <Search
                    className="pointer-events-none absolute left-2.5 top-1/2 size-3.5 -translate-y-1/2 text-[var(--muted-foreground)]"
                    aria-hidden="true"
                  />
                  <Input
                    value={taskIdDraft}
                    aria-label="精确任务号查询"
                    aria-invalid={Boolean(taskIdError)}
                    placeholder="精确任务 ID（回车查询）"
                    className={cn(
                      'pl-8 pr-7 font-mono-tech text-[12px]',
                      taskIdError && 'border-[var(--status-abnormal)]',
                    )}
                    onChange={(e) => {
                      setTaskIdDraft(e.target.value)
                      if (taskIdError) setTaskIdError('')
                    }}
                  />
                  {(taskIdDraft.length > 0 || appliedTaskId.length > 0) && (
                    <button
                      type="button"
                      aria-label="清空精确任务号"
                      onClick={handleClearTaskId}
                      className="absolute right-1.5 top-1/2 inline-flex size-6 -translate-y-1/2 cursor-pointer items-center justify-center rounded-md text-[var(--muted-foreground)] hover:bg-[var(--elevated)]"
                    >
                      <X className="size-3.5" aria-hidden="true" />
                    </button>
                  )}
                </div>

                <Button
                  type="submit"
                  variant="secondary"
                  size="md"
                  className="shrink-0 px-2.5 text-[12.5px]"
                >
                  查询
                </Button>
              </form>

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

            {(appliedTaskId || taskIdError) && (
              <div className="flex flex-wrap items-center gap-2">
                {appliedTaskId && (
                  <Badge variant="primary" className="gap-1 font-mono-tech">
                    <span>精确筛选：{appliedTaskId}</span>
                    <button
                      type="button"
                      aria-label="取消精确任务号筛选"
                      onClick={handleClearTaskId}
                      className="inline-flex size-3.5 cursor-pointer items-center justify-center rounded-full hover:bg-[var(--hover)]"
                    >
                      <X className="size-3" aria-hidden="true" />
                    </button>
                  </Badge>
                )}
                {taskIdError && (
                  <p
                    role="alert"
                    className="text-[11.5px] font-medium text-[var(--status-abnormal)]"
                  >
                    {taskIdError}
                  </p>
                )}
              </div>
            )}

            <div className="flex items-center justify-between gap-2 rounded-xl border border-[var(--border)] bg-[var(--card)] px-3 py-2">
              <div
                role="status"
                aria-live="polite"
                data-testid="image-tasks-stats"
                className="console-scroll min-w-0 flex-1 overflow-x-auto whitespace-nowrap text-[11.5px] text-[var(--muted-foreground)] num-tabular"
              >
                {snapshot ? (
                  <span>
                    共{' '}
                    <strong className="text-[var(--foreground)]">
                      {snapshot.total}
                    </strong>{' '}
                    项 · 本页 成功{' '}
                    <strong className="text-[var(--status-normal)]">
                      {pageCounts.succeeded}
                    </strong>{' '}
                    / 待核验{' '}
                    <strong className="text-[var(--status-limited)]">
                      {pageCounts.pending}
                    </strong>{' '}
                    / 待结算{' '}
                    <strong className="text-[var(--status-info)]">
                      {pageCounts.resultSaved}
                    </strong>{' '}
                    / 失败{' '}
                    <strong className="text-[var(--status-abnormal)]">
                      {pageCounts.failed}
                    </strong>{' '}
                    · 快照 {formatTaskTimestampUtc8(snapshot.asOf)}
                  </span>
                ) : (
                  <span>{isInitialError ? '统计暂不可用' : '加载统计中…'}</span>
                )}
              </div>
              {scopeInfoButton}
            </div>
          </>
        ) : (
          <div className="dk-toolbar-box space-y-2 rounded-xl border border-[var(--border)] bg-[var(--card)] px-3 py-2.5 shadow-[var(--shadow-sm)] [@media(max-height:480px)]:space-y-1 [@media(max-height:480px)]:py-1">
            {/* Row 1：纯筛选行（日期范围 → 精确任务 ID 表单 → 渠道 / 状态 → 按需 FunnelX） */}
            <div className="flex flex-wrap items-center gap-2">
              <CalendarDateRangePicker
                startDate={startDate}
                endDate={endDate}
                onChange={({ startDate: s, endDate: e }) =>
                  updateUrlFilters({ startDate: s, endDate: e, page: 1 })
                }
                ariaLabel="任务创建日期范围"
                className="max-w-[200px] shrink-0"
              />

              <form
                onSubmit={handleApplyTaskId}
                className="flex items-center gap-1.5"
              >
                <div className="relative w-[216px] min-w-0 transition-[width] duration-200 ease-out focus-within:w-[264px]">
                  <Search
                    className="pointer-events-none absolute left-2.5 top-1/2 size-3.5 -translate-y-1/2 text-[var(--muted-foreground)]"
                    aria-hidden="true"
                  />
                  <Input
                    value={taskIdDraft}
                    aria-label="精确任务号查询"
                    aria-invalid={Boolean(taskIdError)}
                    placeholder="精确任务 ID（回车查询）"
                    className={cn(
                      'h-8 pl-8 pr-7 font-mono-tech text-[12px]',
                      taskIdError && 'border-[var(--status-abnormal)]',
                    )}
                    onChange={(e) => {
                      setTaskIdDraft(e.target.value)
                      if (taskIdError) setTaskIdError('')
                    }}
                  />
                  {(taskIdDraft.length > 0 || appliedTaskId.length > 0) && (
                    <button
                      type="button"
                      aria-label="清空精确任务号"
                      onClick={handleClearTaskId}
                      className="absolute right-1 top-1/2 inline-flex size-6 -translate-y-1/2 cursor-pointer items-center justify-center rounded-md text-[var(--muted-foreground)] hover:bg-[var(--hover)]"
                    >
                      <X className="size-3.5" aria-hidden="true" />
                    </button>
                  )}
                </div>

                <Button
                  type="submit"
                  variant="secondary"
                  size="sm"
                  className="h-8 shrink-0 px-2.5 text-[12px]"
                >
                  查询
                </Button>
              </form>

              <Select
                value={channel}
                onValueChange={(v) =>
                  updateUrlFilters({ channel: v as F4ChannelFilter, page: 1 })
                }
              >
                <SelectTrigger
                  aria-label="筛选任务渠道"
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
                  updateUrlFilters({
                    status: v as ImageTaskStatusFilter,
                    page: 1,
                  })
                }
              >
                <SelectTrigger
                  aria-label="筛选任务状态"
                  className="h-8 w-[122px] shrink-0 px-2 text-[12.5px]"
                >
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="all">全部状态</SelectItem>
                  <SelectItem value="submitting">提交中</SelectItem>
                  <SelectItem value="pending_verification">
                    结果待核验
                  </SelectItem>
                  <SelectItem value="result_saved">已保存待结算</SelectItem>
                  <SelectItem value="succeeded">生成成功</SelectItem>
                  <SelectItem value="failed">明确失败</SelectItem>
                </SelectContent>
              </Select>

              <div className="size-8 shrink-0">{clearAllButton}</div>
            </div>

            {(appliedTaskId || taskIdError) && (
              <div className="flex flex-wrap items-center gap-2">
                {appliedTaskId && (
                  <Badge variant="primary" className="gap-1 font-mono-tech">
                    <span>精确筛选：{appliedTaskId}</span>
                    <button
                      type="button"
                      aria-label="取消精确任务号筛选"
                      onClick={handleClearTaskId}
                      className="inline-flex size-3.5 cursor-pointer items-center justify-center rounded-full hover:bg-[var(--hover)]"
                    >
                      <X className="size-3" aria-hidden="true" />
                    </button>
                  </Badge>
                )}
                {taskIdError && (
                  <p
                    role="alert"
                    className="text-[11.5px] font-medium text-[var(--status-abnormal)]"
                  >
                    {taskIdError}
                  </p>
                )}
              </div>
            )}

            {/* Row 2：无横线，左独立 28px 彩色竖条统计胶囊 + 快照时间 + Info 提示，右维护簇（刷新 → 视图列显隐） */}
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div
                role="status"
                aria-live="polite"
                data-testid="image-tasks-stats"
                className="flex min-w-0 flex-wrap items-center gap-2"
              >
                {snapshot ? (
                  <>
                    <StatPills
                      items={statPillItems}
                      ariaLabel="图片任务统计（总任务与本页状态计数）"
                    />
                    <span className="inline-flex h-7 shrink-0 items-center rounded-full border border-[var(--border)] bg-[var(--elevated)]/70 px-2.5 text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                      快照 {formatTaskTimestampUtc8(snapshot.asOf)}
                    </span>
                  </>
                ) : (
                  <span className="inline-flex h-7 items-center rounded-full border border-[var(--border)] bg-[var(--card)] px-3 text-[12px] text-[var(--muted-foreground)]">
                    {isInitialError ? '统计暂不可用' : '加载统计中…'}
                  </span>
                )}
                {scopeInfoButton}
              </div>

              <div className="dk-toolbar-maint flex shrink-0 items-center gap-1.5">
                {refreshButton}
                <TableColumnMenu
                  columns={IMAGE_TASKS_COLUMNS}
                  visible={columnVis.visible}
                  defaultVisible={DEFAULT_IMAGE_TASKS_COLUMNS}
                  onToggle={columnVis.setColumnVisible}
                  onReset={columnVis.reset}
                />
              </div>
            </div>
          </div>
        )}
      </section>

      {/* 同条件刷新失败保留旧页告警 */}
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
            <div className="min-w-0">
              <p className="font-medium text-[var(--foreground)]">
                刷新图片任务失败，当前保留上次快照列表
              </p>
              <p className="text-[var(--muted-foreground)]">{loadError}</p>
            </div>
          </div>
          <Button
            variant="outline"
            size="sm"
            onClick={() => void fetchTasks(scopeKey)}
          >
            重试
          </Button>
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
          aria-label="图片任务列表"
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
                  {loadErrorTitle}
                </h2>
                <p className="max-w-md text-[12px] text-[var(--muted-foreground)]">
                  {loadError}
                </p>
              </div>
              <Button
                variant="primary"
                size="sm"
                onClick={() => void fetchTasks(scopeKey)}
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
                {hasActiveFilters ? '没有符合条件的图片任务' : '暂无可见图片任务'}
              </p>
              <p className="text-[12px] text-[var(--muted-foreground)]">
                {hasActiveFilters
                  ? '请核对任务号大小写或放宽筛选条件后重试'
                  : '仅展示可见图片任务，不含孤立防重记录'}
              </p>
            </div>
          ) : isMobile ? (
            <div className="space-y-2.5">
              {isInitialLoading
                ? showSkeleton &&
                  Array.from({ length: 4 }, (_, idx) => (
                    <div
                      key={`task-card-skel-${idx}`}
                      className="console-skeleton h-32 rounded-xl"
                    />
                  ))
                : items.map((task) => {
                    const genMeta = generationStateMeta(
                      task.generationState || task.status,
                    )
                    const settleMeta = settlementStateMeta(task.settlementState)
                    const recMeta = recoveryStateMeta(task.recoveryState)
                    const storageMeta = storageSummaryMeta(task.storageSummary)
                    return (
                      <article
                        key={task.taskId}
                        data-task-row={task.taskId}
                        className="rounded-xl border border-[var(--border)] bg-[var(--card)] p-3 shadow-[var(--shadow-sm)]"
                      >
                        <div className="flex items-start justify-between gap-2">
                          <div className="min-w-0 space-y-1">
                            <div className="font-mono-tech break-all text-[12.5px] font-semibold text-[var(--foreground)]">
                              {task.taskId}
                            </div>
                            <div className="flex flex-wrap items-center gap-1">
                              <Badge variant="primary">
                                {formatTaskChannelLabel(task.channelId)}
                              </Badge>
                              {task.lineId && (
                                <Badge variant="neutral">{task.lineId}</Badge>
                              )}
                              <Badge variant="info">
                                {formatTaskOperationLabel(task.operation)}
                              </Badge>
                              <Badge variant="neutral">
                                {task.model || '—'}
                              </Badge>
                            </div>
                          </div>
                          <span className="shrink-0 text-[11px] text-[var(--muted-foreground)] num-tabular">
                            {formatTaskElapsed(task.elapsedMs)}
                          </span>
                        </div>

                        <div className="mt-2.5 grid grid-cols-2 gap-1.5 text-[11.5px]">
                          <div className="flex items-center gap-1">
                            <span className="text-[var(--muted-foreground)]">
                              生成：
                            </span>
                            <Badge variant={genMeta.variant}>
                              {genMeta.label}
                            </Badge>
                          </div>
                          <div className="flex items-center gap-1">
                            <span className="text-[var(--muted-foreground)]">
                              计量：
                            </span>
                            <Badge variant={settleMeta.variant}>
                              {settleMeta.label}
                            </Badge>
                          </div>
                          <div className="flex items-center gap-1">
                            <span className="text-[var(--muted-foreground)]">
                              恢复：
                            </span>
                            <Badge variant={recMeta.variant}>
                              {recMeta.label}
                            </Badge>
                          </div>
                          <div className="flex items-center gap-1">
                            <span className="text-[var(--muted-foreground)]">
                              存储：
                            </span>
                            <Badge variant={storageMeta.variant}>
                              {storageMeta.label}
                            </Badge>
                          </div>
                        </div>

                        <div className="mt-2.5 flex items-center justify-between gap-2 border-t border-[var(--border)]/70 pt-2 text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                          <span>
                            {formatTaskTimestampUtc8(task.createdAt)} · 成功{' '}
                            {task.succeededCount}/{task.requestedCount}
                          </span>
                          <Button
                            variant="outline"
                            size="sm"
                            data-task-detail-trigger={task.taskId}
                            onClick={() => onOpenTaskDetail(task.taskId)}
                          >
                            <Eye className="size-3.5" aria-hidden="true" />
                            <span>详情</span>
                          </Button>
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
                    className="sticky top-0 z-10 h-9 border-b border-[var(--border)] bg-[var(--elevated)] px-3 text-[12px] font-medium whitespace-nowrap text-[var(--muted-foreground)]"
                  >
                    任务 ID / 渠道与模型
                  </th>
                  <th
                    scope="col"
                    className="sticky top-0 z-10 h-9 border-b border-[var(--border)] bg-[var(--elevated)] px-2.5 text-[12px] font-medium whitespace-nowrap text-[var(--muted-foreground)]"
                  >
                    生成状态
                  </th>
                  {showSettlement && (
                    <th
                      scope="col"
                      className="sticky top-0 z-10 h-9 border-b border-[var(--border)] bg-[var(--elevated)] px-2.5 text-[12px] font-medium whitespace-nowrap text-[var(--muted-foreground)]"
                    >
                      计量状态
                    </th>
                  )}
                  {showRecovery && (
                    <th
                      scope="col"
                      className="sticky top-0 z-10 h-9 border-b border-[var(--border)] bg-[var(--elevated)] px-2.5 text-[12px] font-medium whitespace-nowrap text-[var(--muted-foreground)]"
                    >
                      恢复状态
                    </th>
                  )}
                  {showStorage && (
                    <th
                      scope="col"
                      className="sticky top-0 z-10 h-9 border-b border-[var(--border)] bg-[var(--elevated)] px-2.5 text-[12px] font-medium whitespace-nowrap text-[var(--muted-foreground)]"
                    >
                      逐图存储摘要
                    </th>
                  )}
                  {showCreatedAt && (
                    <th
                      scope="col"
                      className="sticky top-0 z-10 h-9 border-b border-[var(--border)] bg-[var(--elevated)] px-2.5 text-[12px] font-medium whitespace-nowrap text-[var(--muted-foreground)]"
                    >
                      创建时间 / 耗时
                    </th>
                  )}
                  <th
                    scope="col"
                    className="sticky top-0 right-0 z-20 h-9 w-[92px] border-b border-l border-[var(--border)] bg-[var(--elevated)] px-2.5 text-center text-[12px] font-medium whitespace-nowrap text-[var(--muted-foreground)] [border-left-style:dashed]"
                  >
                    操作
                  </th>
                </tr>
              </thead>

              <tbody>
                {isInitialLoading
                  ? showSkeleton &&
                    Array.from({ length: 6 }, (_, idx) => (
                      <tr key={`task-skel-${idx}`} aria-hidden="true">
                        {Array.from(
                          { length: visibleColumnCount },
                          (__, colIdx) => (
                            <td
                              key={`tc-${colIdx}`}
                              className="h-14 border-b border-[var(--border)] px-3"
                            >
                              <div className="console-skeleton h-4 w-3/4 rounded" />
                            </td>
                          ),
                        )}
                      </tr>
                    ))
                  : items.map((task) => {
                      const genMeta = generationStateMeta(
                        task.generationState || task.status,
                      )
                      const settleMeta = settlementStateMeta(
                        task.settlementState,
                      )
                      const recMeta = recoveryStateMeta(task.recoveryState)
                      const storageMeta = storageSummaryMeta(
                        task.storageSummary,
                      )
                      const recoveryReason = formatRecoveryReason(
                        task.recoveryReasonCode,
                      )

                      return (
                        <tr
                          key={task.taskId}
                          data-task-row={task.taskId}
                          className="group/row transition-colors hover:bg-[var(--hover)] [&:not(:last-child)>td]:border-b"
                        >
                          <td className="max-w-[280px] border-[var(--border)] px-3 py-2.5 align-middle">
                            <div className="space-y-1">
                              <div
                                className="truncate font-mono-tech text-[12.5px] font-medium text-[var(--foreground)]"
                                title={task.taskId}
                              >
                                {task.taskId}
                              </div>
                              <div className="flex flex-wrap items-center gap-1 text-[11px] text-[var(--muted-foreground)]">
                                <Badge variant="primary">
                                  {formatTaskChannelLabel(task.channelId)}
                                </Badge>
                                {task.lineId && (
                                  <Badge variant="neutral">{task.lineId}</Badge>
                                )}
                                <span>
                                  {formatTaskOperationLabel(task.operation)}
                                </span>
                                <span>·</span>
                                <span className="font-mono-tech">
                                  {task.model || '—'}
                                </span>
                                {task.callerKind && (
                                  <>
                                    <span>·</span>
                                    <span>
                                      {formatTaskCallerKindLabel(
                                        task.callerKind,
                                      )}
                                      {task.callerLabel
                                        ? ` (${task.callerLabel})`
                                        : ''}
                                    </span>
                                  </>
                                )}
                              </div>
                            </div>
                          </td>

                          <td className="border-[var(--border)] px-2.5 py-2.5 align-middle whitespace-nowrap">
                            <div className="space-y-0.5">
                              <Badge variant={genMeta.variant}>
                                {genMeta.label}
                              </Badge>
                              <div className="text-[11px] text-[var(--muted-foreground)] num-tabular">
                                成功 {task.succeededCount} /{' '}
                                {task.requestedCount}
                              </div>
                            </div>
                          </td>

                          {showSettlement && (
                            <td className="border-[var(--border)] px-2.5 py-2.5 align-middle whitespace-nowrap">
                              <Badge
                                variant={settleMeta.variant}
                                title={settleMeta.description}
                              >
                                {settleMeta.label}
                              </Badge>
                            </td>
                          )}

                          {showRecovery && (
                            <td className="max-w-[180px] border-[var(--border)] px-2.5 py-2.5 align-middle">
                              <div className="space-y-0.5">
                                <Badge variant={recMeta.variant}>
                                  {recMeta.label}
                                </Badge>
                                {recoveryReason && (
                                  <div
                                    className="truncate text-[11px] text-[var(--muted-foreground)]"
                                    title={recoveryReason}
                                  >
                                    {recoveryReason}
                                  </div>
                                )}
                              </div>
                            </td>
                          )}

                          {showStorage && (
                            <td className="border-[var(--border)] px-2.5 py-2.5 align-middle whitespace-nowrap">
                              <Badge variant={storageMeta.variant}>
                                {storageMeta.label}
                              </Badge>
                            </td>
                          )}

                          {showCreatedAt && (
                            <td className="border-[var(--border)] px-2.5 py-2.5 align-middle whitespace-nowrap">
                              <div className="space-y-0.5 text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                                <div className="font-mono-tech">
                                  {formatTaskTimestampUtc8(task.createdAt)}
                                </div>
                                <div>
                                  耗时 {formatTaskElapsed(task.elapsedMs)}
                                </div>
                              </div>
                            </td>
                          )}

                          <td className="sticky right-0 z-[2] border-l border-[var(--border)] bg-[var(--card)] px-2 py-2 text-center align-middle transition-colors [border-left-style:dashed] group-hover/row:bg-[var(--elevated)]">
                            <Button
                              variant="ghost"
                              size="sm"
                              data-task-detail-trigger={task.taskId}
                              aria-label={`查看任务详情 ${task.taskId}`}
                              onClick={() => onOpenTaskDetail(task.taskId)}
                              className="h-7 px-2 text-[12px] hover:text-[var(--primary-text)]"
                            >
                              <Eye className="size-3.5" aria-hidden="true" />
                              <span>详情</span>
                            </Button>
                          </td>
                        </tr>
                      )
                    })}
              </tbody>
            </table>
          )}
        </div>
      </div>

      {/* 固定底部分页条（唯一分页，图片任务页长 20/50/100） */}
      <DataTablePagination
        page={urlPage}
        pageSize={pageSize}
        total={snapshot?.total ?? 0}
        itemCount={items.length}
        pageSizes={ALLOWED_IMAGE_TASKS_PAGE_SIZES}
        disabled={!snapshot}
        ariaLabel="图片任务列表分页"
        navAriaLabel="图片任务分页导航"
        onPageChange={(nextPage) => updateUrlFilters({ page: nextPage })}
        onPageSizeChange={handlePageSizeChange}
      />

      {/* 移动端底部筛选 Sheet（创建日期 + 渠道 + 状态） */}
      <Dialog
        open={mobileFilterOpen && isMobile}
        onOpenChange={setMobileFilterOpen}
      >
        <DialogContent side="bottom" className="p-0">
          <div className="border-b border-[var(--border)] px-5 py-4 pr-12">
            <DialogTitle>筛选图片任务</DialogTitle>
            <DialogDescription className="mt-1">
              仅展示可见图片任务，不含孤立防重记录；按 UTC+8 创建日期过滤。
            </DialogDescription>
          </div>

          <div className="console-scroll flex-1 space-y-4 overflow-y-auto px-5 py-4">
            <div className="space-y-1.5">
              <span className="block text-[12px] font-medium text-[var(--muted-foreground)]">
                创建日期范围（UTC+8）
              </span>
              <CalendarDateRangePicker
                startDate={startDate}
                endDate={endDate}
                onChange={({ startDate: s, endDate: e }) =>
                  updateUrlFilters({ startDate: s, endDate: e, page: 1 })
                }
                ariaLabel="移动端任务创建日期范围"
                className="w-full justify-between"
              />
            </div>

            <div className="grid grid-cols-2 gap-2.5">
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
                  <SelectTrigger
                    aria-label="移动端筛选任务渠道"
                    className="w-full"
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
              </div>

              <div className="space-y-1.5">
                <span className="block text-[12px] font-medium text-[var(--muted-foreground)]">
                  状态
                </span>
                <Select
                  value={status}
                  onValueChange={(v) =>
                    updateUrlFilters({
                      status: v as ImageTaskStatusFilter,
                      page: 1,
                    })
                  }
                >
                  <SelectTrigger
                    aria-label="移动端筛选任务状态"
                    className="w-full"
                  >
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="all">全部状态</SelectItem>
                    <SelectItem value="submitting">提交中</SelectItem>
                    <SelectItem value="pending_verification">
                      结果待核验
                    </SelectItem>
                    <SelectItem value="result_saved">已保存待结算</SelectItem>
                    <SelectItem value="succeeded">生成成功</SelectItem>
                    <SelectItem value="failed">明确失败</SelectItem>
                  </SelectContent>
                </Select>
              </div>
            </div>
          </div>

          <div className="flex items-center justify-between gap-2 border-t border-[var(--border)] px-5 py-3.5">
            <Button
              variant="ghost"
              size="sm"
              onClick={handleResetAllFilters}
            >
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
    </div>
  )
}
