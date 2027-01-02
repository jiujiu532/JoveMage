import * as React from 'react'
import {
  AlertCircle,
  AlertTriangle,
  CheckCircle2,
  Eye,
  FileSearch,
  History,
  RotateCcw,
  X,
  XCircle,
} from 'lucide-react'
import { toast } from 'sonner'
import { isAbortError, toConsoleErrorInfo } from '@/api/http'
import { ClearFiltersButton } from '@/components/console/ClearFiltersButton'
import { MicroCopyButton } from '@/components/console/CollapsibleErrorBar'
import { ConfirmActionDialog } from '@/components/console/ConfirmActionDialog'
import { DataTablePagination } from '@/components/console/DataTablePagination'
import { EmptyState } from '@/components/console/EmptyState'
import { ExpandableSearchInput } from '@/components/console/ExpandableSearchInput'
import { RefreshIconButton } from '@/components/console/RefreshIconButton'
import { StatPills } from '@/components/console/StatPills'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import type {
  ConsoleErrorInfo,
  PendingVerificationConsoleAction,
  PendingVerificationListItem,
} from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import { useDelayedLoading } from '@/hooks/useDelayedLoading'
import { useIsMobileViewport } from '@/hooks/useMediaQuery'
import {
  canTriggerConsoleHandoff,
  publishConsoleHandoff,
  saveConsoleReturnSnapshot,
} from '@/lib/consoleHandoff'
import { validateTaskIdDraft } from '@/lib/f4Query'
import { formatUtc8DateTime, formatUtc8ShortTime } from '@/lib/formatters'
import {
  parsePendingVerificationsPageSize,
  readPendingVerificationsPageSizePreference,
  writePendingVerificationsPageSizePreference,
  type PendingVerificationsPageSize,
} from '@/lib/preferences'
import { cn } from '@/lib/utils'
import {
  PENDING_CHANNEL_FILTER_OPTIONS,
  PENDING_REASON_MAX_LENGTH,
  formatElapsedMs,
  formatLineDisplayName,
  formatPendingSourceLabel,
  formatPendingStatusLabel,
  formatRecoveryStateLabel,
  formatUnixSecondsUtc8,
} from './diagnosticsHelpers'

const STANDARD_PENDING_PAGE_SIZES: readonly PendingVerificationsPageSize[] = [
  50, 200, 500,
] as const

export interface PendingFocusRequest {
  readonly taskId: string
  readonly seq: number
  readonly source: 'handoff' | 'focus'
}

export interface PendingRestoreScope {
  readonly channel?: string
  readonly page?: number
  readonly pageSize?: PendingVerificationsPageSize
}

export interface PendingVerificationsWorkspaceHandle {
  focusTask: (taskId: string, source?: 'handoff' | 'focus') => void
  restoreScope: (scope: PendingRestoreScope) => void
}

export interface PendingVerificationsWorkspaceProps {
  sessionEpoch: number
  authenticated: boolean
  /** 首次切入待核验页签时携带的聚焦任务请求（来自跨页交接或任务详情直达） */
  initialFocusRequest?: PendingFocusRequest | null
  /** 同会话从 J13 返回时恢复的待核验筛选与分页范围 */
  initialRestoreScope?: PendingRestoreScope | null
  /** 消费完首次挂载聚焦请求后通知外层清空，防止受控页头切换导致旧 taskId 锁死 */
  onInitialFocusConsumed?: (seq: number) => void
  /** 待核验列表数据就绪态变化回调（供外层 /debug 完成返回滚动与焦点恢复） */
  onListSettledChange?: (settled: boolean) => void
  onOpenTaskDetail?: (taskId: string) => void
  /** 当未筛选列表刷新成功时同步总待核验数给页头 Tab 徽标 */
  onUnfilteredTotalChange?: (total: number) => void
  /** 筛选状态下完成裁决（或遇 404/409/outcomeUnknown 静默重拉）后通知外层轻刷页头总积压数 */
  onResolvedMutate?: () => void
  /** C04 J13：跳转任务日志查看该待核验对象的人工裁决审计记录 */
  onViewResolutionHistory?: (taskId: string) => void | Promise<unknown>
}

interface PendingQueryScope {
  channel: string
  taskId: string
  page: number
  pageSize: PendingVerificationsPageSize
}

interface PendingResolveTarget {
  row: PendingVerificationListItem
  action: PendingVerificationConsoleAction
  snapshotVersion: number
}

interface PendingResolveModalError {
  tone: 'warning' | 'error' | 'info'
  title: string
  detail: string
  code?: string | null
  /** 404 / 409 / outcomeUnknown 时旧凭证作废且禁用确认按钮，严禁盲目重放 */
  tokenInvalidated: boolean
}

interface PendingFeedbackBanner {
  tone: 'success' | 'warning' | 'error' | 'info'
  title: string
  detail: string
  code?: string | null
  /** C04 J13：裁决成功后关联的待核验任务 ID，供直达任务日志查看审计记录 */
  resolvedTaskId?: string
}

function scopeKeyOf(scope: PendingQueryScope): string {
  return `${scope.channel}|${scope.taskId}|${scope.page}|${scope.pageSize}`
}

function resolveInitialFocus(
  request: PendingFocusRequest | null | undefined,
): {
  taskId: string
  draft: string
  error: string | null
  notice: string | null
  focusedTaskId: string | null
} {
  if (!request) {
    return {
      taskId: '',
      draft: '',
      error: null,
      notice: null,
      focusedTaskId: null,
    }
  }
  const check = validateTaskIdDraft(request.taskId)
  if (!check.valid || check.isClear) {
    return {
      taskId: '',
      draft: '',
      error: check.valid
        ? '缺少有效的精确任务 ID，已阻断定位查询。'
        : check.error,
      notice: null,
      focusedTaskId: null,
    }
  }
  return {
    taskId: check.taskId,
    draft: check.taskId,
    error: null,
    notice:
      request.source === 'handoff'
        ? `已从图片任务定位到待核验记录：${check.taskId}（已自动清空旧渠道筛选并回到第 1 页）`
        : `已定位到待核验记录：${check.taskId}（已自动清空旧渠道筛选并回到第 1 页）`,
    focusedTaskId: check.taskId,
  }
}

/**
 * 待核验任务工作区（升格为 `/debug` 独立「待核验」页签，一屏直达无折叠壳）：
 * - 列表行及其 `resolutionToken` 仅驻留当前组件局部内存，严禁写入 QueryClient / URL / history / Storage 或渲染进 DOM；
 * - 仅开放 `confirm_failed`（确认失败）与 `allow_retry`（允许重试），严禁提供确认成功或上传补图入口；
 * - 裁决提交报错时绝不强制关闭确认弹窗、绝不清空手写理由、绝不先闪空整表，直接在弹窗内原位报错供核对或重试。
 */
export const PendingVerificationsWorkspace = React.forwardRef<
  PendingVerificationsWorkspaceHandle,
  PendingVerificationsWorkspaceProps
