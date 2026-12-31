import * as React from 'react'
import {
  AlertTriangle,
  Eye,
  SlidersHorizontal,
  X,
} from 'lucide-react'
import { isAbortError } from '@/api/http'
import { CalendarDateRangePicker } from '@/components/console/CalendarDateRangePicker'
import { ClearFiltersButton } from '@/components/console/ClearFiltersButton'
import { MicroCopyButton } from '@/components/console/CollapsibleErrorBar'
import { DataTablePagination } from '@/components/console/DataTablePagination'
import { EmptyState } from '@/components/console/EmptyState'
import { ExpandableSearchInput } from '@/components/console/ExpandableSearchInput'
import { RefreshIconButton } from '@/components/console/RefreshIconButton'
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
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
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
  onOpenTaskDetail: (
    taskId: string,
    orderedTaskIds?: readonly string[],
  ) => void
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

/** 提取 UTC+8 快照时间的精简 `HH:mm:ss` 展示（去掉 `YYYY-MM-DD ` 日期前缀） */
function formatSnapshotTimeUtc8(value: number | string | null | undefined): string {
  const full = formatTaskTimestampUtc8(value, { includeSeconds: true })
  const parts = full.split(' ')
  return parts.length >= 2 ? parts[parts.length - 1]! : full
}

