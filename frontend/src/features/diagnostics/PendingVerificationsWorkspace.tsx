import * as React from 'react'
import {
  AlertCircle,
  AlertTriangle,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Copy,
  Eye,
  FileSearch,
  FunnelX,
  RotateCcw,
  Search,
  ShieldAlert,
  X,
  XCircle,
} from 'lucide-react'
import { toast } from 'sonner'
import { isAbortError, toConsoleErrorInfo } from '@/api/http'
import { ConfirmActionDialog } from '@/components/console/ConfirmActionDialog'
import { DataTablePagination } from '@/components/console/DataTablePagination'
import { StatPills } from '@/components/console/StatPills'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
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
  ConsoleErrorInfo,
  PendingVerificationConsoleAction,
  PendingVerificationListItem,
} from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import { useDelayedLoading } from '@/hooks/useDelayedLoading'
import { useIsMobileViewport } from '@/hooks/useMediaQuery'
import { validateTaskIdDraft } from '@/lib/f4Query'
import { formatUtc8DateTime, formatUtc8ShortTime } from '@/lib/formatters'
import { consumeOpsHandoff } from '@/lib/opsHandoff'
import {
  ALLOWED_PENDING_VERIFICATIONS_PAGE_SIZES,
  readPendingVerificationsPageSizePreference,
  writePendingVerificationsPageSizePreference,
  type PendingVerificationsPageSize,
} from '@/lib/preferences'
import { cn } from '@/lib/utils'
import {
  PENDING_CHANNEL_FILTER_OPTIONS,
  PENDING_REASON_MAX_LENGTH,
  copyTextToClipboard,
  formatElapsedMs,
  formatLineDisplayName,
  formatPendingSourceLabel,
  formatRecoveryStateLabel,
  formatUnixSecondsUtc8,
} from './diagnosticsHelpers'

export interface PendingVerificationsWorkspaceHandle {
  expandAndScrollIntoView: () => void
  focusTask: (taskId: string) => void
}