>(function PendingVerificationsWorkspace(
  {
    sessionEpoch,
    authenticated,
    initialFocusRequest = null,
    initialRestoreScope = null,
    onInitialFocusConsumed,
    onListSettledChange,
    onOpenTaskDetail,
    onUnfilteredTotalChange,
    onResolvedMutate,
    onViewResolutionHistory,
  },
  ref,
) {
  const { auth, dataSource } = useConsoleServices()
  const isMobile = useIsMobileViewport()

  const initialFocus = React.useMemo(
    () => resolveInitialFocus(initialFocusRequest),
    // 仅在首次挂载初始化时解析，后续同挂载内聚焦由 imperative handle 驱动
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [],
  )

  const sectionRef = React.useRef<HTMLElement | null>(null)
  const taskIdInputRef = React.useRef<HTMLInputElement | null>(null)
  const mountedRef = React.useRef(true)
  const sessionEpochRef = React.useRef(sessionEpoch)
  const abortControllerRef = React.useRef<AbortController | null>(null)
  const resolveAbortRef = React.useRef<AbortController | null>(null)
  const requestSeqRef = React.useRef(0)
  const lastLoadedScopeKeyRef = React.useRef<string>('')
  const resolvingRef = React.useRef(false)
  const consumedInitialFocusSeqRef = React.useRef<number | null>(null)
  const onInitialFocusConsumedRef = React.useRef(onInitialFocusConsumed)
  const onListSettledChangeRef = React.useRef(onListSettledChange)
  const onUnfilteredTotalChangeRef = React.useRef(onUnfilteredTotalChange)
  const onResolvedMutateRef = React.useRef(onResolvedMutate)

  React.useEffect(() => {
    sessionEpochRef.current = sessionEpoch
    onInitialFocusConsumedRef.current = onInitialFocusConsumed
    onListSettledChangeRef.current = onListSettledChange
    onUnfilteredTotalChangeRef.current = onUnfilteredTotalChange
    onResolvedMutateRef.current = onResolvedMutate
  }, [
    sessionEpoch,
    onInitialFocusConsumed,
    onListSettledChange,
    onUnfilteredTotalChange,
    onResolvedMutate,
  ])

  React.useEffect(() => {
    if (!initialFocusRequest) return
    if (consumedInitialFocusSeqRef.current === initialFocusRequest.seq) return
    consumedInitialFocusSeqRef.current = initialFocusRequest.seq
    onInitialFocusConsumedRef.current?.(initialFocusRequest.seq)
  }, [initialFocusRequest])

  const isSessionActiveFor = React.useCallback(
    (expectedEpoch: number): boolean => {
      if (!mountedRef.current) return false
      const liveSession = auth.getSession()
      return (
        liveSession.authenticated && liveSession.sessionEpoch === expectedEpoch
      )
    },
    [auth],
  )

  const [channel, setChannel] = React.useState<string>(() => {
    if (
      !initialFocus.taskId &&
      initialRestoreScope?.channel &&
      (initialRestoreScope.channel === 'chatgpt' ||
        initialRestoreScope.channel === 'vivify' ||
        initialRestoreScope.channel === 'igly')
    ) {
      return initialRestoreScope.channel
    }
    return 'all'
  })
  const [taskIdDraft, setTaskIdDraft] = React.useState<string>(
    initialFocus.draft,
  )
  const [appliedTaskId, setAppliedTaskId] = React.useState<string>(
    initialFocus.taskId,
  )
  const [focusedTaskId, setFocusedTaskId] = React.useState<string | null>(
    initialFocus.focusedTaskId,
  )
  const [taskIdDraftError, setTaskIdDraftError] = React.useState<string | null>(
    initialFocus.error,
  )
  const [page, setPage] = React.useState<number>(() => {
    if (
      !initialFocus.taskId &&
      typeof initialRestoreScope?.page === 'number' &&
      Number.isSafeInteger(initialRestoreScope.page) &&
      initialRestoreScope.page >= 1
    ) {
      return initialRestoreScope.page
    }
    return 1
  })
  const [pageSize, setPageSize] = React.useState<PendingVerificationsPageSize>(
    () =>
      parsePendingVerificationsPageSize(initialRestoreScope?.pageSize) ??
      readPendingVerificationsPageSizePreference(),
  )
  const [handoffNotice, setHandoffNotice] = React.useState<string | null>(
    initialFocus.notice,
  )

  // 局部内存数据与快照版本（严禁进入 QueryClient 或任何共享缓存）
  const [items, setItems] = React.useState<PendingVerificationListItem[]>([])
  const [total, setTotal] = React.useState<number>(0)
  const [asOf, setAsOf] = React.useState<string>('')
  const [hasLoadedOnce, setHasLoadedOnce] = React.useState(false)
  const [pageHidden, setPageHidden] = React.useState(false)
  const [settledFetchKey, setSettledFetchKey] = React.useState<string>('')
  const [manualRefreshing, setManualRefreshing] = React.useState(false)
  const [loadError, setLoadError] = React.useState<ConsoleErrorInfo | null>(
    null,
  )
  const [snapshotVersion, setSnapshotVersion] = React.useState(0)
  const [snapshotStale, setSnapshotStale] = React.useState(false)

  // 二次确认状态（绑定当前快照序号；报错时不强关、不清理由）
  const [resolveTarget, setResolveTarget] =
    React.useState<PendingResolveTarget | null>(null)
  const [resolveModalError, setResolveModalError] =
    React.useState<PendingResolveModalError | null>(null)
  const [reasonDraft, setReasonDraft] = React.useState('')
  const [resolving, setResolving] = React.useState(false)
  const [feedback, setFeedback] = React.useState<PendingFeedbackBanner | null>(
    null,
  )

  const effectivePageSizes = React.useMemo<readonly number[]>(() => {
    if (STANDARD_PENDING_PAGE_SIZES.includes(pageSize)) {
      return STANDARD_PENDING_PAGE_SIZES
    }
    return [pageSize, ...STANDARD_PENDING_PAGE_SIZES].sort((a, b) => a - b)
  }, [pageSize])

  const activeScopeKey = scopeKeyOf({
    channel,
    taskId: appliedTaskId,
    page,
    pageSize,
  })
  const canListPending =
    authenticated && typeof dataSource.listPendingVerifications === 'function'
  const canResolveWrite =
    typeof dataSource.resolvePendingVerification === 'function'
  const canTriggerJ13 =
    Boolean(onViewResolutionHistory) && canTriggerConsoleHandoff('J13')

  const handleViewResolutionHistory = React.useCallback(
    (taskId: string) => {
      if (!onViewResolutionHistory || !canTriggerConsoleHandoff('J13')) return
      const cleanTaskId = taskId.trim()
      if (!cleanTaskId) return
      const canvas = document.querySelector<HTMLElement>(
        '[data-slot="app-canvas"]',
      )
      saveConsoleReturnSnapshot(
        '/debug',
        {
          filters: {
            tab: 'pending',
            ...(channel !== 'all' ? { channel } : {}),
          },
          page,
          pageSize,
          scrollTop: canvas?.scrollTop ?? 0,
          scrollContainerSelector: '[data-slot="app-canvas"]',
          focusTargetId: `pending-history-trigger:${cleanTaskId}`,
        },
        { sessionEpoch: sessionEpochRef.current },
      )
      // J13 仅传递裁决对象类型与任务 ID，绝不携带 resolution_token
      const published = publishConsoleHandoff(
        {
          flowId: 'J13',
          targetType: 'pending_verification',
          targetId: cleanTaskId,
        },
        { sessionEpoch: sessionEpochRef.current },
      )
      if (!published) return
      void onViewResolutionHistory(cleanTaskId)
    },
    [channel, onViewResolutionHistory, page, pageSize],
  )
  const loading =
    manualRefreshing ||
    (!pageHidden && canListPending && settledFetchKey !== activeScopeKey)
  const isListSettled =
    !canListPending || (!pageHidden && !loading && settledFetchKey === activeScopeKey)

  React.useEffect(() => {
    onListSettledChangeRef.current?.(isListSettled)
  }, [isListSettled])

  React.useEffect(() => {
    return () => {
      onListSettledChangeRef.current?.(false)
    }
  }, [])
  const showSkeleton = useDelayedLoading(
    loading && items.length === 0 && !loadError,
    150,
  )

  const invalidateActiveConfirmForChange = React.useCallback(
    (detail: string) => {
      if (resolvingRef.current) return
      setResolveTarget((current) => {
        if (current) {
          setFeedback({
            tone: 'warning',
            title: '列表范围已变动，原确认已取消',
            detail,
          })
          setReasonDraft('')
          setResolveModalError(null)
        }
        return null
      })
    },
    [],
  )

  const executeAsyncPendingFetch = React.useCallback(
    async (
      scope: PendingQueryScope,
      options?: { isManualOrPostWrite?: boolean },
    ) => {
      const liveSession = auth.getSession()
      if (
        !mountedRef.current ||
        !authenticated ||
        !liveSession.authenticated ||
        liveSession.sessionEpoch !== sessionEpochRef.current ||
        typeof dataSource.listPendingVerifications !== 'function'
      ) {
        if (mountedRef.current && options?.isManualOrPostWrite) {
          setManualRefreshing(false)
        }
        return
      }

      const startEpoch = liveSession.sessionEpoch
      const targetScopeKey = scopeKeyOf(scope)
      const scopeChanged =
        lastLoadedScopeKeyRef.current !== '' &&
        lastLoadedScopeKeyRef.current !== targetScopeKey

      abortControllerRef.current?.abort()
      const controller = new AbortController()
      abortControllerRef.current = controller
      const seq = requestSeqRef.current + 1
      requestSeqRef.current = seq

      try {
        const res = await dataSource.listPendingVerifications(
          {
            channel: scope.channel !== 'all' ? scope.channel : undefined,
            taskId: scope.taskId || undefined,
            page: scope.page,
            pageSize: scope.pageSize,
          },
          controller.signal,
        )

        if (
          !isSessionActiveFor(startEpoch) ||
          controller.signal.aborted ||
          seq !== requestSeqRef.current
        ) {
          return
        }

        // 防御性精确 taskId 复核：必须满足唯一目标且每条 taskId 精确匹配，否则立即拒显并清空凭证
        const exactId = scope.taskId.trim()
        if (
          exactId &&
          (res.items.length > 1 ||
            res.items.some((item) => item.taskId !== exactId))
        ) {
          setItems([])
          setTotal(0)
          setResolveTarget(null)
          setResolveModalError(null)
          setReasonDraft('')
          setLoadError({
            kind: 'server_error',
            code:
              res.items.length > 1
                ? 'task_id_not_unique'
                : 'task_id_mismatch',
            message:
              res.items.length > 1
                ? '精确任务 ID 查询返回了多条待核验记录（非唯一目标），已拒绝展示并清空核验凭证。'
                : '待核验查询返回了与目标任务 ID 不匹配的记录，已拒绝展示并清空核验凭证。',
            outcomeUnknown: false,
          })
          setSnapshotStale(true)
          setSnapshotVersion((prev) => prev + 1)
          setSettledFetchKey(targetScopeKey)
          return
        }

        lastLoadedScopeKeyRef.current = targetScopeKey
        setItems(res.items)
        setTotal(res.total)
        setAsOf(res.asOf)
        setHasLoadedOnce(true)
        setLoadError(null)
        setSnapshotStale(false)
        setSnapshotVersion((prev) => prev + 1)
        setSettledFetchKey(targetScopeKey)
        if (scope.channel === 'all' && !exactId) {
          onUnfilteredTotalChangeRef.current?.(res.total)
        }
      } catch (err) {
        if (
          !isSessionActiveFor(startEpoch) ||
          isAbortError(err) ||
          controller.signal.aborted ||
          seq !== requestSeqRef.current
        ) {
          return
        }
        const errInfo = toConsoleErrorInfo(err)
        setLoadError(errInfo)
        setSnapshotStale(true)
        setSnapshotVersion((prev) => prev + 1)
        setSettledFetchKey(targetScopeKey)
        if (scopeChanged) {
          setItems([])
          setTotal(0)
        }
      } finally {
        if (abortControllerRef.current === controller) {
          abortControllerRef.current = null
        }
        if (
          mountedRef.current &&
          options?.isManualOrPostWrite &&
          seq === requestSeqRef.current
        ) {
          setManualRefreshing(false)
        }
      }
    },
    [auth, authenticated, dataSource, isSessionActiveFor],
  )

  const resetRangeBeforeSwitch = React.useCallback(() => {
    setLoadError(null)
    setSettledFetchKey('')
    setSnapshotStale(false)
    setSnapshotVersion((prev) => prev + 1)
    invalidateActiveConfirmForChange(
      '筛选或分页范围已变更，原确认弹窗已取消，请在新数据返回后重新核对。',
    )
  }, [invalidateActiveConfirmForChange])

  React.useImperativeHandle(
    ref,
    () => ({
      focusTask: (rawTaskId: string, source: 'handoff' | 'focus' = 'focus') => {
        setPageHidden(false)
        const check = validateTaskIdDraft(rawTaskId)
        if (!check.valid || check.isClear) {
          setTaskIdDraftError(
            check.valid
              ? '缺少有效的精确任务 ID，已阻断定位查询。'
              : check.error,
          )
          sectionRef.current?.scrollIntoView?.({
            behavior: 'smooth',
            block: 'start',
          })
          return
        }
        const exactTaskId = check.taskId
        setTaskIdDraft(exactTaskId)
        setFocusedTaskId(exactTaskId)
        setTaskIdDraftError(null)
        setFeedback(null)
        setHandoffNotice(
          source === 'handoff'
            ? `已从图片任务定位到待核验记录：${exactTaskId}（已自动清空旧渠道筛选并回到第 1 页）`
            : `已定位到待核验记录：${exactTaskId}（已自动清空旧渠道筛选并回到第 1 页）`,
        )

        if (channel === 'all' && appliedTaskId === exactTaskId && page === 1) {
          setManualRefreshing(true)
          setLoadError(null)
          invalidateActiveConfirmForChange(
            '正在重新查询目标待核验记录，原确认弹窗已取消。',
          )
          void executeAsyncPendingFetch(
            {
              channel: 'all',
              taskId: exactTaskId,
              page: 1,
              pageSize,
            },
            { isManualOrPostWrite: true },
          )
        } else {
          resetRangeBeforeSwitch()
          setItems([])
          setChannel('all')
          setAppliedTaskId(exactTaskId)
          setPage(1)
        }

        sectionRef.current?.scrollIntoView?.({
          behavior: 'smooth',
          block: 'start',
        })
      },
      restoreScope: (scope: PendingRestoreScope) => {
        const nextChannel =
          scope.channel === 'chatgpt' ||
          scope.channel === 'vivify' ||
          scope.channel === 'igly'
            ? scope.channel
            : 'all'
        const nextPage =
          typeof scope.page === 'number' &&
          Number.isSafeInteger(scope.page) &&
          scope.page >= 1
            ? scope.page
            : 1
        const nextPageSize =
          parsePendingVerificationsPageSize(scope.pageSize) ?? pageSize
        if (
          nextChannel === channel &&
          nextPage === page &&
          nextPageSize === pageSize
        ) {
          return
        }
        resetRangeBeforeSwitch()
        setChannel(nextChannel)
        setPage(nextPage)
        setPageSize(nextPageSize)
      },
    }),
    [
      appliedTaskId,
      channel,
      executeAsyncPendingFetch,
      invalidateActiveConfirmForChange,
      page,
      pageSize,
      resetRangeBeforeSwitch,
    ],
  )

  // 挂载标记、pagehide 清敏与 pageshow(persisted=true) BFCache 恢复重拉
  React.useEffect(() => {
    mountedRef.current = true
    const handlePageHide = () => {
      abortControllerRef.current?.abort()
      abortControllerRef.current = null
      resolveAbortRef.current?.abort()
      resolveAbortRef.current = null
      requestSeqRef.current += 1
      lastLoadedScopeKeyRef.current = ''
      resolvingRef.current = false
      if (mountedRef.current) {
        setPageHidden(true)
        setResolving(false)
        setManualRefreshing(false)
        setItems([])
        setTotal(0)
        setAsOf('')
        setHasLoadedOnce(false)
        setLoadError(null)
        setSettledFetchKey('')
        setSnapshotStale(false)
        setSnapshotVersion((prev) => prev + 1)
        setChannel('all')
        setTaskIdDraft('')
        setAppliedTaskId('')
        setFocusedTaskId(null)
        setTaskIdDraftError(null)
        setPage(1)
        setHandoffNotice(null)
        setFeedback(null)
        setResolveTarget(null)
        setResolveModalError(null)
        setReasonDraft('')
      }
    }
    const handlePageShow = (event: PageTransitionEvent) => {
      if (!event.persisted || !mountedRef.current) return
      setPageHidden(false)
      setSettledFetchKey('')
    }
    window.addEventListener('pagehide', handlePageHide)
    window.addEventListener('pageshow', handlePageShow)
    return () => {
      mountedRef.current = false
      window.removeEventListener('pagehide', handlePageHide)
      window.removeEventListener('pageshow', handlePageShow)
      abortControllerRef.current?.abort()
      abortControllerRef.current = null
      resolveAbortRef.current?.abort()
      resolveAbortRef.current = null
      resolvingRef.current = false
    }
  }, [])

  // 按当前查询范围触发只读加载（所有 setState 均在异步回调中完成）
  React.useEffect(() => {
    if (!canListPending || pageHidden) {
      return
    }
    void executeAsyncPendingFetch({
      channel,
      taskId: appliedTaskId,
      page,
      pageSize,
    })
    return () => {
      abortControllerRef.current?.abort()
    }
  }, [
    canListPending,
    pageHidden,
    channel,
    appliedTaskId,
    page,
    pageSize,
    executeAsyncPendingFetch,
  ])

  // 派生校验：确认弹窗打开期间验证当前快照中目标行与凭证是否仍然有效
  const activeConfirmStillValid = React.useMemo(() => {
    if (!resolveTarget) return false
    if (resolveModalError?.tokenInvalidated) return false
    if (snapshotStale || resolveTarget.snapshotVersion !== snapshotVersion) {
      return false
    }
    return items.some(
      (item) =>
        item.taskId === resolveTarget.row.taskId &&
        item.source === resolveTarget.row.source &&
        item.resolutionToken.trim().length > 0 &&
        item.resolutionToken === resolveTarget.row.resolutionToken,
    )
  }, [items, resolveModalError?.tokenInvalidated, resolveTarget, snapshotStale, snapshotVersion])

  const handleChannelChange = (nextChannel: string) => {
    if (nextChannel === channel) return
    setFeedback(null)
    resetRangeBeforeSwitch()
    setChannel(nextChannel)
    setPage(1)
  }

  const handleApplyTaskId = (event?: React.FormEvent) => {
    event?.preventDefault()
    const check = validateTaskIdDraft(taskIdDraft)
    if (!check.valid) {
      // 非法任务号草稿：立即报错并阻断提交，严禁发请求或扩成全量查询
      setTaskIdDraftError(check.error)
      return
    }
    setTaskIdDraftError(null)
    setHandoffNotice(null)
    setFeedback(null)
    const nextTaskId = check.isClear ? '' : check.taskId
    setTaskIdDraft(nextTaskId)
    setFocusedTaskId(nextTaskId || null)
    if (nextTaskId === appliedTaskId && page === 1) {
      setManualRefreshing(true)
      setLoadError(null)
      invalidateActiveConfirmForChange(
        '正在重新查询目标待核验记录，原确认弹窗已取消。',
      )
      void executeAsyncPendingFetch(
        {
          channel,
          taskId: nextTaskId,
          page: 1,
          pageSize,
        },
        { isManualOrPostWrite: true },
      )
      return
    }
    resetRangeBeforeSwitch()
    setAppliedTaskId(nextTaskId)
    setPage(1)
  }

  const handleClearTaskId = () => {
    setTaskIdDraft('')
    setTaskIdDraftError(null)
    setHandoffNotice(null)
    setFocusedTaskId(null)
    setFeedback(null)
    if (appliedTaskId !== '' || page !== 1) {
      resetRangeBeforeSwitch()
      setAppliedTaskId('')
      setPage(1)
    }
  }

  const hasActiveFilters = channel !== 'all' || appliedTaskId.length > 0

  const handleResetAllFilters = () => {
    setTaskIdDraft('')
    setTaskIdDraftError(null)
    setHandoffNotice(null)
    setFocusedTaskId(null)
    setFeedback(null)
    if (channel !== 'all' || appliedTaskId !== '' || page !== 1) {
      resetRangeBeforeSwitch()
      setChannel('all')
      setAppliedTaskId('')
      setPage(1)
    }
  }

  const handlePageChange = (nextPage: number) => {
    if (nextPage === page) return
    setFeedback(null)
    resetRangeBeforeSwitch()
    setPage(nextPage)
  }

  const handlePageSizeChange = (nextSize: number) => {
    const parsed = parsePendingVerificationsPageSize(nextSize)
    if (!parsed) return
    writePendingVerificationsPageSizePreference(parsed)
    setFeedback(null)
    resetRangeBeforeSwitch()
    setPageSize(parsed)
    setPage(1)
  }

  const handleManualRefresh = async () => {
    setPageHidden(false)
    setFeedback(null)
    setLoadError(null)
    setManualRefreshing(true)
    invalidateActiveConfirmForChange(
      '已手动刷新待核验列表，原确认弹窗已取消，请基于最新快照重新确认。',
    )
    await executeAsyncPendingFetch(
      {
        channel,
        taskId: appliedTaskId,
        page,
        pageSize,
      },
      { isManualOrPostWrite: true },
    )
  }

  const handleOpenResolveConfirm = (
    row: PendingVerificationListItem,
    action: PendingVerificationConsoleAction,
  ) => {
    if (
      !canResolveWrite ||
      snapshotStale ||
      resolving ||
      !row.resolutionToken.trim()
    ) {
      return
    }
    setFeedback(null)
    setResolveModalError(null)
    setReasonDraft('')
    setResolveTarget({
      row,
      action,
      snapshotVersion,
    })
  }

  const handleConfirmResolve = async () => {
    const liveSession = auth.getSession()
    if (
      resolvingRef.current ||
      !resolveTarget ||
      !mountedRef.current ||
      !authenticated ||
      !liveSession.authenticated ||
      liveSession.sessionEpoch !== sessionEpochRef.current
    ) {
      return
    }
    if (
      !canResolveWrite ||
      typeof dataSource.resolvePendingVerification !== 'function'
    ) {
      return
    }

    // 提交前二次复核快照一致性与凭证存在性，杜绝过期凭证提交
    if (
      snapshotStale ||
      resolveModalError?.tokenInvalidated ||
      resolveTarget.snapshotVersion !== snapshotVersion ||
      !resolveTarget.row.resolutionToken.trim()
    ) {
      setResolveModalError({
        tone: 'warning',
        title: '原核验凭证已失效',
        detail:
          '列表快照已更新，无法复用旧凭证提交。请关闭弹窗核对最新记录后再操作（您的说明已保留）。',
        tokenInvalidated: true,
      })
      return
    }

    const startEpoch = liveSession.sessionEpoch
    const frozenTarget = resolveTarget
    const trimmedReason = reasonDraft.trim().slice(0, PENDING_REASON_MAX_LENGTH)

    resolveAbortRef.current?.abort()
    const controller = new AbortController()
    resolveAbortRef.current = controller
    resolvingRef.current = true
    setResolving(true)
    setResolveModalError(null)

    try {
      const result = await dataSource.resolvePendingVerification(
        {
          taskId: frozenTarget.row.taskId,
          action: frozenTarget.action,
          resolutionToken: frozenTarget.row.resolutionToken,
          ...(trimmedReason ? { reason: trimmedReason } : {}),
        },
        controller.signal,
      )

      if (!isSessionActiveFor(startEpoch) || controller.signal.aborted) {
        return
      }

      // 核对返回的无令牌摘要 taskId 一致性（绝不用返回的旧 status 推断任务仍挂起）
      if (result.item.taskId !== frozenTarget.row.taskId) {
        setResolveTarget((current) =>
          current
            ? {
                ...current,
                row: { ...current.row, resolutionToken: '' },
              }
            : null,
        )
        setResolveModalError({
          tone: 'error',
          title: '裁决响应任务号不匹配',
          detail:
            '服务端返回的摘要任务号与目标不一致，已作废原凭证并正在刷新列表核实，切勿重复提交（您的说明已保留）。',
          tokenInvalidated: true,
        })
        if (!isSessionActiveFor(startEpoch)) return
        setManualRefreshing(true)
        await executeAsyncPendingFetch(
          {
            channel,
            taskId: appliedTaskId,
            page,
            pageSize,
          },
          { isManualOrPostWrite: true },
        )
        if (
          isSessionActiveFor(startEpoch) &&
          (channel !== 'all' || appliedTaskId !== '')
        ) {
          onResolvedMutateRef.current?.()
        }
        return
      }

      // 裁决成功：关闭确认弹窗、清空草稿，仅移除已处理行避免整表闪空，再只读刷新权威列表
      setResolveTarget(null)
      setResolveModalError(null)
      setReasonDraft('')
      setItems((prev) =>
        prev.filter(
          (item) =>
            !(
              item.taskId === frozenTarget.row.taskId &&
              item.source === frozenTarget.row.source
            ),
        ),
      )
      setSnapshotVersion((prev) => prev + 1)

      if (frozenTarget.action === 'confirm_failed') {
        const msg = `已对任务 ${frozenTarget.row.taskId} 提交「确认失败」裁决（闭合失败，不计成功），已刷新最新待核验列表核实状态。`
        setFeedback({
          tone: 'success',
          title: '已提交确认失败裁决',
          detail: msg,
          resolvedTaskId: frozenTarget.row.taskId,
        })
        toast.success('已提交「确认失败」裁决')
      } else {
        const msg = `已对任务 ${frozenTarget.row.taskId} 提交「允许重试」裁决：仅释放原幂等防重限制，不会立即自动重新生成图片。正在重读最新待核验列表。`
        setFeedback({
          tone: 'success',
          title: '已释放原幂等防重限制（允许重试）',
          detail: msg,
          resolvedTaskId: frozenTarget.row.taskId,
        })
        toast.success('已释放原幂等防重限制（不会自动重新生成图片）')
      }

      if (!isSessionActiveFor(startEpoch)) return
      if (channel !== 'all' || appliedTaskId !== '') {
        onResolvedMutateRef.current?.()
      }
      setManualRefreshing(true)
      await executeAsyncPendingFetch(
        {
          channel,
          taskId: appliedTaskId,
          page,
          pageSize,
        },
        { isManualOrPostWrite: true },
      )
    } catch (err) {
      if (
        isAbortError(err) ||
        controller.signal.aborted ||
        !isSessionActiveFor(startEpoch)
      ) {
        return
      }
      const errInfo = toConsoleErrorInfo(err)
      const shouldInvalidateAndReload =
        errInfo.outcomeUnknown ||
        errInfo.status === 409 ||
        errInfo.kind === 'conflict' ||
        errInfo.status === 404 ||
        errInfo.code === 'not_found'

      // 核心 UX 保护：报错时绝不强制关闭确认弹窗、绝不清空手写理由、绝不先闪空整表
      if (shouldInvalidateAndReload) {
        // 404 / 409 / outcomeUnknown：立即销毁当前弹窗中的旧凭证防重放，同时保留弹窗与手写理由供核对
        setResolveTarget((current) =>
          current
            ? {
                ...current,
                row: { ...current.row, resolutionToken: '' },
              }
            : null,
        )

        if (errInfo.outcomeUnknown) {
          const banner = {
            tone: 'warning' as const,
            title: '裁决结果未知（已停止重放并重读列表）',
            detail: `${errInfo.message} 已作废原凭证且不会自动重放，正在后台刷新最新待核验列表核实状态；您的核验说明已保留。`,
            code: errInfo.code,
          }
          setResolveModalError({ ...banner, tokenInvalidated: true })
          setFeedback(banner)
        } else if (errInfo.status === 409 || errInfo.kind === 'conflict') {
          const banner = {
            tone: 'warning' as const,
            title: '核验条件冲突或凭证已过期（409）',
            detail: `${errInfo.message} 已作废原凭证并正在后台刷新列表，请关闭弹窗核对最新状态（您的核验说明已保留）。`,
            code: errInfo.code,
          }
          setResolveModalError({ ...banner, tokenInvalidated: true })
          setFeedback(banner)
        } else {
          const banner = {
            tone: 'info' as const,
            title: '目标待核验记录不存在（404）',
            detail:
              '该待核验记录可能已被后台恢复完成或已被处理。已刷新最新列表，您的核验说明已保留供核对。',
            code: errInfo.code,
          }
          setResolveModalError({ ...banner, tokenInvalidated: true })
          setFeedback(banner)
        }

        if (!isSessionActiveFor(startEpoch)) return
        setManualRefreshing(true)
        await executeAsyncPendingFetch(
          {
            channel,
            taskId: appliedTaskId,
            page,
            pageSize,
          },
          { isManualOrPostWrite: true },
        )
        if (
          isSessionActiveFor(startEpoch) &&
          (channel !== 'all' || appliedTaskId !== '')
        ) {
          onResolvedMutateRef.current?.()
        }
      } else {
        // 普通可重试错误（如 500/503/400/429）：原位保留确认弹窗、手写理由与当前列表，允许直接核对或重试
        setResolveModalError({
          tone: 'error',
          title: '裁决提交失败',
          detail: `${errInfo.message} 您可核对核验说明后直接重试，或关闭弹窗稍后处理。`,
          code: errInfo.code,
          tokenInvalidated: false,
        })
      }
    } finally {
      if (resolveAbortRef.current === controller) {
        resolveAbortRef.current = null
      }
      resolvingRef.current = false
      if (mountedRef.current) {
        setResolving(false)
      }
    }
  }

  const renderActionButtons = (
    row: PendingVerificationListItem,
    compactDesktop: boolean,
  ) => {
    const hasToken = row.resolutionToken.trim().length > 0
    const isOrphanDedup = row.source === 'dedup_fact'
    const resolveDisabled =
      !canResolveWrite || !hasToken || snapshotStale || resolving || loading

    return (
      <div
        className={cn(
          'flex items-center gap-1',
          compactDesktop ? 'flex-nowrap justify-end' : 'flex-wrap',
        )}
      >
        {isOrphanDedup ? (
          <Button
            variant="outline"
            size="sm"
            disabled
            aria-label="无可见任务详情"
            title="防重记录无关联任务详情"
            className="h-7 gap-1 px-2 text-[11.5px]"
          >
            <FileSearch
              className="size-3.5"
              strokeWidth={1.75}
              aria-hidden="true"
            />
            <span>无详情</span>
          </Button>
        ) : (
          <Button
            variant="outline"
            size="sm"
            disabled={!onOpenTaskDetail}
            aria-label={`查看任务详情 ${row.taskId}`}
            title="查看任务详情"
            onClick={() => onOpenTaskDetail?.(row.taskId)}
            className="h-7 gap-1 px-2 text-[11.5px]"
          >
            <Eye className="size-3.5" strokeWidth={1.75} aria-hidden="true" />
            <span>查看</span>
          </Button>
        )}

        <Button
          variant="danger-ghost"
          size="sm"
          disabled={resolveDisabled}
          onClick={() => handleOpenResolveConfirm(row, 'confirm_failed')}
          aria-label={`确认失败 ${row.taskId}`}
          className="h-7 gap-1 px-2 text-[11.5px]"
        >
          <XCircle
            className="size-3.5"
            strokeWidth={1.75}
            aria-hidden="true"
          />
          <span>确认失败</span>
        </Button>

        <Button
          variant="secondary"
          size="sm"
          disabled={resolveDisabled}
          onClick={() => handleOpenResolveConfirm(row, 'allow_retry')}
          aria-label={`允许重试 ${row.taskId}`}
          className="h-7 gap-1 px-2 text-[11.5px]"
        >
          <RotateCcw
            className="size-3.5"
            strokeWidth={1.75}
            aria-hidden="true"
          />
          <span>允许重试</span>
        </Button>

        {canTriggerJ13 && (
          <Button
            variant="ghost"
            size="sm"
            data-return-focus-id={`pending-history-trigger:${row.taskId}`}
            aria-label={`查看裁决历史 ${row.taskId}`}
            title="在任务日志中查看人工裁决审计记录"
            onClick={() => handleViewResolutionHistory(row.taskId)}
            className="h-7 gap-1 px-2 text-[11.5px]"
          >
            <History
              className="size-3.5"
              strokeWidth={1.75}
              aria-hidden="true"
            />
            <span>裁决历史</span>
          </Button>
        )}
      </div>
    )
  }

  return (
    <section
      ref={sectionRef}
      aria-label="待核验任务"
      data-testid="pending-verifications-workspace"
      className="flex min-w-0 grow shrink-0 flex-col rounded-xl border border-[var(--border)] bg-[var(--card)] shadow-[var(--elevation-sm)]"
    >
      {/* DawmUI 卡片内双行扁平工具栏（Row 1 搜索+渠道+清除；Row 2 统计胶囊+说明+右下刷新） */}
      <div
        role="region"
        aria-label="待核验筛选与工具栏"
        className="flex flex-col gap-2 border-b border-[var(--border)] px-4 py-3"
      >
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex min-w-0 flex-1 flex-wrap items-center gap-2">
            <ExpandableSearchInput
              asForm
              value={taskIdDraft}
              onChange={(next) => {
                setTaskIdDraft(next)
                if (taskIdDraftError) setTaskIdDraftError(null)
              }}
              onSubmit={() => handleApplyTaskId()}
              onClear={handleClearTaskId}
              inputRef={taskIdInputRef}
              disabled={loading || resolving}
              placeholder="精确任务号，回车查询"
              ariaLabel="精确任务 ID 筛选"
              clearLabel="清除精确任务 ID"
              className={cn(
                taskIdDraft && '[&_input]:font-mono-tech',
                taskIdDraftError &&
                  '[&_input]:border-[var(--status-abnormal)]',
              )}
            />

            <div className="w-[132px] shrink-0">
              <Select
                value={channel}
                disabled={loading || resolving}
                onValueChange={handleChannelChange}
              >
                <SelectTrigger
                  size="sm"
                  filtered={channel !== 'all'}
                  aria-label="待核验渠道筛选"
                  className="w-full"
                >
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {PENDING_CHANNEL_FILTER_OPTIONS.map((opt) => (
                    <SelectItem key={opt.value} value={opt.value}>
                      {opt.label}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>

            <ClearFiltersButton
              visible={hasActiveFilters}
              disabled={loading || resolving}
              onClear={handleResetAllFilters}
              label="清除全部筛选"
              focusAfterClearRef={taskIdInputRef}
            />
          </div>

          <span className="hidden text-[12px] text-[var(--muted-foreground)] lg:inline">
            核查结果未决任务，仅支持标记失败或释放重试
          </span>
        </div>

        {taskIdDraftError && (
          <p
            role="alert"
            className="text-[11.5px] text-[var(--status-abnormal)]"
          >
            {taskIdDraftError}
          </p>
        )}

        <div className="flex flex-wrap items-center justify-between gap-2">
          <div
            role="status"
            aria-live="polite"
            data-testid="pending-verifications-stat-pill"
            title={
              asOf
                ? `快照时间（UTC+8）：${formatUtc8DateTime(asOf, { includeSeconds: true })}`
                : undefined
            }
            className="flex flex-wrap items-center gap-2.5"
          >
            <StatPills
              loading={loading && !hasLoadedOnce && !loadError}
              items={[
                {
                  id: 'pending-total',
                  label: '待核验',
                  value: loadError && !hasLoadedOnce ? '—' : total,
                  tone:
                    !loadError && total > 0
                      ? 'warn'
                      : loadError
                        ? 'neutral'
                        : 'primary',
                },
              ]}
              ariaLabel="待核验数量统计"
            />
            {hasLoadedOnce && asOf && (
              <span className="num-tabular text-[11.5px] text-[var(--muted-foreground)]">
                快照 {formatUtc8ShortTime(asOf)}
              </span>
            )}
            {snapshotStale && (
              <Badge variant="limited">快照已过期 · 请刷新后再处理</Badge>
            )}
          </div>

          <div className="flex shrink-0 items-center gap-1.5">
            <RefreshIconButton
              compact
              fetching={loading}
              stale={snapshotStale}
              label="刷新待核验列表"
              disabled={!authenticated || resolving}
              onRefresh={handleManualRefresh}
            />
          </div>
        </div>
      </div>

      {/* 跨页一次性交接提示 / 裁决反馈 / 列表读取错误 */}
      {(handoffNotice || feedback || loadError) && (
        <div className="space-y-2 border-b border-[var(--border)] px-4 py-2.5">
          {handoffNotice && (
            <div
              role="status"
              className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-[var(--status-info-border)] bg-[var(--status-info-bg)]/50 px-3 py-2 text-[12px] text-[var(--foreground)]"
            >
              <span>{handoffNotice}</span>
              <Button
                variant="ghost"
                size="sm"
                onClick={handleClearTaskId}
                className="h-6 px-2 text-[11.5px]"
              >
                查看全部待核验
              </Button>
            </div>
          )}

          {feedback && (
            <div
              role={feedback.tone === 'error' ? 'alert' : 'status'}
              className={cn(
                'flex items-start justify-between gap-2 rounded-lg border px-3 py-2 text-[12.5px]',
                feedback.tone === 'success' &&
                  'border-[var(--status-normal-border)] bg-[var(--status-normal-bg)]/45 text-[var(--foreground)]',
                feedback.tone === 'warning' &&
                  'border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/50 text-[var(--foreground)]',
                feedback.tone === 'error' &&
                  'border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/45 text-[var(--foreground)]',
                feedback.tone === 'info' &&
                  'border-[var(--status-info-border)] bg-[var(--status-info-bg)]/45 text-[var(--foreground)]',
              )}
            >
              <div className="flex min-w-0 items-start gap-2">
                {feedback.tone === 'success' ? (
                  <CheckCircle2
                    className="mt-0.5 size-4 shrink-0 text-[var(--status-normal)]"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                ) : feedback.tone === 'error' ? (
                  <AlertCircle
                    className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                ) : (
                  <AlertTriangle
                    className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                )}
                <div className="min-w-0 space-y-0.5">
                  <div className="flex flex-wrap items-center gap-1.5 font-medium">
                    <span>{feedback.title}</span>
                    {feedback.code && (
                      <code className="font-mono-tech rounded bg-[var(--canvas)] px-1.5 py-0.5 text-[11px]">
                        {feedback.code}
                      </code>
                    )}
                  </div>
                  <p className="text-[12px] text-[var(--muted-foreground)]">
                    {feedback.detail}
                  </p>
                  {feedback.resolvedTaskId && canTriggerJ13 && (
                    <div className="pt-1">
                      <Button
                        type="button"
                        variant="outline"
                        size="sm"
                        data-testid="pending-feedback-view-audit"
                        onClick={() =>
                          handleViewResolutionHistory(feedback.resolvedTaskId!)
                        }
                        className="h-7 gap-1 px-2.5 text-[11.5px]"
                      >
                        <History
                          className="size-3.5"
                          strokeWidth={1.75}
                          aria-hidden="true"
                        />
                        <span>查看裁决审计记录</span>
                      </Button>
                    </div>
                  )}
                </div>
              </div>
              <Button
                variant="ghost"
                size="icon-sm"
                aria-label="关闭提示"
                onClick={() => setFeedback(null)}
                className="size-6 shrink-0 pointer-coarse:size-10"
              >
                <X
                  className="size-3.5"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
              </Button>
            </div>
          )}

          {loadError && (
            <div
              role="alert"
              className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/45 px-3 py-2 text-[12px] text-[var(--foreground)]"
            >
              <div className="flex min-w-0 items-center gap-2">
                <AlertCircle
                  className="size-4 shrink-0 text-[var(--status-abnormal)]"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
                <span>
                  待核验列表读取失败：{loadError.message}
                  {loadError.code ? `（${loadError.code}）` : ''}
                  {snapshotStale && items.length > 0
                    ? '；当前展示的旧列表已锁定操作，请刷新成功后再处理。'
                    : ''}
                </span>
              </div>
              <Button
                variant="outline"
                size="sm"
                disabled={loading}
                onClick={() => void handleManualRefresh()}
                className="h-7 px-2.5 text-[11.5px]"
              >
                重试读取
              </Button>
            </div>
          )}
        </div>
      )}

      {/* 主体表区 / 延迟局部骨架 / 真实空态 / 错误恢复态 */}
      <div className="flex min-w-0 grow shrink-0 flex-col">
        {showSkeleton ? (
          <div
            aria-label="正在加载待核验列表"
            className="space-y-2 px-4 py-4"
          >
            {[0, 1, 2].map((idx) => (
              <div key={idx} className="dawm-shimmer h-12 rounded-lg" />
            ))}
          </div>
        ) : items.length === 0 && loadError && !loading ? (
          <div
            data-testid="pending-verifications-error-state"
            className="flex grow items-center justify-center p-6"
          >
            <EmptyState
              variant="table"
              tone="neutral"
              icon={<AlertCircle strokeWidth={1.75} />}
              title="暂时无法加载待核验列表"
              description="请检查服务状态后重试读取，期间不会误判为空列表。"
              action={
                <Button
                  variant="outline"
                  size="sm"
                  disabled={loading}
                  onClick={() => void handleManualRefresh()}
                >
                  重新读取
                </Button>
              }
            />
          </div>
        ) : items.length === 0 && !loadError && hasLoadedOnce && !loading ? (
          <div
            data-testid="pending-verifications-empty"
            className="flex grow items-center justify-center"
          >
            <EmptyState
              variant="table"
              tone={appliedTaskId ? 'neutral' : 'ok'}
              title={
                appliedTaskId
                  ? '未找到匹配的待核验记录'
                  : '当前没有待核验记录'
              }
              description={
                appliedTaskId
                  ? '未找到匹配的待核验记录（可能已恢复完成、已裁决或不存在）'
                  : '当前筛选条件下没有需要人工核验的任务。'
              }
            />
          </div>
        ) : items.length > 0 ? (
          isMobile ? (
            /* 移动端/矮视口卡片流，零横向溢出 */
            <div className="divide-y divide-[var(--border)]">
              {items.map((row) => {
                const hasToken = row.resolutionToken.trim().length > 0
                const isOrphanDedup = row.source === 'dedup_fact'
                const isFocused = focusedTaskId === row.taskId
                const statusLabel = formatPendingStatusLabel(row.status)
                const recoveryLabel = formatRecoveryStateLabel(
                  row.recoveryState,
                )
                const callerDisplay = row.callerLabel || row.callerKind || ''
                const accountDisplay = row.accountAlias || ''
                const elapsedDisplay = formatElapsedMs(row.elapsedMs)
                return (
                  <article
                    key={`${row.source}:${row.taskId}`}
                    data-testid={`pending-row-${row.taskId}`}
                    data-focused={isFocused ? 'true' : undefined}
                    className={cn(
                      'space-y-2.5 p-4',
                      isFocused &&
                        'bg-[var(--primary-soft)]/30 shadow-[inset_3px_0_0_var(--primary)]',
                    )}
                  >
                    <div className="flex items-start justify-between gap-2">
                      <div className="min-w-0 space-y-1">
                        <div className="dk-copyable inline-flex max-w-full flex-wrap items-center gap-1.5">
                          <code className="font-mono-tech break-all text-[12px] font-semibold text-[var(--foreground)]">
                            {row.taskId}
                          </code>
                          <MicroCopyButton
                            value={row.taskId}
                            label={`复制任务 ID ${row.taskId}`}
                            copiedText={`已复制任务 ID：${row.taskId}`}
                          />
                        </div>
                        <div className="flex flex-wrap items-center gap-1.5 text-[11.5px] text-[var(--muted-foreground)]">
                          <Badge variant={isOrphanDedup ? 'limited' : 'info'}>
                            {formatPendingSourceLabel(row.source)}
                          </Badge>
                          <span className="font-medium text-[var(--foreground)]">
                            {formatLineDisplayName(row.channelId, row.lineId)}
                          </span>
                          {row.model && (
                            <span className="font-mono-tech">{row.model}</span>
                          )}
                        </div>
                      </div>
                    </div>

                    {isOrphanDedup && (
                      <p className="text-[11.5px] text-[var(--status-limited)]">
                        无关联任务详情（仅保留防重记录）
                      </p>
                    )}

                    <dl className="grid grid-cols-2 gap-x-3 gap-y-1 text-[11.5px]">
                      <div>
                        <dt className="text-[var(--muted-foreground)]">状态</dt>
                        <dd className="font-medium text-[var(--foreground)]">
                          {statusLabel}
                          {recoveryLabel ? ` · ${recoveryLabel}` : ''}
                        </dd>
                      </div>
                      <div>
                        <dt className="text-[var(--muted-foreground)]">
                          创建时间 (UTC+8)
                        </dt>
                        <dd className="num-tabular text-[var(--foreground)]">
                          {formatUnixSecondsUtc8(row.createdAt)}
                        </dd>
                      </div>
                      <div>
                        <dt className="text-[var(--muted-foreground)]">
                          调用方 / 账号
                        </dt>
                        <dd className="truncate text-[var(--foreground)]">
                          {callerDisplay && accountDisplay
                            ? `${callerDisplay} · ${accountDisplay}`
                            : callerDisplay || accountDisplay || '—'}
                        </dd>
                      </div>
                      <div>
                        <dt className="text-[var(--muted-foreground)]">
                          错误码 / 耗时
                        </dt>
                        <dd className="num-tabular text-[var(--foreground)]">
                          {row.errorCode ? (
                            <span className="font-mono-tech">
                              {row.errorCode}
                            </span>
                          ) : (
                            '—'
                          )}
                          {elapsedDisplay !== '—' ? ` · ${elapsedDisplay}` : ''}
                        </dd>
                      </div>
                    </dl>

                    {!hasToken && (
                      <p className="text-[11.5px] text-[var(--status-limited)]">
                        当前行缺少有效核验凭证，请刷新列表后再处理。
                      </p>
                    )}

                    <div className="border-t border-[var(--border)] pt-2">
                      {renderActionButtons(row, false)}
                    </div>
                  </article>
                )
              })}
            </div>
          ) : (
            /* 桌面端紧凑表格（通透表头 + ≤230px 紧凑粘滞操作列，1200×800 完整可见零裁切） */
            <div className="console-scroll grow overflow-x-auto">
              <table className="w-full border-separate border-spacing-0 text-left text-[12.5px]">
                <thead className="sticky top-0 z-10 bg-[var(--card)] text-[11.5px] font-medium text-[var(--muted-foreground)] shadow-[inset_0_-1px_0_var(--border)]">
                  <tr>
                    <th className="bg-[var(--card)] px-3 py-2 whitespace-nowrap shadow-[inset_0_-1px_0_var(--border)]">
                      任务 ID / 来源
                    </th>
                    <th className="bg-[var(--card)] px-3 py-2 whitespace-nowrap shadow-[inset_0_-1px_0_var(--border)]">
                      渠道 / 模型
                    </th>
                    <th className="bg-[var(--card)] px-3 py-2 whitespace-nowrap shadow-[inset_0_-1px_0_var(--border)]">
                      调用方 / 状态
                    </th>
                    <th className="bg-[var(--card)] px-3 py-2 whitespace-nowrap shadow-[inset_0_-1px_0_var(--border)]">
                      错误与耗时
                    </th>
                    <th className="bg-[var(--card)] px-3 py-2 whitespace-nowrap shadow-[inset_0_-1px_0_var(--border)]">
                      创建时间
                    </th>
                    <th className="dk-col-pin w-[224px] max-w-[230px] bg-[var(--card)] px-2.5 py-2 text-right whitespace-nowrap shadow-[inset_0_-1px_0_var(--border)] [thead_&]:bg-[var(--card)]">
                      操作
                    </th>
                  </tr>
                </thead>
                <tbody className="bg-[var(--card)]">
                  {items.map((row) => {
                    const hasToken = row.resolutionToken.trim().length > 0
                    const isOrphanDedup = row.source === 'dedup_fact'
                    const isFocused = focusedTaskId === row.taskId
                    const statusLabel = formatPendingStatusLabel(row.status)
                    const recoveryLabel = formatRecoveryStateLabel(
                      row.recoveryState,
                    )
                    const operationLabel =
                      row.operation === 'edit'
                        ? '参考图编辑'
                        : row.operation === 'generate'
                          ? '文生图'
                          : row.operation || ''
                    const elapsedDisplay = formatElapsedMs(row.elapsedMs)
                    return (
                      <tr
                        key={`${row.source}:${row.taskId}`}
                        data-testid={`pending-row-${row.taskId}`}
                        data-selected={isFocused ? 'true' : undefined}
                        data-focused={isFocused ? 'true' : undefined}
                        className="dk-sticky-row transition-colors [&:not(:last-child)>td]:border-b [&:not(:last-child)>td]:border-[var(--border)]"
                      >
                        <td className="px-3 py-2.5 align-top">
                          <div className="dk-copyable inline-flex max-w-full items-center gap-1">
                            <code
                              title={row.taskId}
                              className="font-mono-tech max-w-[180px] truncate text-[12px] font-medium text-[var(--foreground)]"
                            >
                              {row.taskId}
                            </code>
                            <MicroCopyButton
                              value={row.taskId}
                              label={`复制任务 ID ${row.taskId}`}
                              copiedText={`已复制任务 ID：${row.taskId}`}
                            />
                          </div>
                          <div className="mt-1 flex flex-wrap items-center gap-1.5">
                            <Badge variant={isOrphanDedup ? 'limited' : 'info'}>
                              {formatPendingSourceLabel(row.source)}
                            </Badge>
                            {isOrphanDedup && (
                              <span className="text-[11px] text-[var(--status-limited)]">
                                无关联任务详情
                              </span>
                            )}
                          </div>
                        </td>

                        <td className="px-3 py-2.5 align-top">
                          <div className="font-medium whitespace-nowrap text-[var(--foreground)]">
                            {formatLineDisplayName(row.channelId, row.lineId)}
                          </div>
                          <div className="mt-0.5 text-[11.5px] text-[var(--muted-foreground)]">
                            {row.model && (
                              <span className="font-mono-tech">
                                {row.model}
                              </span>
                            )}
                            {row.model && operationLabel ? ' · ' : ''}
                            {operationLabel || (!row.model ? '—' : '')}
                          </div>
                        </td>

                        <td className="px-3 py-2.5 align-top">
                          <div className="text-[var(--foreground)]">
                            {row.callerLabel || row.callerKind || '—'}
                          </div>
                          <div className="mt-0.5 flex flex-wrap items-center gap-1 text-[11.5px] text-[var(--muted-foreground)]">
                            <span>{statusLabel}</span>
                            {recoveryLabel && (
                              <>
                                <span aria-hidden="true">·</span>
                                <span>{recoveryLabel}</span>
                              </>
                            )}
                          </div>
                        </td>

                        <td className="px-3 py-2.5 align-top num-tabular">
                          <div
                            className={cn(
                              'text-[11.5px] text-[var(--foreground)]',
                              row.errorCode && 'font-mono-tech',
                            )}
                          >
                            {row.errorCode || '—'}
                          </div>
                          <div className="mt-0.5 text-[11.5px] text-[var(--muted-foreground)]">
                            {elapsedDisplay}
                            {row.accountAlias ? ` · ${row.accountAlias}` : ''}
                          </div>
                          {!hasToken && (
                            <div className="mt-0.5 text-[11px] text-[var(--status-limited)]">
                              缺少有效核验凭证，请刷新
                            </div>
                          )}
                        </td>

                        <td className="px-3 py-2.5 align-top whitespace-nowrap num-tabular text-[11.5px] text-[var(--muted-foreground)]">
                          {formatUnixSecondsUtc8(row.createdAt)}
                        </td>

                        <td className="dk-col-pin w-[224px] max-w-[230px] px-2.5 py-2.5 align-top text-right">
                          <div className="inline-flex justify-end">
                            {renderActionButtons(row, true)}
                          </div>
                        </td>
                      </tr>
                    )
                  })}
                </tbody>
              </table>
            </div>
          )
        ) : null}
      </div>

      {/* 独立分页条（默认 [50, 200, 500]，兼容历史 20 / 100；bleed=false 齐平卡片底部） */}
      {(hasLoadedOnce || items.length > 0) && (
        <DataTablePagination
          page={page}
          pageSize={pageSize}
          total={total}
          itemCount={items.length}
          pageSizes={effectivePageSizes}
          disabled={loading || resolving}
          bleed={false}
          ariaLabel="待核验列表分页"
          navAriaLabel="待核验分页导航"
          onPageChange={handlePageChange}
          onPageSizeChange={handlePageSizeChange}
          className="rounded-b-xl px-4 py-2.5"
        />
      )}

      {/* 二次确认弹窗（严禁展示 resolutionToken，严禁提供确认成功或补图；报错原位保留弹窗与手写理由） */}
      <ConfirmActionDialog
        open={resolveTarget !== null}
        onOpenChange={(nextOpen) => {
          if (!nextOpen && !resolving) {
            setResolveTarget(null)
            setResolveModalError(null)
            setReasonDraft('')
          }
        }}
        title={
          resolveTarget?.action === 'confirm_failed'
            ? '二次确认：标记为确认失败'
            : '二次确认：允许重试'
        }
        description={
          resolveTarget?.action === 'confirm_failed'
            ? '将基于当前最新列表快照提交裁决，把该待核验记录闭合为失败状态且不计入成功计量。'
            : '将基于当前最新列表快照提交裁决，仅释放该任务的原幂等防重限制，不会立即自动重新生成图片。'
        }
        summaryItems={
          resolveTarget
            ? (() => {
                const statusLabel = formatPendingStatusLabel(
                  resolveTarget.row.status,
                )
                const recoveryLabel = formatRecoveryStateLabel(
                  resolveTarget.row.recoveryState,
                )
                return [
                  {
                    label: '目标任务 ID',
                    value: resolveTarget.row.taskId,
                  },
                  {
                    label: '记录来源',
                    value: formatPendingSourceLabel(resolveTarget.row.source),
                    tone:
                      resolveTarget.row.source === 'dedup_fact'
                        ? ('warning' as const)
                        : ('default' as const),
                  },
                  {
                    label: '渠道与线路',
                    value: formatLineDisplayName(
                      resolveTarget.row.channelId,
                      resolveTarget.row.lineId,
                    ),
                  },
                  {
                    label: '模型',
                    value: resolveTarget.row.model || '—',
                  },
                  {
                    label: '当前状态',
                    value: recoveryLabel
                      ? `${statusLabel}（${recoveryLabel}）`
                      : statusLabel,
                    tone: 'warning' as const,
                  },
                  {
                    label: '处理动作',
                    value:
                      resolveTarget.action === 'confirm_failed'
                        ? '确认失败 · 闭合失败且不计成功'
                        : '允许重试 · 仅释放幂等防重限制（不自动重生）',
                    tone:
                      resolveTarget.action === 'confirm_failed'
                        ? ('danger' as const)
                        : ('warning' as const),
                  },
                ]
              })()
            : []
        }
        warningNote={
          resolveTarget?.action === 'confirm_failed'
            ? '该操作将闭合失败状态且不计入成功统计，也不会自动重新生成图片；若后台检测到任务仍在途、已结算或已存图，服务端将返回 409 拒绝本次操作。'
            : '请注意：「允许重试」仅释放原幂等防重限制，不会立即自动重新生成图片或补账。请确认上游确实未产出成功结果后再确认。'
        }
        confirmVariant={
          resolveTarget?.action === 'confirm_failed' ? 'destructive' : 'primary'
        }
        confirmLabel={
          resolveModalError && !resolveModalError.tokenInvalidated
            ? '重试提交'
            : resolveTarget?.action === 'confirm_failed'
              ? '确认闭合为失败'
              : '确认释放幂等限制'
        }
        submittingLabel="正在提交裁决…"
        submitting={resolving}
        confirmDisabled={!activeConfirmStillValid}
        onConfirm={handleConfirmResolve}
      >
        <div className="space-y-3">
          {/* 弹窗内原位报错区（报错不强关弹窗、不清空理由） */}
          {resolveModalError ? (
            <div
              role="alert"
              data-testid="pending-resolve-modal-error"
              className={cn(
                'flex items-start gap-2 rounded-lg border px-3 py-2 text-[12px] leading-relaxed',
                resolveModalError.tone === 'error' &&
                  'border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/50 text-[var(--foreground)]',
                resolveModalError.tone === 'warning' &&
                  'border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/55 text-[var(--foreground)]',
                resolveModalError.tone === 'info' &&
                  'border-[var(--status-info-border)] bg-[var(--status-info-bg)]/50 text-[var(--foreground)]',
              )}
            >
              {resolveModalError.tone === 'error' ? (
                <AlertCircle
                  className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
              ) : (
                <AlertTriangle
                  className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
              )}
              <div className="min-w-0 space-y-0.5">
                <div className="flex flex-wrap items-center gap-1.5 font-medium">
                  <span>{resolveModalError.title}</span>
                  {resolveModalError.code && (
                    <code className="font-mono-tech rounded bg-[var(--canvas)] px-1.5 py-0.5 text-[11px]">
                      {resolveModalError.code}
                    </code>
                  )}
                </div>
                <p className="text-[var(--muted-foreground)]">
                  {resolveModalError.detail}
                </p>
              </div>
            </div>
          ) : (
            resolveTarget &&
            !resolving &&
            !activeConfirmStillValid && (
              <div
                role="alert"
                data-testid="pending-resolve-stale-warning"
                className="flex items-start gap-2 rounded-lg border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/55 px-3 py-2 text-[12px] leading-relaxed text-[var(--foreground)]"
              >
                <AlertTriangle
                  className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
                <span>
                  列表快照已更新，原核验凭证已失效；请关闭弹窗核对最新记录后再操作（已保留下方说明）。
                </span>
              </div>
            )
          )}

          <div className="space-y-1.5">
            <div className="flex items-center justify-between gap-2 text-[12px]">
              <label
                htmlFor="pending-resolve-reason"
                className="font-medium text-[var(--foreground)]"
              >
                核验说明（可选，最多 {PENDING_REASON_MAX_LENGTH} 字）
              </label>
              <span className="num-tabular text-[11.5px] text-[var(--muted-foreground)]">
                {reasonDraft.length} / {PENDING_REASON_MAX_LENGTH}
              </span>
            </div>
            <textarea
              id="pending-resolve-reason"
              rows={3}
              maxLength={PENDING_REASON_MAX_LENGTH}
              disabled={resolving}
              value={reasonDraft}
              placeholder="例如：已在图库与上游后台核实该笔请求未生成成功，确认释放重试或闭合失败"
              onChange={(event) =>
                setReasonDraft(
                  event.target.value.slice(0, PENDING_REASON_MAX_LENGTH),
                )
              }
              className="console-scroll w-full rounded-lg border border-[var(--border)] bg-[var(--card)] px-3 py-2 text-[12.5px] text-[var(--foreground)] placeholder:text-[var(--muted-foreground)] transition-colors hover:border-[var(--border-strong)] focus-visible:border-[var(--focus-ring)] focus-visible:outline-2 focus-visible:outline-[var(--focus-ring)] focus-visible:outline-offset-0 disabled:cursor-not-allowed disabled:opacity-50"
            />
          </div>
        </div>
      </ConfirmActionDialog>
    </section>
  )
})