/**
 * 图片任务台账面板（`/logs/tasks`）：
 * - URL 白名单同步 `channel/status/start_date/end_date/page/page_size`（20/50/100，默认 20）；
 * - 精确任务号查询驻留内存草稿（绝不进入 URL），经 `validateTaskIdDraft` 校验，非法立即行内报错且零请求；
 * - 仅展示服务端真实全集总任务数 `total` 与精简快照时间 `asOf`（不混排本页计数）；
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
  const taskIdInputRef = React.useRef<HTMLInputElement | null>(null)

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
  const orderedTaskIds = React.useMemo(
    () => items.map((item) => item.taskId),
    [items],
  )
  const isInitialLoading = !snapshot && isFetching
  const showSkeleton = useDelayedLoading(isInitialLoading, 150)
  const isInitialError = !snapshot && Boolean(loadError)
  const isRefreshError = Boolean(snapshot && loadError)
  const isEmpty = Boolean(snapshot && items.length === 0)

  // 仅保留服务端真实全集统计（总任务数），不渲染仅统计本页的误导性胶囊
  const statPillItems = React.useMemo<StatPillItem[]>(
    () => [
      {
        id: 'total',
        label: '总任务',
        value: snapshot?.total,
        tone: 'primary',
      },
    ],
    [snapshot?.total],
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
    <RefreshIconButton
      compact={!isMobile}
      fetching={isFetching}
      stale={isRefreshError}
      label="刷新图片任务列表"
      onRefresh={() => fetchTasks(scopeKey)}
    />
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
              <ExpandableSearchInput
                asForm
                value={taskIdDraft}
                onChange={(val) => {
                  setTaskIdDraft(val)
                  if (taskIdError) setTaskIdError('')
                }}
                onClear={handleClearTaskId}
                onSubmit={() => handleApplyTaskId()}
                inputRef={taskIdInputRef}
                ariaLabel="精确任务号查询"
                placeholder="精确任务 ID（回车查询）"
                clearLabel="清空精确任务号"
                className={cn(
                  taskIdError &&
                    '[&_input]:border-[var(--status-abnormal)]',
                )}
              />

              <Button
                variant={mobileSheetFilterCount > 0 ? 'subtle' : 'secondary'}
                size="sm"
                onClick={() => setMobileFilterOpen(true)}
                aria-label={
                  mobileSheetFilterCount > 0
                    ? `筛选（已选 ${mobileSheetFilterCount} 项）`
                    : '筛选'
                }
                className="h-8 shrink-0 px-2.5"
              >
                <SlidersHorizontal
                  className="size-3.5"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
                <span>筛选</span>
                {mobileSheetFilterCount > 0 && (
                  <span className="inline-flex h-4 min-w-4 items-center justify-center rounded-full bg-[var(--primary)] px-1 text-[11px] font-semibold text-[var(--primary-foreground)] num-tabular">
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
                      <X className="size-3" strokeWidth={1.75} aria-hidden="true" />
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
                className="min-w-0 flex-1 overflow-x-auto"
              >
                {isInitialError ? (
                  <span className="text-[11.5px] text-[var(--muted-foreground)]">
                    统计暂不可用
                  </span>
                ) : (
                  <StatPills
                    items={statPillItems}
                    loading={isInitialLoading}
                    ariaLabel="图片任务统计"
                  />
                )}
              </div>
              {snapshot && (
                <span
                  data-testid="image-tasks-snapshot-time"
                  className="shrink-0 text-[11.5px] text-[var(--subtle-foreground)] num-tabular"
                >
                  快照 {formatSnapshotTimeUtc8(snapshot.asOf)}
                </span>
              )}
            </div>
          </>
        ) : (
          <div className="dk-toolbar-box space-y-2 rounded-xl border border-[var(--border)] bg-[var(--card)] px-3 py-2.5 shadow-[var(--shadow-sm)] [@media(max-height:480px)]:space-y-1 [@media(max-height:480px)]:py-1">
            {/* Row 1：纯筛选行（日期范围 → 果冻弹性精确任务 ID 回车即查 → 渠道 / 状态 → 按需 FunnelX） */}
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

              <ExpandableSearchInput
                asForm
                value={taskIdDraft}
                onChange={(val) => {
                  setTaskIdDraft(val)
                  if (taskIdError) setTaskIdError('')
                }}
                onClear={handleClearTaskId}
                onSubmit={() => handleApplyTaskId()}
                inputRef={taskIdInputRef}
                ariaLabel="精确任务号查询"
                placeholder="精确任务 ID（回车查询）"
                clearLabel="清空精确任务号"
                className={cn(
                  '[&_input]:font-mono-tech [&_input]:text-[12px] [&_input]:placeholder:font-sans',
                  taskIdError &&
                    '[&_input]:border-[var(--status-abnormal)]',
                )}
              />

              <Select
                value={channel}
                onValueChange={(v) =>
                  updateUrlFilters({ channel: v as F4ChannelFilter, page: 1 })
                }
              >
                <SelectTrigger
                  size="sm"
                  filtered={channel !== 'all'}
                  aria-label="筛选任务渠道"
                  className="w-[108px] shrink-0 px-2 text-[12.5px]"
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
                  size="sm"
                  filtered={status !== 'all'}
                  aria-label="筛选任务状态"
                  className="w-[126px] shrink-0 px-2 text-[12.5px]"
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

              <ClearFiltersButton
                visible={hasActiveFilters}
                onClear={handleResetAllFilters}
                label="清除全部任务筛选"
                focusAfterClearRef={taskIdInputRef}
              />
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
                      <X className="size-3" strokeWidth={1.75} aria-hidden="true" />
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

            {/* Row 2：无横线，左仅保留服务端真实全集统计，右淡灰快照时间（HH:mm:ss）→ 刷新 → 视图 */}
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div
                role="status"
                aria-live="polite"
                data-testid="image-tasks-stats"
                className="flex min-w-0 flex-wrap items-center gap-2"
              >
                {isInitialError ? (
                  <span className="text-[12px] text-[var(--muted-foreground)]">
                    统计暂不可用
                  </span>
                ) : (
                  <StatPills
                    items={statPillItems}
                    loading={isInitialLoading}
                    ariaLabel="图片任务统计"
                  />
                )}
              </div>

              <div className="dk-toolbar-maint flex shrink-0 items-center gap-1.5">
                {snapshot && (
                  <span
                    data-testid="image-tasks-snapshot-time"
                    className="mr-1 text-[11.5px] text-[var(--subtle-foreground)] num-tabular"
                  >
                    快照 {formatSnapshotTimeUtc8(snapshot.asOf)}
                  </span>
                )}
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
          ) : isMobile ? (
            isEmpty ? (
              <EmptyState
                variant="fill"
                tone="neutral"
                title={
                  hasActiveFilters ? '没有符合条件的图片任务' : '暂无图片生成任务'
                }
                description={
                  hasActiveFilters
                    ? '请核对任务号大小写或调整筛选条件后重试'
                    : '发起图片生成或编辑请求后，任务状态与结算记录将显示在此处'
                }
              />
            ) : (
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
                      const settleMeta = settlementStateMeta(
                        task.settlementState,
                      )
                      const recMeta = recoveryStateMeta(task.recoveryState)
                      const storageMeta = storageSummaryMeta(
                        task.storageSummary,
                      )
                      const isRecoveryActive =
                        task.recoveryState.trim().toLowerCase() !== '' &&
                        task.recoveryState.trim().toLowerCase() !== 'none'
                      const isSettlementHighlight =
                        task.settlementState === 'pending_settlement' ||
                        task.settlementState === 'conflict'

                      return (
                        <article
                          key={task.taskId}
                          data-task-row={task.taskId}
                          className="dk-mob-dl-card shadow-[var(--shadow-sm)]"
                        >
                          <div className="flex items-start justify-between gap-2">
                            <div className="min-w-0 space-y-1">
                              <div className="font-mono-tech break-all text-[12.5px] font-semibold text-[var(--foreground)]">
                                {task.taskId}
                              </div>
                              <p className="text-[11.5px] text-[var(--muted-foreground)]">
                                {[
                                  formatTaskChannelLabel(task.channelId),
                                  task.lineId,
                                  formatTaskOperationLabel(task.operation),
                                  task.model || '—',
                                ]
                                  .filter(Boolean)
                                  .join(' · ')}
                              </p>
                            </div>
                            <Badge variant={genMeta.variant}>
                              {genMeta.label}
                            </Badge>
                          </div>

                          <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-[11.5px] text-[var(--muted-foreground)]">
                            <span>
                              计量：
                              {isSettlementHighlight ? (
                                <Badge variant={settleMeta.variant}>
                                  {settleMeta.label}
                                </Badge>
                              ) : (
                                <span className="text-[var(--foreground)]">
                                  {settleMeta.label}
                                </span>
                              )}
                            </span>
                            {isRecoveryActive && (
                              <span>
                                恢复：
                                <Badge variant={recMeta.variant}>
                                  {recMeta.label}
                                </Badge>
                              </span>
                            )}
                            <span>
                              存储：
                              {storageMeta.variant === 'abnormal' ||
                              storageMeta.variant === 'limited' ? (
                                <Badge variant={storageMeta.variant}>
                                  {storageMeta.label}
                                </Badge>
                              ) : (
                                <span className="text-[var(--foreground)]">
                                  {storageMeta.label}
                                </span>
                              )}
                            </span>
                          </div>

                          <div className="flex items-center justify-between gap-2 border-t border-[var(--border)]/70 pt-2 text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                            <span>
                              {formatTaskTimestampUtc8(task.createdAt)} · 成功{' '}
                              {task.succeededCount}/{task.requestedCount} ·{' '}
                              {formatTaskElapsed(task.elapsedMs)}
                            </span>
                            <Button
                              variant="outline"
                              size="sm"
                              data-task-detail-trigger={task.taskId}
                              onClick={() =>
                                onOpenTaskDetail(task.taskId, orderedTaskIds)
                              }
                            >
                              <Eye
                                className="size-3.5"
                                strokeWidth={1.75}
                                aria-hidden="true"
                              />
                              <span>详情</span>
                            </Button>
                          </div>
                        </article>
                      )
                    })}
              </div>
            )
          ) : (
            <>
              <table className="w-full shrink-0 border-separate border-spacing-0 text-left text-[13px]">
                <thead className="sticky top-0 z-10 bg-[var(--card)] shadow-[inset_0_-1px_0_var(--border)]">
                  <tr>
                    <th
                      scope="col"
                      className="h-9 bg-[var(--card)] px-3 align-middle text-[12px] font-medium whitespace-nowrap text-[var(--muted-foreground)] shadow-[inset_0_-1px_0_var(--border)]"
                    >
                      任务 ID / 渠道与模型
                    </th>
                    <th
                      scope="col"
                      className="h-9 bg-[var(--card)] px-2.5 align-middle text-[12px] font-medium whitespace-nowrap text-[var(--muted-foreground)] shadow-[inset_0_-1px_0_var(--border)]"
                    >
                      生成状态
                    </th>
                    {showSettlement && (
                      <th
                        scope="col"
                        className="h-9 bg-[var(--card)] px-2.5 align-middle text-[12px] font-medium whitespace-nowrap text-[var(--muted-foreground)] shadow-[inset_0_-1px_0_var(--border)]"
                      >
                        计量状态
                      </th>
                    )}
                    {showRecovery && (
                      <th
                        scope="col"
                        className="h-9 bg-[var(--card)] px-2.5 align-middle text-[12px] font-medium whitespace-nowrap text-[var(--muted-foreground)] shadow-[inset_0_-1px_0_var(--border)]"
                      >
                        恢复状态
                      </th>
                    )}
                    {showStorage && (
                      <th
                        scope="col"
                        className="h-9 bg-[var(--card)] px-2.5 align-middle text-[12px] font-medium whitespace-nowrap text-[var(--muted-foreground)] shadow-[inset_0_-1px_0_var(--border)]"
                      >
                        逐图存储摘要
                      </th>
                    )}
                    {showCreatedAt && (
                      <th
                        scope="col"
                        className="h-9 bg-[var(--card)] px-2.5 align-middle text-[12px] font-medium whitespace-nowrap text-[var(--muted-foreground)] shadow-[inset_0_-1px_0_var(--border)]"
                      >
                        创建时间 / 耗时
                      </th>
                    )}
                    <th
                      scope="col"
                      className="dk-col-pin h-9 w-[88px] bg-[var(--card)] px-2.5 text-center align-middle text-[12px] font-medium whitespace-nowrap text-[var(--muted-foreground)] shadow-[inset_0_-1px_0_var(--border)] [thead_&]:bg-[var(--card)]"
                    >
                      操作
                    </th>
                  </tr>
                </thead>

                <tbody>
                  {isInitialLoading
                    ? showSkeleton &&
                      Array.from({ length: 6 }, (_, idx) => (
                        <tr
                          key={`task-skel-${idx}`}
                          data-skeleton="true"
                          aria-hidden="true"
                          className="dk-sticky-row h-9 [&:not(:last-child)>td]:border-b [&:not(:last-child)>td]:border-[var(--border)]"
                        >
                          {Array.from(
                            { length: visibleColumnCount },
                            (__, colIdx) => (
                              <td
                                key={`tc-${colIdx}`}
                                className={cn(
                                  'h-9 px-3 align-middle',
                                  colIdx === visibleColumnCount - 1 &&
                                    'dk-col-pin',
                                )}
                              >
                                <div className="console-skeleton h-3.5 w-3/4 rounded" />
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
                        const normalizedRecovery = task.recoveryState
                          .trim()
                          .toLowerCase()
                        const showRecoveryBadge =
                          normalizedRecovery !== '' &&
                          normalizedRecovery !== 'none'
                        const showSettlementBadge =
                          task.settlementState === 'pending_settlement' ||
                          task.settlementState === 'conflict'
                        const showStorageBadge =
                          storageMeta.variant === 'abnormal' ||
                          storageMeta.variant === 'limited'

                        return (
                          <tr
                            key={task.taskId}
                            data-task-row={task.taskId}
                            className="dk-sticky-row h-9 transition-colors [&:not(:last-child)>td]:border-b [&:not(:last-child)>td]:border-[var(--border)]"
                          >
                            <td className="max-w-[300px] px-3 py-2 align-middle">
                              <div className="space-y-0.5">
                                <div className="dk-copyable">
                                  <span
                                    className="truncate font-mono-tech text-[12.5px] font-medium text-[var(--foreground)]"
                                    title={task.taskId}
                                  >
                                    {task.taskId}
                                  </span>
                                  <MicroCopyButton
                                    value={task.taskId}
                                    label={`复制任务 ID ${task.taskId}`}
                                    copiedText="已复制任务 ID"
                                  />
                                </div>
                                <div className="flex flex-wrap items-center gap-x-1.5 gap-y-0.5 text-[11.5px] text-[var(--muted-foreground)]">
                                  <span className="font-medium text-[var(--foreground)]/85">
                                    {formatTaskChannelLabel(task.channelId)}
                                    {task.lineId ? ` / ${task.lineId}` : ''}
                                  </span>
                                  <span aria-hidden="true">·</span>
                                  <span>
                                    {formatTaskOperationLabel(task.operation)}
                                  </span>
                                  <span aria-hidden="true">·</span>
                                  <span className="font-mono-tech">
                                    {task.model || '—'}
                                  </span>
                                  {task.callerKind && (
                                    <>
                                      <span aria-hidden="true">·</span>
                                      <span className="truncate">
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

                            <td className="px-2.5 py-2 align-middle whitespace-nowrap">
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
                              <td className="px-2.5 py-2 align-middle whitespace-nowrap">
                                {showSettlementBadge ? (
                                  <Badge
                                    variant={settleMeta.variant}
                                    title={settleMeta.description}
                                  >
                                    {settleMeta.label}
                                  </Badge>
                                ) : (
                                  <span
                                    title={settleMeta.description}
                                    className={cn(
                                      'text-[12px] font-medium',
                                      task.settlementState === 'settled'
                                        ? 'text-[var(--status-normal)]'
                                        : 'text-[var(--muted-foreground)]',
                                    )}
                                  >
                                    {settleMeta.label}
                                  </span>
                                )}
                              </td>
                            )}

                            {showRecovery && (
                              <td className="max-w-[180px] px-2.5 py-2 align-middle">
                                {showRecoveryBadge ? (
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
                                ) : (
                                  <span className="text-[12px] text-[var(--subtle-foreground)]">
                                    —
                                  </span>
                                )}
                              </td>
                            )}

                            {showStorage && (
                              <td className="px-2.5 py-2 align-middle whitespace-nowrap">
                                {showStorageBadge ? (
                                  <Badge variant={storageMeta.variant}>
                                    {storageMeta.label}
                                  </Badge>
                                ) : (
                                  <span className="text-[12px] text-[var(--muted-foreground)] num-tabular">
                                    {storageMeta.label}
                                  </span>
                                )}
                              </td>
                            )}

                            {showCreatedAt && (
                              <td className="px-2.5 py-2 align-middle whitespace-nowrap">
                                <div className="space-y-0.5 text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                                  <div className="font-mono-tech text-[var(--foreground)]/90">
                                    {formatTaskTimestampUtc8(task.createdAt)}
                                  </div>
                                  <div>
                                    耗时 {formatTaskElapsed(task.elapsedMs)}
                                  </div>
                                </div>
                              </td>
                            )}

                            <td className="dk-col-pin px-2 py-1.5 text-center align-middle">
                              <Button
                                variant="ghost"
                                size="sm"
                                data-task-detail-trigger={task.taskId}
                                aria-label={`查看任务详情 ${task.taskId}`}
                                onClick={() =>
                                  onOpenTaskDetail(task.taskId, orderedTaskIds)
                                }
                                className="h-7 px-2 text-[12px] hover:text-[var(--primary-text)]"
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
                <div
                  className="flex min-h-0 flex-1 flex-col items-center justify-center"
                  aria-live="polite"
                >
                  <EmptyState
                    variant="table"
                    tone="neutral"
                    title={
                      hasActiveFilters
                        ? '没有符合条件的图片任务'
                        : '暂无图片生成任务'
                    }
                    description={
                      hasActiveFilters
                        ? '请核对任务号大小写或调整筛选条件后重试'
                        : '发起图片生成或编辑请求后，任务状态与结算记录将显示在此处'
                    }
                  />
                </div>
              )}
            </>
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
              按创建日期、渠道或状态筛选图片任务。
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