export interface PendingVerificationsWorkspaceProps {
  sessionEpoch: number
  authenticated: boolean
  onOpenTaskDetail?: (taskId: string) => void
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

interface PendingFeedbackBanner {
  tone: 'success' | 'warning' | 'error' | 'info'
  title: string
  detail: string
  code?: string | null
}

function scopeKeyOf(scope: PendingQueryScope): string {
  return `${scope.channel}|${scope.taskId}|${scope.page}|${scope.pageSize}`
}

/**
 * 独立待核验条件裁决工作区（F4 `design.md §5`）：
 * - 视觉、筛选、分页与状态严格独立于单图诊断提交表单；
 * - 列表行及其 `resolutionToken` 仅驻留当前组件局部内存，严禁写入 QueryClient / URL / history / Storage 或渲染进 DOM；
 * - 仅开放 `confirm_failed`（确认失败）与 `allow_retry`（允许重试），严禁提供确认成功或上传补图入口。
 */
export const PendingVerificationsWorkspace = React.forwardRef<
  PendingVerificationsWorkspaceHandle,
  PendingVerificationsWorkspaceProps
>(function PendingVerificationsWorkspace(
  { sessionEpoch, authenticated, onOpenTaskDetail },
  ref,
) {
  const { auth, dataSource } = useConsoleServices()
  const isMobile = useIsMobileViewport()

  const sectionRef = React.useRef<HTMLElement | null>(null)
  const mountedRef = React.useRef(true)
  const sessionEpochRef = React.useRef(sessionEpoch)
  const consumedInitialHandoffRef = React.useRef(false)
  const abortControllerRef = React.useRef<AbortController | null>(null)
  const resolveAbortRef = React.useRef<AbortController | null>(null)
  const requestSeqRef = React.useRef(0)
  const lastLoadedScopeKeyRef = React.useRef<string>('')
  const resolvingRef = React.useRef(false)

  React.useEffect(() => {
    sessionEpochRef.current = sessionEpoch
  }, [sessionEpoch])

  const isSessionActiveFor = React.useCallback(
    (expectedEpoch: number): boolean => {
      if (!mountedRef.current) return false
      const liveSession = auth.getSession()
      return (
        liveSession.authenticated &&
        liveSession.sessionEpoch === expectedEpoch
      )
    },
    [auth],
  )

  const [expanded, setExpanded] = React.useState(false)
  const [channel, setChannel] = React.useState<string>('all')
  const [taskIdDraft, setTaskIdDraft] = React.useState<string>('')
  const [appliedTaskId, setAppliedTaskId] = React.useState<string>('')
  const [taskIdDraftError, setTaskIdDraftError] = React.useState<string | null>(
    null,
  )
  const [page, setPage] = React.useState<number>(1)
  const [pageSize, setPageSize] = React.useState<PendingVerificationsPageSize>(
    () => readPendingVerificationsPageSizePreference(),
  )
  const [handoffNotice, setHandoffNotice] = React.useState<string | null>(null)

  // 局部内存数据与快照版本（严禁进入 QueryClient 或任何共享缓存）
  const [items, setItems] = React.useState<PendingVerificationListItem[]>([])
  const [total, setTotal] = React.useState<number>(0)
  const [asOf, setAsOf] = React.useState<string>('')
  const [lastKnownTotal, setLastKnownTotal] = React.useState<number | null>(
    null,
  )
  const [hasLoadedOnce, setHasLoadedOnce] = React.useState(false)
  const [settledFetchKey, setSettledFetchKey] = React.useState<string>('')
  const [manualRefreshing, setManualRefreshing] = React.useState(false)
  const [loadError, setLoadError] = React.useState<ConsoleErrorInfo | null>(
    null,
  )
  const [snapshotVersion, setSnapshotVersion] = React.useState(0)
  const [snapshotStale, setSnapshotStale] = React.useState(false)

  // 条件裁决二次确认状态（绑定当前快照序号）
  const [resolveTarget, setResolveTarget] =
    React.useState<PendingResolveTarget | null>(null)
  const [reasonDraft, setReasonDraft] = React.useState('')
  const [resolving, setResolving] = React.useState(false)
  const [feedback, setFeedback] = React.useState<PendingFeedbackBanner | null>(
    null,
  )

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
  const loading =
    manualRefreshing ||
    (expanded && canListPending && settledFetchKey !== activeScopeKey)
  const showSkeleton = useDelayedLoading(loading && items.length === 0, 150)

  const invalidateSensitiveMemory = React.useCallback((reasonNotice?: string) => {
    abortControllerRef.current?.abort()
    abortControllerRef.current = null
    requestSeqRef.current += 1
    lastLoadedScopeKeyRef.current = ''
    setItems([])
    setAsOf('')
    setLoadError(null)
    setSettledFetchKey('')
    setSnapshotStale(false)
    setSnapshotVersion((prev) => prev + 1)
    if (!resolvingRef.current) {
      setResolveTarget((current) => {
        if (current && reasonNotice) {
          setFeedback({
            tone: 'warning',
            title: '原核验确认已作废',
            detail: reasonNotice,
          })
        }
        return null
      })
      setReasonDraft('')
    }
  }, [])

  const invalidateActiveConfirmForChange = React.useCallback(
    (detail: string) => {
      if (resolvingRef.current) return
      setResolveTarget((current) => {
        if (current) {
          setFeedback({
            tone: 'warning',
            title: '待核验快照已变动，原确认已取消',
            detail,
          })
          setReasonDraft('')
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

        // 防御性精确 taskId 复核：必须满足唯一目标且每条 taskId 精确匹配，否则立即拒显并清空令牌
        const exactId = scope.taskId.trim()
        if (
          exactId &&
          (res.items.length > 1 ||
            res.items.some((item) => item.taskId !== exactId))
        ) {
          setItems([])
          setTotal(0)
          setResolveTarget(null)
          setReasonDraft('')
          setLoadError({
            kind: 'server_error',
            code:
              res.items.length > 1
                ? 'task_id_not_unique'
                : 'task_id_mismatch',
            message:
              res.items.length > 1
                ? '精确任务 ID 查询返回了多条待核验记录（非唯一目标），已拒绝展示并清空条件令牌。'
                : '待核验查询返回了与目标任务 ID 不匹配的记录，已拒绝展示并清空条件令牌。',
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
        setLastKnownTotal(res.total)
        setAsOf(res.asOf)
        setHasLoadedOnce(true)
        setLoadError(null)
        setSnapshotStale(false)
        setSnapshotVersion((prev) => prev + 1)
        setSettledFetchKey(targetScopeKey)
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
    setItems([])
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
      expandAndScrollIntoView: () => {
        setExpanded(true)
        sectionRef.current?.scrollIntoView?.({
          behavior: 'smooth',
          block: 'start',
        })
      },
      focusTask: (rawTaskId: string) => {
        setExpanded(true)
        const check = validateTaskIdDraft(rawTaskId)
        if (!check.valid || check.isClear) {
          setTaskIdDraftError(
            check.valid ? '缺少有效的精确任务 ID，已阻断定位查询。' : check.error,
          )
          sectionRef.current?.scrollIntoView?.({
            behavior: 'smooth',
            block: 'start',
          })
          return
        }
        const exactTaskId = check.taskId
        setTaskIdDraft(exactTaskId)
        setTaskIdDraftError(null)
        setFeedback(null)
        setHandoffNotice(
          `已定位到待核验记录：${exactTaskId}（已自动清空旧渠道筛选并回到第 1 页）`,
        )

        if (
          expanded &&
          channel === 'all' &&
          appliedTaskId === exactTaskId &&
          page === 1
        ) {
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
          setChannel('all')
          setAppliedTaskId(exactTaskId)
          setPage(1)
        }

        sectionRef.current?.scrollIntoView?.({
          behavior: 'smooth',
          block: 'start',
        })
      },
    }),
    [
      appliedTaskId,
      channel,
      executeAsyncPendingFetch,
      expanded,
      invalidateActiveConfirmForChange,
      page,
      pageSize,
      resetRangeBeforeSwitch,
    ],
  )

  // 挂载标记与 pagehide / 卸载清理（销毁内存中的 resolutionToken、精确查询输入、提示、弹窗并中止在途写/读请求）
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
        setExpanded(false)
        setResolving(false)
        setManualRefreshing(false)
        setItems([])
        setTotal(0)
        setAsOf('')
        setLoadError(null)
        setSettledFetchKey('')
        setSnapshotStale(false)
        setSnapshotVersion((prev) => prev + 1)
        setTaskIdDraft('')
        setAppliedTaskId('')
        setTaskIdDraftError(null)
        setHandoffNotice(null)
        setFeedback(null)
        setResolveTarget(null)
        setReasonDraft('')
      }
    }
    window.addEventListener('pagehide', handlePageHide)
    return () => {
      mountedRef.current = false
      window.removeEventListener('pagehide', handlePageHide)
      abortControllerRef.current?.abort()
      abortControllerRef.current = null
      resolveAbortRef.current?.abort()
      resolveAbortRef.current = null
      resolvingRef.current = false
    }
  }, [])

  // 挂载时自动消费一次 pending_task 内存交接（StrictMode 下通过 ref 保证只消费一次；通过微任务更新状态避免同步级联）
  React.useEffect(() => {
    if (!authenticated || consumedInitialHandoffRef.current) return
    consumedInitialHandoffRef.current = true
    const handoff = consumeOpsHandoff('pending_task', sessionEpoch)
    if (!handoff) return
    queueMicrotask(() => {
      if (!mountedRef.current) return
      setExpanded(true)
      setChannel('all')
      setPage(1)
      setTaskIdDraft(handoff.taskId)
      setAppliedTaskId(handoff.taskId)
      setTaskIdDraftError(null)
      setHandoffNotice(
        `已从图片任务定位到待核验记录：${handoff.taskId}（已自动清空旧渠道筛选并回到第 1 页）`,
      )
    })
  }, [authenticated, sessionEpoch])

  // 展开状态下按当前查询范围触发只读加载（所有 setState 均在异步回调中完成）
  React.useEffect(() => {
    if (!expanded || !canListPending) {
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
    expanded,
    canListPending,
    channel,
    appliedTaskId,
    page,
    pageSize,
    executeAsyncPendingFetch,
  ])

  // 派生校验：确认弹窗打开期间一旦快照过期、版本变化或目标行失效，立即视作失效
  const activeConfirmStillValid = React.useMemo(() => {
    if (!resolveTarget) return false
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
  }, [items, resolveTarget, snapshotStale, snapshotVersion])

  const effectiveResolveTarget =
    resolveTarget && (resolving || activeConfirmStillValid)
      ? resolveTarget
      : null

  const handleToggleExpanded = () => {
    if (expanded) {
      setExpanded(false)
      invalidateSensitiveMemory()
    } else {
      setExpanded(true)
    }
  }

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
    if (nextTaskId === appliedTaskId && page === 1 && expanded) {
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
    if (nextSize !== 20 && nextSize !== 50 && nextSize !== 100) return
    writePendingVerificationsPageSizePreference(nextSize)
    setFeedback(null)
    resetRangeBeforeSwitch()
    setPageSize(nextSize)
    setPage(1)
  }

  const handleManualRefresh = async () => {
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
      !effectiveResolveTarget ||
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

    // 提交前二次复核快照一致性与令牌存在性，杜绝过期令牌提交
    if (
      snapshotStale ||
      effectiveResolveTarget.snapshotVersion !== snapshotVersion ||
      !effectiveResolveTarget.row.resolutionToken.trim()
    ) {
      setResolveTarget(null)
      setReasonDraft('')
      setFeedback({
        tone: 'warning',
        title: '原核验条件已失效',
        detail: '列表快照已过期，已取消本次提交，请刷新后重新核对最新行。',
      })
      return
    }

    const startEpoch = liveSession.sessionEpoch
    const frozenTarget = effectiveResolveTarget
    const trimmedReason = reasonDraft.trim().slice(0, PENDING_REASON_MAX_LENGTH)

    resolveAbortRef.current?.abort()
    const controller = new AbortController()
    resolveAbortRef.current = controller
    resolvingRef.current = true
    setResolving(true)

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
        setResolveTarget(null)
        setReasonDraft('')
        setItems([])
        setSnapshotVersion((prev) => prev + 1)
        setFeedback({
          tone: 'error',
          title: '裁决响应任务号不匹配',
          detail:
            '服务端返回的裁决摘要任务号与目标不一致，已丢弃旧令牌并正在只读重读最新待核验列表核实，切勿重复提交。',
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
        return
      }

      // 立即销毁旧令牌与确认态
      setResolveTarget(null)
      setReasonDraft('')
      setItems([])
      setSnapshotVersion((prev) => prev + 1)

      if (frozenTarget.action === 'confirm_failed') {
        const msg = `已对任务 ${frozenTarget.row.taskId} 提交「确认失败」裁决（闭合失败，不计成功），已刷新最新待核验列表核实状态。`
        setFeedback({
          tone: 'success',
          title: '已提交确认失败裁决',
          detail: msg,
        })
        toast.success('已提交「确认失败」裁决')
      } else {
        const msg = `已对任务 ${frozenTarget.row.taskId} 提交「允许重试」裁决：仅释放原幂等防重限制，不会立即自动重新生成图片。正在重读最新待核验列表。`
        setFeedback({
          tone: 'success',
          title: '已释放原幂等防重限制（允许重试）',
          detail: msg,
        })
        toast.success('已释放原幂等防重限制（不会自动重新生成图片）')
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
    } catch (err) {
      if (
        isAbortError(err) ||
        controller.signal.aborted ||
        !isSessionActiveFor(startEpoch)
      ) {
        return
      }
      const errInfo = toConsoleErrorInfo(err)
      // 404 / 409 / outcomeUnknown 或其他错误：立即作废旧确认与旧令牌，绝不自动重放，并只读重读列表
      setResolveTarget(null)
      setReasonDraft('')
      setItems([])
      setSnapshotVersion((prev) => prev + 1)

      if (errInfo.outcomeUnknown) {
        setFeedback({
          tone: 'warning',
          title: '裁决结果未知（已停止重放并重读列表）',
          detail: `${errInfo.message} 已丢弃旧令牌且不会自动重放，正在只读重读最新待核验列表以核实真实状态。`,
          code: errInfo.code,
        })
      } else if (errInfo.status === 409 || errInfo.kind === 'conflict') {
        setFeedback({
          tone: 'warning',
          title: '核验条件冲突或令牌已过期（409）',
          detail: `${errInfo.message} 已丢弃旧确认与旧令牌，不会自动重放；正在只读重读最新待核验列表。`,
          code: errInfo.code,
        })
      } else if (errInfo.status === 404 || errInfo.code === 'not_found') {
        setFeedback({
          tone: 'info',
          title: '目标待核验记录不存在（404）',
          detail:
            '该待核验记录可能已被后台恢复完成、已被其他操作裁决或不存在。已丢弃旧令牌并正在刷新列表核对。',
          code: errInfo.code,
        })
      } else {
        setFeedback({
          tone: 'error',
          title: '裁决提交失败',
          detail: `${errInfo.message} 已丢弃旧令牌且不会自动重放，正在只读重读最新待核验列表。`,
          code: errInfo.code,
        })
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

  const handleCopyTaskId = async (taskId: string) => {
    const ok = await copyTextToClipboard(taskId)
    if (ok) {
      toast.success(`已复制任务 ID：${taskId}`)
    } else {
      toast.error('复制失败，请手动选中复制任务 ID')
    }
  }

  const renderActionButtons = (row: PendingVerificationListItem) => {
    const hasToken = row.resolutionToken.trim().length > 0
    const isOrphanDedup = row.source === 'dedup_fact'
    const resolveDisabled =
      !canResolveWrite || !hasToken || snapshotStale || resolving || loading

    return (
      <div className="flex flex-wrap items-center gap-1.5">
        {isOrphanDedup ? (
          <Button
            variant="outline"
            size="sm"
            disabled
            title="孤立防重事实没有可见任务详情"
            className="h-7 px-2 text-[11.5px]"
          >
            <FileSearch className="size-3.5" aria-hidden="true" />
            <span>无可见任务详情</span>
          </Button>
        ) : (
          <Button
            variant="outline"
            size="sm"
            disabled={!onOpenTaskDetail}
            onClick={() => onOpenTaskDetail?.(row.taskId)}
            className="h-7 px-2 text-[11.5px]"
          >
            <Eye className="size-3.5" aria-hidden="true" />
            <span>查看任务详情</span>
          </Button>
        )}

        <Button
          variant="destructive"
          size="sm"
          disabled={resolveDisabled}
          onClick={() => handleOpenResolveConfirm(row, 'confirm_failed')}
          aria-label={`确认失败 ${row.taskId}`}
          className="h-7 px-2 text-[11.5px]"
        >
          <XCircle className="size-3.5" aria-hidden="true" />
          <span>确认失败</span>
        </Button>

        <Button
          variant="secondary"
          size="sm"
          disabled={resolveDisabled}
          onClick={() => handleOpenResolveConfirm(row, 'allow_retry')}
          aria-label={`允许重试 ${row.taskId}`}
          className="h-7 px-2 text-[11.5px]"
        >
          <RotateCcw className="size-3.5" aria-hidden="true" />
          <span>允许重试</span>
        </Button>
      </div>
    )
  }

  return (
    <section
      ref={sectionRef}
      aria-label="待核验条件裁决工作区"
      data-testid="pending-verifications-workspace"
      className="overflow-hidden rounded-xl border border-[var(--border)] bg-[var(--card)] shadow-[var(--shadow-sm)]"
    >
      {/* 独立折叠/展开头部 */}
      <div className="flex flex-wrap items-center justify-between gap-2 px-4 py-3">
        <button
          type="button"
          aria-expanded={expanded}
          aria-controls="pending-verifications-panel"
          onClick={handleToggleExpanded}
          className="flex min-w-0 flex-1 cursor-pointer items-center gap-2 text-left"
        >
          {expanded ? (
            <ChevronDown
              className="size-4 shrink-0 text-[var(--muted-foreground)]"
              aria-hidden="true"
            />
          ) : (
            <ChevronRight
              className="size-4 shrink-0 text-[var(--muted-foreground)]"
              aria-hidden="true"
            />
          )}
          <ShieldAlert
            className="size-4 shrink-0 text-[var(--status-limited)]"
            aria-hidden="true"
          />
          <div className="min-w-0">
            <div className="flex flex-wrap items-center gap-2">
              <h2 className="text-[14px] font-semibold tracking-[-0.01em] text-[var(--foreground)]">
                待核验条件裁决工作区
              </h2>
              <Badge
                variant={
                  lastKnownTotal !== null && lastKnownTotal > 0
                    ? 'limited'
                    : 'neutral'
                }
                data-testid="pending-verifications-count-badge"
                className="num-tabular"
              >
                {lastKnownTotal !== null
                  ? `待核验 ${lastKnownTotal} 条`
                  : '按需展开核查'}
              </Badge>
              <Badge variant="neutral">仅开放确认失败 / 允许重试</Badge>
            </div>
            <p className="mt-0.5 text-[12px] text-[var(--muted-foreground)]">
              独立于单图诊断表单：用于核查受理不明或恢复未决记录（含图片任务与孤立防重事实），核验条件令牌仅驻留当前页面内存且不展示。
            </p>
          </div>
        </button>

        <div className="flex shrink-0 items-center gap-1.5">
          <Button
            variant="outline"
            size="sm"
            onClick={handleToggleExpanded}
            className="h-8 px-2.5 text-[12px]"
          >
            {expanded ? '收起工作区' : '展开待核验工作区'}
          </Button>
        </div>
      </div>

      {expanded && (
        <div
          id="pending-verifications-panel"
          className="border-t border-[var(--border)]"
        >
          {/* DawmUI 卡片内扁平工具栏条（细线分隔，左筛选 + 28px 独立 StatPills，右刷新） */}
          <div
            role="region"
            aria-label="待核验筛选与工具栏"
            className="flex flex-col gap-2 border-b border-[var(--border)] px-4 py-3"
          >
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex min-w-0 flex-1 flex-wrap items-center gap-2">
                <form
                  onSubmit={handleApplyTaskId}
                  className="flex min-w-0 flex-1 items-center gap-1.5 sm:flex-initial"
                >
                  <div className="relative min-w-[180px] flex-1 sm:w-[260px] sm:flex-initial">
                    <Search
                      className="pointer-events-none absolute left-2.5 top-1/2 size-3.5 -translate-y-1/2 text-[var(--muted-foreground)]"
                      aria-hidden="true"
                    />
                    <Input
                      value={taskIdDraft}
                      disabled={loading || resolving}
                      aria-label="精确任务 ID 筛选"
                      aria-invalid={taskIdDraftError !== null}
                      placeholder="精确任务号（区分大小写）"
                      spellCheck={false}
                      autoComplete="off"
                      onChange={(event) => {
                        setTaskIdDraft(event.target.value)
                        if (taskIdDraftError) setTaskIdDraftError(null)
                      }}
                      className={cn(
                        'h-8 pl-8 pr-7 text-[12px] placeholder:font-sans',
                        taskIdDraft && 'font-mono-tech',
                        taskIdDraftError && 'border-[var(--status-abnormal)]',
                      )}
                    />
                    {(taskIdDraft || appliedTaskId) && (
                      <button
                        type="button"
                        disabled={loading || resolving}
                        aria-label="清除精确任务 ID"
                        onClick={handleClearTaskId}
                        className="absolute right-1 top-1/2 inline-flex size-6 -translate-y-1/2 cursor-pointer items-center justify-center rounded-md text-[var(--muted-foreground)] hover:bg-[var(--hover)] hover:text-[var(--foreground)] disabled:cursor-not-allowed disabled:opacity-50"
                      >
                        <X className="size-3.5" aria-hidden="true" />
                      </button>
                    )}
                  </div>

                  <Button
                    type="submit"
                    variant="secondary"
                    size="sm"
                    disabled={loading || resolving}
                    className="h-8 shrink-0 px-2.5 text-[12px]"
                  >
                    查询
                  </Button>
                </form>

                <div className="w-[128px] shrink-0">
                  <Select
                    value={channel}
                    disabled={loading || resolving}
                    onValueChange={handleChannelChange}
                  >
                    <SelectTrigger
                      aria-label="待核验渠道筛选"
                      className="h-8 text-[12.5px]"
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

                <div className="size-8 shrink-0">
                  {hasActiveFilters && (
                    <Tooltip>
                      <TooltipTrigger asChild>
                        <Button
                          type="button"
                          variant="ghost"
                          size="icon-sm"
                          disabled={loading || resolving}
                          aria-label="清除全部筛选"
                          onClick={handleResetAllFilters}
                          className="size-8 text-[var(--primary-text)] hover:bg-[var(--primary-soft)] hover:text-[var(--primary-text)]"
                        >
                          <FunnelX className="size-4" aria-hidden="true" />
                        </Button>
                      </TooltipTrigger>
                      <TooltipContent side="bottom">
                        清除全部筛选
                      </TooltipContent>
                    </Tooltip>
                  )}
                </div>
              </div>

              <div className="flex shrink-0 items-center gap-1.5">
                <RefreshButton
                  label="刷新待核验列表"
                  disabled={!authenticated || loading || resolving}
                  onRefresh={handleManualRefresh}
                />
              </div>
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
                className="flex flex-wrap items-center gap-2"
              >
                {hasLoadedOnce ? (
                  <>
                    <StatPills
                      items={[
                        {
                          id: 'pending-total',
                          label: '待核验',
                          value: total,
                          tone: 'primary',
                        },
                      ]}
                      ariaLabel="待核验数量统计"
                    />
                    {asOf && (
                      <span className="inline-flex h-7 items-center rounded-full border border-[var(--border)] bg-[var(--elevated)]/70 px-2.5 text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                        快照 {formatUtc8ShortTime(asOf)}
                      </span>
                    )}
                  </>
                ) : (
                  <span className="inline-flex h-7 items-center rounded-full border border-[var(--border)] bg-[var(--card)] px-3 text-[12px] text-[var(--muted-foreground)]">
                    待核验加载中…
                  </span>
                )}
              </div>

              {snapshotStale && (
                <Badge variant="limited">快照已陈旧 · 请刷新后再裁决</Badge>
              )}
            </div>
          </div>

          {/* 跨页一次性交接提示 / 裁决反馈 / 列表读取错误 */}
          {(handoffNotice || feedback || loadError) && (
            <div className="space-y-2 border-b border-[var(--border)] px-4 py-3">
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
                    'flex items-start justify-between gap-2 rounded-lg border px-3 py-2.5 text-[12.5px]',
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
                        aria-hidden="true"
                      />
                    ) : feedback.tone === 'error' ? (
                      <AlertCircle
                        className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
                        aria-hidden="true"
                      />
                    ) : (
                      <AlertTriangle
                        className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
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
                    </div>
                  </div>
                  <Button
                    variant="ghost"
                    size="icon-sm"
                    aria-label="关闭提示"
                    onClick={() => setFeedback(null)}
                    className="size-6 shrink-0"
                  >
                    <X className="size-3.5" aria-hidden="true" />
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
                      aria-hidden="true"
                    />
                    <span>
                      待核验列表读取失败：{loadError.message}
                      {loadError.code ? `（${loadError.code}）` : ''}
                      {snapshotStale && items.length > 0
                        ? '；当前展示的旧列表已锁定裁决操作，请刷新成功后再处理。'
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

          {/* 延迟局部骨架 */}
          {showSkeleton ? (
            <div
              aria-label="正在加载待核验列表"
              className="space-y-2 px-4 py-4"
            >
              {[0, 1, 2].map((idx) => (
                <div
                  key={idx}
                  className="h-12 animate-pulse rounded-lg bg-[var(--skeleton-base)]"
                />
              ))}
            </div>
          ) : items.length === 0 && hasLoadedOnce && !loading ? (
            <div
              data-testid="pending-verifications-empty"
              className="px-4 py-8 text-center text-[12.5px] text-[var(--muted-foreground)]"
            >
              {appliedTaskId
                ? '未找到匹配的待核验记录（可能已恢复完成、已裁决或不存在）'
                : '当前筛选条件下没有待人工核验的记录。'}
            </div>
          ) : items.length > 0 ? (
            isMobile ? (
              /* 移动端/矮视口卡片流，零横向溢出 */
              <div className="divide-y divide-[var(--border)]">
                {items.map((row) => {
                  const hasToken = row.resolutionToken.trim().length > 0
                  const isOrphanDedup = row.source === 'dedup_fact'
                  return (
                    <article
                      key={`${row.source}:${row.taskId}`}
                      data-testid={`pending-row-${row.taskId}`}
                      className="space-y-2.5 p-4"
                    >
                      <div className="flex items-start justify-between gap-2">
                        <div className="min-w-0 space-y-1">
                          <div className="flex flex-wrap items-center gap-1.5">
                            <code className="font-mono-tech break-all text-[12px] font-semibold text-[var(--foreground)]">
                              {row.taskId}
                            </code>
                            <Button
                              variant="ghost"
                              size="icon-sm"
                              aria-label={`复制任务 ID ${row.taskId}`}
                              onClick={() => void handleCopyTaskId(row.taskId)}
                              className="size-6"
                            >
                              <Copy className="size-3" aria-hidden="true" />
                            </Button>
                          </div>
                          <div className="flex flex-wrap items-center gap-1.5">
                            <Badge
                              variant={isOrphanDedup ? 'limited' : 'info'}
                            >
                              {formatPendingSourceLabel(row.source)}
                            </Badge>
                            <Badge variant="neutral">
                              {formatLineDisplayName(row.channelId, row.lineId)}
                            </Badge>
                            <Badge
                              variant="neutral"
                              className={cn(row.model && 'font-mono-tech')}
                            >
                              {row.model || '—'}
                            </Badge>
                          </div>
                        </div>
                      </div>

                      {isOrphanDedup && (
                        <p className="text-[11.5px] text-[var(--status-limited)]">
                          孤立防重事实（无可见任务详情）
                        </p>
                      )}

                      <dl className="grid grid-cols-2 gap-x-3 gap-y-1 text-[11.5px]">
                        <div>
                          <dt className="text-[var(--muted-foreground)]">
                            状态 / 恢复
                          </dt>
                          <dd className="font-medium text-[var(--foreground)]">
                            {row.status} ·{' '}
                            {formatRecoveryStateLabel(row.recoveryState)}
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
                            {row.callerLabel || row.callerKind || '—'} ·{' '}
                            {row.accountAlias || '—'}
                          </dd>
                        </div>
                        <div>
                          <dt className="text-[var(--muted-foreground)]">
                            错误码 / 耗时
                          </dt>
                          <dd className="num-tabular text-[var(--foreground)]">
                            <span
                              className={cn(row.errorCode && 'font-mono-tech')}
                            >
                              {row.errorCode || '—'}
                            </span>{' '}
                            · {formatElapsedMs(row.elapsedMs)}
                          </dd>
                        </div>
                      </dl>

                      {!hasToken && (
                        <p className="text-[11.5px] text-[var(--status-limited)]">
                          当前行缺少有效核验条件令牌，请刷新列表后再裁决。
                        </p>
                      )}

                      <div className="border-t border-[var(--border)] pt-2">
                        {renderActionButtons(row)}
                      </div>
                    </article>
                  )
                })}
              </div>
            ) : (
              /* 桌面端紧凑表格（卡片内齐平，无内嵌边框盒） */
              <div className="console-scroll overflow-x-auto">
                <table className="w-full border-collapse text-left text-[12.5px]">
                  <thead className="border-b border-[var(--border)] bg-[var(--elevated)]/70 text-[11.5px] font-medium text-[var(--muted-foreground)]">
                    <tr>
                      <th className="px-3 py-2 whitespace-nowrap">
                        任务 ID / 来源
                      </th>
                      <th className="px-3 py-2 whitespace-nowrap">
                        渠道 / 模型
                      </th>
                      <th className="px-3 py-2 whitespace-nowrap">
                        调用方 / 状态
                      </th>
                      <th className="px-3 py-2 whitespace-nowrap">
                        错误与耗时
                      </th>
                      <th className="px-3 py-2 whitespace-nowrap">创建时间</th>
                      <th className="px-3 py-2 text-right whitespace-nowrap">
                        核查与条件裁决
                      </th>
                    </tr>
                  </thead>
                  <tbody className="divide-y divide-[var(--border)] bg-[var(--card)]">
                    {items.map((row) => {
                      const hasToken = row.resolutionToken.trim().length > 0
                      const isOrphanDedup = row.source === 'dedup_fact'
                      return (
                        <tr
                          key={`${row.source}:${row.taskId}`}
                          data-testid={`pending-row-${row.taskId}`}
                          className="transition-colors hover:bg-[var(--hover)]"
                        >
                          <td className="px-3 py-2.5 align-top">
                            <div className="flex items-center gap-1">
                              <code className="font-mono-tech max-w-[220px] truncate text-[12px] font-medium text-[var(--foreground)]">
                                {row.taskId}
                              </code>
                              <Button
                                variant="ghost"
                                size="icon-sm"
                                aria-label={`复制任务 ID ${row.taskId}`}
                                onClick={() =>
                                  void handleCopyTaskId(row.taskId)
                                }
                                className="size-6 shrink-0"
                              >
                                <Copy className="size-3" aria-hidden="true" />
                              </Button>
                            </div>
                            <div className="mt-1 flex flex-wrap items-center gap-1.5">
                              <Badge
                                variant={isOrphanDedup ? 'limited' : 'info'}
                              >
                                {formatPendingSourceLabel(row.source)}
                              </Badge>
                              {isOrphanDedup && (
                                <span className="text-[11px] text-[var(--status-limited)]">
                                  孤立防重事实（无可见任务详情）
                                </span>
                              )}
                            </div>
                          </td>

                          <td className="px-3 py-2.5 align-top">
                            <div className="font-medium text-[var(--foreground)]">
                              {formatLineDisplayName(row.channelId, row.lineId)}
                            </div>
                            <div className="mt-0.5 text-[11.5px] text-[var(--muted-foreground)]">
                              <span
                                className={cn(row.model && 'font-mono-tech')}
                              >
                                {row.model || '—'}
                              </span>
                              {' · '}
                              <span
                                className={cn(
                                  row.operation && 'font-mono-tech',
                                )}
                              >
                                {row.operation || '—'}
                              </span>
                            </div>
                          </td>

                          <td className="px-3 py-2.5 align-top">
                            <div className="text-[var(--foreground)]">
                              {row.callerLabel || row.callerKind || '—'}
                            </div>
                            <div className="mt-0.5 flex flex-wrap items-center gap-1 text-[11.5px] text-[var(--muted-foreground)]">
                              <span>{row.status}</span>
                              <span>·</span>
                              <span>
                                {formatRecoveryStateLabel(row.recoveryState)}
                              </span>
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
                              {formatElapsedMs(row.elapsedMs)}
                              {row.accountAlias ? ` · ${row.accountAlias}` : ''}
                            </div>
                            {!hasToken && (
                              <div className="mt-0.5 text-[11px] text-[var(--status-limited)]">
                                缺少有效条件令牌，请刷新
                              </div>
                            )}
                          </td>

                          <td className="px-3 py-2.5 align-top whitespace-nowrap num-tabular text-[11.5px] text-[var(--muted-foreground)]">
                            {formatUnixSecondsUtc8(row.createdAt)}
                          </td>

                          <td className="px-3 py-2.5 align-top text-right">
                            <div className="inline-flex justify-end">
                              {renderActionButtons(row)}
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

          {/* 独立分页条（20 / 50 / 100，默认 50；bleed=false 齐平内嵌卡片底部） */}
          {(hasLoadedOnce || items.length > 0) && (
            <DataTablePagination
              page={page}
              pageSize={pageSize}
              total={total}
              itemCount={items.length}
              pageSizes={ALLOWED_PENDING_VERIFICATIONS_PAGE_SIZES}
              disabled={loading || resolving}
              bleed={false}
              ariaLabel="待核验列表分页"
              navAriaLabel="待核验分页导航"
              onPageChange={handlePageChange}
              onPageSizeChange={handlePageSizeChange}
              className="px-4 py-2.5"
            />
          )}
        </div>
      )}

      {/* 条件裁决二次确认弹窗（严禁展示 resolutionToken，严禁提供确认成功或补图） */}
      <ConfirmActionDialog
        open={effectiveResolveTarget !== null}
        onOpenChange={(nextOpen) => {
          if (!nextOpen && !resolving) {
            setResolveTarget(null)
            setReasonDraft('')
          }
        }}
        title={
          effectiveResolveTarget?.action === 'confirm_failed'
            ? '二次确认：标记为确认失败'
            : '二次确认：允许重试'
        }
        description={
          effectiveResolveTarget?.action === 'confirm_failed'
            ? '将基于当前最新列表快照提交条件裁决，把该待核验记录闭合为失败状态且不计入成功计量。'
            : '将基于当前最新列表快照提交条件裁决，仅释放该任务的原幂等防重限制，不会立即自动重新生成图片。'
        }
        summaryItems={
          effectiveResolveTarget
            ? [
                {
                  label: '目标任务 ID',
                  value: effectiveResolveTarget.row.taskId,
                },
                {
                  label: '记录来源',
                  value: formatPendingSourceLabel(
                    effectiveResolveTarget.row.source,
                  ),
                  tone:
                    effectiveResolveTarget.row.source === 'dedup_fact'
                      ? 'warning'
                      : 'default',
                },
                {
                  label: '渠道与线路',
                  value: formatLineDisplayName(
                    effectiveResolveTarget.row.channelId,
                    effectiveResolveTarget.row.lineId,
                  ),
                },
                {
                  label: '模型',
                  value: effectiveResolveTarget.row.model || '—',
                },
                {
                  label: '当前状态',
                  value: `${effectiveResolveTarget.row.status}（${formatRecoveryStateLabel(effectiveResolveTarget.row.recoveryState)}）`,
                  tone: 'warning',
                },
                {
                  label: '裁决动作',
                  value:
                    effectiveResolveTarget.action === 'confirm_failed'
                      ? 'confirm_failed · 闭合失败且不计成功'
                      : 'allow_retry · 仅释放幂等防重限制（不自动重生）',
                  tone:
                    effectiveResolveTarget.action === 'confirm_failed'
                      ? 'danger'
                      : 'warning',
                },
              ]
            : []
        }
        warningNote={
          effectiveResolveTarget?.action === 'confirm_failed'
            ? '该操作将闭合失败状态且不计入成功统计，也不会自动重新生成图片；若后台检测到任务仍在途、已结算或已存图，服务端将返回 409 拒绝本次裁决。'
            : '请注意：「允许重试」仅释放原幂等防重限制，不会立即自动重新生成图片或补账。请确认上游确实未产出成功结果后再确认。'
        }
        confirmVariant={
          effectiveResolveTarget?.action === 'confirm_failed'
            ? 'destructive'
            : 'primary'
        }
        confirmLabel={
          effectiveResolveTarget?.action === 'confirm_failed'
            ? '确认闭合为失败'
            : '确认释放幂等限制'
        }
        submittingLabel="正在提交裁决…"
        submitting={resolving}
        confirmDisabled={!activeConfirmStillValid}
        onConfirm={handleConfirmResolve}
      >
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
            className="w-full rounded-lg border border-[var(--border)] bg-[var(--card)] px-3 py-2 text-[12.5px] text-[var(--foreground)] placeholder:text-[var(--muted-foreground)] transition-colors hover:border-[var(--border-strong)] focus-visible:border-[var(--focus-ring)] focus-visible:outline-2 focus-visible:outline-[var(--focus-ring)] focus-visible:outline-offset-0 disabled:cursor-not-allowed disabled:opacity-50"
          />
        </div>
      </ConfirmActionDialog>
    </section>
  )
})
