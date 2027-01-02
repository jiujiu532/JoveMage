import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  AlertTriangle,
  ArrowLeft,
  CheckCircle2,
  ClipboardList,
  ExternalLink,
  Info,
  Layers,
  Loader2,
  PauseCircle,
  RotateCcw,
  ShieldAlert,
  UploadCloud,
  X,
} from 'lucide-react'
import { toast } from 'sonner'
import type {
  ImageStorageNodeItem,
  MediaSyncJobItem,
  MediaSyncJobSourceKind,
  MediaSyncJobsListResult,
  StorageSyncHistoryResult,
  StorageSyncRetryResult,
  StorageSyncStatusSnapshot,
} from '@/contracts/console'
import { isAbortError } from '@/api/http'
import {
  containsEmbeddedCredential,
  looksLikeCredentialString,
} from '@/api/schemas'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import { useDelayedLoading } from '@/hooks/useDelayedLoading'
import { useIsMobileViewport } from '@/hooks/useMediaQuery'
import { onForcedNavigationBypass } from '@/hooks/useUnsavedGuard'
import {
  canTriggerConsoleHandoff,
  consumeConsoleHandoff,
  hasPendingReturnSnapshot,
  peekConsoleHandoffTargetPath,
  publishConsoleHandoff,
  saveConsoleReturnSnapshot,
  useConsoleReturnRestore,
} from '@/lib/consoleHandoff'
import { formatReplicaDateTime } from '@/lib/mediaReplica'
import {
  ALLOWED_STORAGE_SYNC_JOBS_PAGE_SIZES,
  DEFAULT_STORAGE_SYNC_JOBS_PAGE_SIZE,
  parseStorageSyncJobsPageSize,
  writeStorageSyncJobsPageSizePreference,
  type StorageSyncJobsPageSize,
} from '@/lib/preferences'
import {
  buildStorageSyncUrlSearch,
  resolveNormalizedStorageSyncSearch,
  type StorageSyncUrlSearch,
  type StorageSyncUrlSourceKind,
  type StorageSyncUrlStatus,
} from '@/lib/routes'
import { cn } from '@/lib/utils'
import { ClearFiltersButton } from '@/components/console/ClearFiltersButton'
import { ConfirmActionDialog } from '@/components/console/ConfirmActionDialog'
import { DataTablePagination } from '@/components/console/DataTablePagination'
import { EmptyState } from '@/components/console/EmptyState'
import { ExpandableSearchInput } from '@/components/console/ExpandableSearchInput'
import { RefreshIconButton } from '@/components/console/RefreshIconButton'
import { StatPills, type StatPillItem } from '@/components/console/StatPills'
import { Badge } from '@/components/ui/badge'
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
import {
  classifyStorageError,
  formatSyncJobStatusLabel,
  formatSyncSourceKindLabel,
  syncJobStatusBadgeVariant,
} from './storageHelpers'

export interface StorageSyncPageProps {
  urlSearch: StorageSyncUrlSearch
  onUpdateUrlSearch: (
    next: StorageSyncUrlSearch,
    options?: { replace?: boolean },
  ) => void
  /** J09 返回来源图库 */
  onReturnToGallery?: () => void
  /** J10 跳转任务日志 */
  onOpenOperationInTaskLogs?: () => void
  /** 跳转节点配置（如启用已停用节点） */
  onNavigateToNodes?: () => void
}

interface ActiveJ09Focus {
  readonly epoch: number
  readonly rel?: string
  readonly nodeId?: string
  readonly taskId?: string
}

type SyncConfirmIntent =
  | { readonly kind: 'history' }
  | {
      readonly kind: 'retry_all'
      readonly failedCount: number
      readonly pausedCount: number
    }

interface SyncWriteAlertState {
  readonly kind: 'outcome_unknown' | 'maintenance'
  readonly actionLabel: string
  readonly message: string
}

interface PendingSyncReturnTarget {
  readonly epoch: number
  readonly status: StorageSyncUrlStatus | 'all'
  readonly nodeId: string
  readonly sourceKind: StorageSyncUrlSourceKind | 'all'
  readonly page: number
  readonly pageSize: StorageSyncJobsPageSize
}

const SEARCH_DEBOUNCE_MS = 200
const POLL_INTERVAL_MS = 5000
const ALL_BATCHES_VALUE = '__all_batches__'
const EMPTY_SYNC_ITEMS: readonly MediaSyncJobItem[] = []

const SYNC_STATUS_OPTIONS: readonly {
  readonly value: StorageSyncUrlStatus | 'all'
  readonly label: string
}[] = [
  { value: 'all', label: '全部状态' },
  { value: 'failed', label: '失败' },
  { value: 'paused_node_disabled', label: '节点已停用暂停' },
  { value: 'pending', label: '等待同步' },
  { value: 'running', label: '执行中' },
  { value: 'cleanup_staging', label: '暂存清理' },
  { value: 'succeeded', label: '已成功' },
]

const SYNC_SOURCE_KIND_OPTIONS: readonly {
  readonly value: StorageSyncUrlSourceKind | 'all'
  readonly label: string
}[] = [
  { value: 'all', label: '全部来源' },
  { value: 'local', label: '双存储本地' },
  { value: 'staging', label: '暂存补传' },
]

function serializeSyncUrlSig(search: StorageSyncUrlSearch): string {
  return [
    search.status ?? '',
    search.node_id ?? '',
    search.source_kind ?? '',
    search.page ?? '',
    search.page_size ?? '',
  ].join('|')
}

function isRetryableJob(item: MediaSyncJobItem): boolean {
  return item.status === 'failed' && item.jobId.trim().length > 0
}

/**
 * 存储管理子页 2：同步队列（`/storage/sync`）。
 * - 完整分页队列（50/100/200），突破旧 50 条截断；
 * - 跨批 `batches` 汇总与单批筛选、精确 `rel`+`node_id` 消费 J09、历史补传/重试后提供 J10 跳转 `/task-logs`；
 * - `paused_node_disabled` 独立呈现且绝不计入成功、绝不可误勾选重试；空选严格禁止扩大为全量重试；
 * - URL 仅存白名单参数（`status`/`node_id`/`source_kind`/`page`/`page_size`），`rel`/`batch_id`/`q` 严格驻留内存。
 */
export function StorageSyncPage({
  urlSearch,
  onUpdateUrlSearch,
  onReturnToGallery,
  onOpenOperationInTaskLogs,
  onNavigateToNodes,
}: StorageSyncPageProps) {
  const { auth, dataSource } = useConsoleServices()
  const session = useAuthSession()
  const isMobile = useIsMobileViewport()

  const statusFilter: StorageSyncUrlStatus | 'all' = urlSearch.status ?? 'all'
  const nodeIdFilter = urlSearch.node_id ?? 'all'
  const sourceKindFilter: StorageSyncUrlSourceKind | 'all' =
    urlSearch.source_kind ?? 'all'
  const page = urlSearch.page ?? 1
  const normalizedRes = resolveNormalizedStorageSyncSearch(urlSearch)
  const pageSize: StorageSyncJobsPageSize =
    parseStorageSyncJobsPageSize(urlSearch.page_size) ??
    normalizedRes.normalized.page_size ??
    DEFAULT_STORAGE_SYNC_JOBS_PAGE_SIZE

  const urlSig = serializeSyncUrlSig(urlSearch)

  // 纯内存状态（绝不入 URL）：batchId、搜索词（200ms 防抖）、J09 精确 rel 定位
  const [batchFilter, setBatchFilter] = useState<string>(ALL_BATCHES_VALUE)
  const [searchInput, setSearchInput] = useState('')
  const [committedSearch, setCommittedSearch] = useState('')
  const [credentialSearchBlocked, setCredentialSearchBlocked] = useState(false)
  const [j09Focus, setJ09Focus] = useState<ActiveJ09Focus | null>(null)
  const [handoffSettledEpoch, setHandoffSettledEpoch] = useState<number | null>(
    null,
  )

  // 数据读状态
  const [jobsData, setJobsData] = useState<MediaSyncJobsListResult | null>(null)
  const [jobsDataScopeKey, setJobsDataScopeKey] = useState('')
  const [jobsLoading, setJobsLoading] = useState(false)
  const [jobsError, setJobsError] = useState('')

  const [syncStatus, setSyncStatus] =
    useState<StorageSyncStatusSnapshot | null>(null)
  const [statusError, setStatusError] = useState('')

  const [storageNodes, setStorageNodes] = useState<ImageStorageNodeItem[]>([])
  const [defaultNodeId, setDefaultNodeId] = useState('')
  const [maintenanceMode, setMaintenanceMode] = useState(false)

  // 勾选重试与动作结果状态
  const [selectedJobIds, setSelectedJobIds] = useState<string[]>([])
  const [retryingJobId, setRetryingJobId] = useState('')
  const [bulkRetrying, setBulkRetrying] = useState(false)
  const [historySubmitting, setHistorySubmitting] = useState(false)
  const [confirmIntent, setConfirmIntent] = useState<SyncConfirmIntent | null>(
    null,
  )
  const [historyNodeId, setHistoryNodeId] = useState('')

  const [lastHistoryResult, setLastHistoryResult] =
    useState<StorageSyncHistoryResult | null>(null)
  const [lastRetryResult, setLastRetryResult] = useState<{
    readonly modeLabel: string
    readonly result: StorageSyncRetryResult
  } | null>(null)
  const [syncWriteAlert, setSyncWriteAlert] =
    useState<SyncWriteAlertState | null>(null)
  const [pendingReturnTarget, setPendingReturnTarget] =
    useState<PendingSyncReturnTarget | null>(null)

  const mountedRef = useRef(true)
  const sessionEpochRef = useRef(session.sessionEpoch)
  const jobsReqSeqRef = useRef(0)
  const jobsAbortRef = useRef<AbortController | null>(null)
  const statusAbortRef = useRef<AbortController | null>(null)
  const nodesAbortRef = useRef<AbortController | null>(null)
  const writeAbortRef = useRef<AbortController | null>(null)
  const pollTimerRef = useRef<number | null>(null)
  const searchTimerRef = useRef<number | null>(null)
  const searchInputRef = useRef<HTMLInputElement | null>(null)
  const isComposingRef = useRef(false)
  const lastLoadedScopeKeyRef = useRef('')
  const lastNormalizedSigRef = useRef<string | null>(null)

  useEffect(() => {
    sessionEpochRef.current = session.sessionEpoch
  }, [session.sessionEpoch])

  // 1. 首次裸进规范化 page_size（若存在待恢复的同会话返回快照则让位，避免竞态覆写返回页码/筛选）
  useEffect(() => {
    if (urlSearch.page_size !== undefined) {
      lastNormalizedSigRef.current = null
      return
    }
    if (
      hasPendingReturnSnapshot('/storage/sync', {
        sessionEpoch: session.sessionEpoch,
      })
    ) {
      return
    }
    const sig = `${urlSearch.status ?? ''}|${urlSearch.node_id ?? ''}|${urlSearch.source_kind ?? ''}|${urlSearch.page ?? ''}`
    if (lastNormalizedSigRef.current === sig) return
    const { normalized, needsReplace } =
      resolveNormalizedStorageSyncSearch(urlSearch)
    if (needsReplace) {
      lastNormalizedSigRef.current = sig
      onUpdateUrlSearch(normalized, { replace: true })
    }
  }, [urlSearch, onUpdateUrlSearch, session.sessionEpoch])

  // 2. 消费 J09 跨页交接（StrictMode 安全微任务消费；rel 绝不写进 URL！）
  useEffect(() => {
    if (!session.authenticated) return
    let cancelled = false
    const currentEpoch = session.sessionEpoch
    void Promise.resolve().then(() => {
      if (cancelled || !mountedRef.current) return
      const consumed = consumeConsoleHandoff(['J09'], {
        sessionEpoch: currentEpoch,
      })
      setHandoffSettledEpoch(currentEpoch)
      if (!consumed) return
      const payload = consumed.payload
      setJ09Focus({
        epoch: currentEpoch,
        ...(payload.rel ? { rel: payload.rel } : {}),
        ...(payload.nodeId ? { nodeId: payload.nodeId } : {}),
        ...(payload.taskId ? { taskId: payload.taskId } : {}),
      })
      if (payload.nodeId && payload.nodeId !== urlSearch.node_id) {
        onUpdateUrlSearch(
          buildStorageSyncUrlSearch({
            status: statusFilter,
            nodeId: payload.nodeId,
            sourceKind: sourceKindFilter,
            page: 1,
            pageSize,
          }),
          { replace: true },
        )
      }
    })
    return () => {
      cancelled = true
    }
  }, [
    session.authenticated,
    session.sessionEpoch,
    onUpdateUrlSearch,
    pageSize,
    sourceKindFilter,
    statusFilter,
    urlSearch.node_id,
  ])

  const needsHandoffSettle =
    session.authenticated &&
    handoffSettledEpoch !== session.sessionEpoch &&
    peekConsoleHandoffTargetPath() === '/storage/sync'

  const activeJ09 =
    session.authenticated && j09Focus?.epoch === session.sessionEpoch
      ? j09Focus
      : null
  const activeJ09Rel = activeJ09?.rel ?? ''

  const effectiveNodeFilter =
    nodeIdFilter !== 'all'
      ? nodeIdFilter
      : (activeJ09?.nodeId ?? 'all')

  const scopeKey = useMemo(
    () =>
      [
        session.sessionEpoch,
        statusFilter,
        effectiveNodeFilter,
        batchFilter,
        sourceKindFilter,
        activeJ09Rel,
        committedSearch.trim(),
        page,
        pageSize,
      ].join('|'),
    [
      session.sessionEpoch,
      statusFilter,
      effectiveNodeFilter,
      batchFilter,
      sourceKindFilter,
      activeJ09Rel,
      committedSearch,
      page,
      pageSize,
    ],
  )

  const activeReturnTarget =
    pendingReturnTarget && pendingReturnTarget.epoch === session.sessionEpoch
      ? pendingReturnTarget
      : null
  const maxAvailableSyncPageForReturn = jobsData
    ? Math.max(1, Math.ceil(jobsData.total / Math.max(1, pageSize)))
    : null
  const isCurrentSyncPageOutOfBounds =
    maxAvailableSyncPageForReturn !== null &&
    page > maxAvailableSyncPageForReturn
  const syncReturnPageMatched =
    !activeReturnTarget ||
    (!isCurrentSyncPageOutOfBounds &&
      (page === activeReturnTarget.page ||
        (maxAvailableSyncPageForReturn !== null &&
          activeReturnTarget.page > maxAvailableSyncPageForReturn &&
          page === maxAvailableSyncPageForReturn)))
  const returnTargetMatched =
    !activeReturnTarget ||
    (statusFilter === activeReturnTarget.status &&
      nodeIdFilter === activeReturnTarget.nodeId &&
      sourceKindFilter === activeReturnTarget.sourceKind &&
      pageSize === activeReturnTarget.pageSize &&
      syncReturnPageMatched)
  const syncReturnDomReady =
    Boolean(jobsData) &&
    jobsDataScopeKey === scopeKey &&
    !jobsLoading &&
    returnTargetMatched

  // 返回快照恢复（从 /task-logs 返回 /storage/sync，等待目标页与筛选真正加载完成后再恢复滚动）
  useConsoleReturnRestore('/storage/sync', {
    sessionEpoch: session.sessionEpoch,
    ready: session.authenticated,
    domReady: syncReturnDomReady,
    onRestoreSnapshot: (snapshot) => {
      const nextStatus =
        typeof snapshot.filters.status === 'string'
          ? (snapshot.filters.status as StorageSyncUrlStatus)
          : 'all'
      const nextNode =
        typeof snapshot.filters.node_id === 'string'
          ? snapshot.filters.node_id
          : 'all'
      const nextSource =
        snapshot.filters.source_kind === 'local' ||
        snapshot.filters.source_kind === 'staging'
          ? snapshot.filters.source_kind
          : 'all'
      const nextPageSize =
        snapshot.pageSize !== undefined
          ? (parseStorageSyncJobsPageSize(snapshot.pageSize) ?? pageSize)
          : pageSize
      const nextPage =
        typeof snapshot.page === 'number' && snapshot.page >= 1
          ? snapshot.page
          : 1
      const nextSearch = buildStorageSyncUrlSearch({
        status: nextStatus,
        nodeId: nextNode,
        sourceKind: nextSource,
        page: nextPage,
        pageSize: nextPageSize,
      })
      setPendingReturnTarget({
        epoch: sessionEpochRef.current,
        status: nextSearch.status ?? 'all',
        nodeId: nextSearch.node_id ?? 'all',
        sourceKind: nextSearch.source_kind ?? 'all',
        page: nextSearch.page ?? 1,
        pageSize: nextSearch.page_size ?? nextPageSize,
      })
      if (serializeSyncUrlSig(nextSearch) !== urlSig) {
        onUpdateUrlSearch(nextSearch, { replace: true })
      }
    },
  })

  useEffect(() => {
    if (!activeReturnTarget || !syncReturnDomReady) return
    let cancelled = false
    void Promise.resolve().then(() => {
      if (!cancelled) setPendingReturnTarget(null)
    })
    return () => {
      cancelled = true
    }
  }, [activeReturnTarget, syncReturnDomReady])

  const clearPollTimer = useCallback(() => {
    if (pollTimerRef.current !== null) {
      window.clearTimeout(pollTimerRef.current)
      pollTimerRef.current = null
    }
  }, [])

  const loadStorageNodes = useCallback(async () => {
    if (
      !auth.getSession().authenticated ||
      typeof dataSource.getImageStorageNodes !== 'function'
    ) {
      return
    }
    const startEpoch = sessionEpochRef.current
    nodesAbortRef.current?.abort()
    const controller = new AbortController()
    nodesAbortRef.current = controller
    try {
      const res = await dataSource.getImageStorageNodes(controller.signal)
      if (
        !mountedRef.current ||
        controller.signal.aborted ||
        startEpoch !== sessionEpochRef.current
      ) {
        return
      }
      setStorageNodes(res.nodes)
      setDefaultNodeId(res.defaultNodeId)
    } catch (err) {
      if (isAbortError(err) || !mountedRef.current) return
      // 节点候选降级不清空队列主列表
    } finally {
      if (nodesAbortRef.current === controller) nodesAbortRef.current = null
    }
  }, [auth, dataSource])

  const loadSyncStatus = useCallback(async () => {
    if (
      !auth.getSession().authenticated ||
      typeof dataSource.getStorageSyncStatus !== 'function'
    ) {
      return
    }
    const startEpoch = sessionEpochRef.current
    statusAbortRef.current?.abort()
    const controller = new AbortController()
    statusAbortRef.current = controller
    try {
      const res = await dataSource.getStorageSyncStatus(
        batchFilter !== ALL_BATCHES_VALUE
          ? { batchId: batchFilter }
          : undefined,
        controller.signal,
      )
      if (
        !mountedRef.current ||
        controller.signal.aborted ||
        startEpoch !== sessionEpochRef.current
      ) {
        return
      }
      setStatusError('')
      setSyncStatus(res)
    } catch (err) {
      if (
        isAbortError(err) ||
        !mountedRef.current ||
        startEpoch !== sessionEpochRef.current
      ) {
        return
      }
      const classified = classifyStorageError(err, '同步状态汇总读取失败')
      if (classified.kind === 'maintenance') setMaintenanceMode(true)
      setStatusError(classified.message)
    } finally {
      if (statusAbortRef.current === controller) statusAbortRef.current = null
    }
  }, [auth, batchFilter, dataSource])

  const loadSyncJobs = useCallback(
    async (options?: { silent?: boolean }) => {
      if (
        !auth.getSession().authenticated ||
        typeof dataSource.listMediaSyncJobs !== 'function'
      ) {
        return false
      }
      const startEpoch = sessionEpochRef.current
      const isSameScope = lastLoadedScopeKeyRef.current === scopeKey

      jobsAbortRef.current?.abort()
      const controller = new AbortController()
      jobsAbortRef.current = controller
      const reqSeq = ++jobsReqSeqRef.current

      if (!options?.silent) {
        setJobsLoading(true)
      }
      setJobsError('')
      if (!isSameScope) {
        setJobsData(null)
        setJobsDataScopeKey('')
        setSelectedJobIds([])
      }

      try {
        const res = await dataSource.listMediaSyncJobs(
          {
            ...(statusFilter !== 'all' ? { status: statusFilter } : {}),
            ...(effectiveNodeFilter !== 'all'
              ? { nodeId: effectiveNodeFilter }
              : {}),
            ...(batchFilter !== ALL_BATCHES_VALUE
              ? { batchId: batchFilter }
              : {}),
            ...(sourceKindFilter !== 'all'
              ? { sourceKind: sourceKindFilter as MediaSyncJobSourceKind }
              : {}),
            ...(activeJ09Rel ? { rel: activeJ09Rel } : {}),
            ...(committedSearch.trim() ? { q: committedSearch.trim() } : {}),
            page,
            pageSize,
          },
          controller.signal,
        )

        if (
          !mountedRef.current ||
          reqSeq !== jobsReqSeqRef.current ||
          startEpoch !== sessionEpochRef.current ||
          controller.signal.aborted
        ) {
          return false
        }

        setMaintenanceMode(false)
        setJobsError('')
        setJobsData(res)
        setJobsDataScopeKey(scopeKey)
        lastLoadedScopeKeyRef.current = scopeKey
        // 清理已不在当前页的选中项
        const validIds = new Set(
          res.items.filter(isRetryableJob).map((it) => it.jobId),
        )
        setSelectedJobIds((prev) => prev.filter((id) => validIds.has(id)))

        // 越界页码自动回落
        const totalPages = Math.max(1, Math.ceil(res.total / pageSize))
        if (page > totalPages) {
          onUpdateUrlSearch(
            buildStorageSyncUrlSearch({
              status: statusFilter,
              nodeId: nodeIdFilter,
              sourceKind: sourceKindFilter,
              page: totalPages,
              pageSize,
            }),
            { replace: true },
          )
        }
        return true
      } catch (err) {
        if (
          isAbortError(err) ||
          !mountedRef.current ||
          reqSeq !== jobsReqSeqRef.current ||
          startEpoch !== sessionEpochRef.current
        ) {
          return false
        }
        const classified = classifyStorageError(err, '加载同步队列失败')
        if (classified.kind === 'maintenance') setMaintenanceMode(true)
        setJobsError(classified.message)
        if (!isSameScope) {
          setJobsData(null)
          setJobsDataScopeKey('')
        }
        return false
      } finally {
        if (jobsAbortRef.current === controller) jobsAbortRef.current = null
        if (mountedRef.current && reqSeq === jobsReqSeqRef.current) {
          setJobsLoading(false)
        }
      }
    },
    [
      activeJ09Rel,
      auth,
      batchFilter,
      committedSearch,
      dataSource,
      effectiveNodeFilter,
      nodeIdFilter,
      onUpdateUrlSearch,
      page,
      pageSize,
      scopeKey,
      sourceKindFilter,
      statusFilter,
    ],
  )

  // 范围变化自动加载同步队列
  useEffect(() => {
    if (!session.authenticated || needsHandoffSettle) return
    let cancelled = false
    void Promise.resolve().then(() => {
      if (cancelled || !mountedRef.current) return
      void loadSyncJobs()
    })
    return () => {
      cancelled = true
    }
  }, [session.authenticated, needsHandoffSettle, scopeKey, loadSyncJobs])

  // 会话初始化加载节点候选（独立 effect，避免切批次时重复请求 /api/settings）
  useEffect(() => {
    if (!session.authenticated) return
    let cancelled = false
    void Promise.resolve().then(() => {
      if (cancelled || !mountedRef.current) return
      void loadStorageNodes()
    })
    return () => {
      cancelled = true
    }
  }, [session.authenticated, session.sessionEpoch, loadStorageNodes])

  // 会话初始化与批次变化时加载全局同步状态汇总
  useEffect(() => {
    if (!session.authenticated) return
    let cancelled = false
    void Promise.resolve().then(() => {
      if (cancelled || !mountedRef.current) return
      void loadSyncStatus()
    })
    return () => {
      cancelled = true
    }
  }, [session.authenticated, session.sessionEpoch, loadSyncStatus])

  // 有在途作业（pending/running/cleanup_staging > 0）时持续受控单飞轮询，并在切回可见标签页时自动恢复
  const hasActiveQueueWork = useMemo(() => {
    const s = jobsData?.summary ?? syncStatus
    if (!s) return false
    return s.pending + s.running + s.cleanupStaging > 0
  }, [jobsData?.summary, syncStatus])

  useEffect(() => {
    clearPollTimer()
    if (
      !session.authenticated ||
      maintenanceMode ||
      syncStatus?.paused ||
      !hasActiveQueueWork ||
      Boolean(jobsError)
    ) {
      return
    }

    let cancelled = false
    let inFlight = false
    const startEpoch = sessionEpochRef.current

    const scheduleNextPoll = () => {
      if (cancelled || inFlight) return
      if (
        !mountedRef.current ||
        !auth.getSession().authenticated ||
        startEpoch !== sessionEpochRef.current
      ) {
        return
      }
      if (
        typeof document !== 'undefined' &&
        document.visibilityState === 'hidden'
      ) {
        return
      }
      clearPollTimer()
      pollTimerRef.current = window.setTimeout(() => {
        pollTimerRef.current = null
        if (cancelled || inFlight) return
        if (
          !mountedRef.current ||
          !auth.getSession().authenticated ||
          startEpoch !== sessionEpochRef.current
        ) {
          return
        }
        if (
          typeof document !== 'undefined' &&
          document.visibilityState === 'hidden'
        ) {
          return
        }
        inFlight = true
        void Promise.allSettled([
          loadSyncJobs({ silent: true }),
          loadSyncStatus(),
        ]).then(([jobsOutcome]) => {
          inFlight = false
          if (cancelled) return
          if (jobsOutcome.status === 'fulfilled' && !jobsOutcome.value) {
            return
          }
          scheduleNextPoll()
        })
      }, POLL_INTERVAL_MS)
    }

    const handleVisibilityChange = () => {
      if (cancelled) return
      if (
        typeof document !== 'undefined' &&
        document.visibilityState === 'hidden'
      ) {
        clearPollTimer()
        return
      }
      if (pollTimerRef.current === null && !inFlight) {
        scheduleNextPoll()
      }
    }

    scheduleNextPoll()
    if (typeof document !== 'undefined') {
      document.addEventListener('visibilitychange', handleVisibilityChange)
    }
    return () => {
      cancelled = true
      clearPollTimer()
      if (typeof document !== 'undefined') {
        document.removeEventListener('visibilitychange', handleVisibilityChange)
      }
    }
  }, [
    auth,
    clearPollTimer,
    hasActiveQueueWork,
    jobsError,
    loadSyncJobs,
    loadSyncStatus,
    maintenanceMode,
    session.authenticated,
    session.sessionEpoch,
    syncStatus?.paused,
  ])

  // 会话清理、pagehide 与卸载清理
  useEffect(() => {
    mountedRef.current = true
    const abortAndWipe = () => {
      clearPollTimer()
      if (searchTimerRef.current !== null) {
        window.clearTimeout(searchTimerRef.current)
        searchTimerRef.current = null
      }
      jobsAbortRef.current?.abort()
      jobsAbortRef.current = null
      statusAbortRef.current?.abort()
      statusAbortRef.current = null
      nodesAbortRef.current?.abort()
      nodesAbortRef.current = null
      writeAbortRef.current?.abort()
      writeAbortRef.current = null
      lastLoadedScopeKeyRef.current = ''
      if (mountedRef.current) {
        setJobsData(null)
        setJobsDataScopeKey('')
        setSyncStatus(null)
        setSelectedJobIds([])
        setJ09Focus(null)
        setSearchInput('')
        setCommittedSearch('')
        setBatchFilter(ALL_BATCHES_VALUE)
        setConfirmIntent(null)
        setLastHistoryResult(null)
        setLastRetryResult(null)
        setSyncWriteAlert(null)
        setPendingReturnTarget(null)
      }
    }

    const unsubBypass = onForcedNavigationBypass(abortAndWipe)
    let lastEpoch = auth.getSession().sessionEpoch
    let lastAuth = auth.getSession().authenticated
    const unsubAuth = auth.subscribe(() => {
      const next = auth.getSession()
      if (next.sessionEpoch !== lastEpoch || next.authenticated !== lastAuth) {
        lastEpoch = next.sessionEpoch
        lastAuth = next.authenticated
        abortAndWipe()
      }
    })
    const handlePageHide = () => abortAndWipe()
    if (typeof window !== 'undefined') {
      window.addEventListener('pagehide', handlePageHide)
    }
    return () => {
      mountedRef.current = false
      unsubBypass()
      unsubAuth()
      clearPollTimer()
      if (searchTimerRef.current !== null) {
        window.clearTimeout(searchTimerRef.current)
        searchTimerRef.current = null
      }
      jobsAbortRef.current?.abort()
      statusAbortRef.current?.abort()
      nodesAbortRef.current?.abort()
      writeAbortRef.current?.abort()
      if (typeof window !== 'undefined') {
        window.removeEventListener('pagehide', handlePageHide)
      }
    }
  }, [auth, clearPollTimer])

  const isRefreshError = Boolean(
    jobsError && jobsData !== null && jobsDataScopeKey === scopeKey,
  )

  const enabledNodes = useMemo(
    () => storageNodes.filter((n) => n.enabled),
    [storageNodes],
  )

  // 合并来自配置与实时批次/作业中出现的所有节点选项
  const nodeFilterOptions = useMemo<SearchableSelectOption[]>(() => {
    const map = new Map<string, SearchableSelectOption>()
    for (const node of storageNodes) {
      map.set(node.id, {
        value: node.id,
        label: node.enabled
          ? `${node.name || node.id}（${node.id}）`
          : `${node.name || node.id}（${node.id} · 已停用）`,
        keywords: [node.id, node.name],
      })
    }
    for (const b of jobsData?.batches ?? []) {
      if (b.nodeId && !map.has(b.nodeId)) {
        map.set(b.nodeId, { value: b.nodeId, label: b.nodeId })
      }
    }
    if (
      effectiveNodeFilter !== 'all' &&
      effectiveNodeFilter &&
      !map.has(effectiveNodeFilter)
    ) {
      map.set(effectiveNodeFilter, {
        value: effectiveNodeFilter,
        label: effectiveNodeFilter,
      })
    }
    return Array.from(map.values())
  }, [effectiveNodeFilter, jobsData?.batches, storageNodes])

  const historyTargetNodeOptions = useMemo<SearchableSelectOption[]>(
    () =>
      storageNodes.map((node) => ({
        value: node.id,
        label: node.enabled
          ? `${node.name || node.id}（${node.id}）`
          : `${node.name || node.id}（${node.id} · 已停用，不可选）`,
        disabled: !node.enabled,
        keywords: [node.id, node.name],
      })),
    [storageNodes],
  )

  const resolvedHistoryNodeId = useMemo(() => {
    if (historyNodeId && enabledNodes.some((n) => n.id === historyNodeId)) {
      return historyNodeId
    }
    if (defaultNodeId && enabledNodes.some((n) => n.id === defaultNodeId)) {
      return defaultNodeId
    }
    return enabledNodes[0]?.id ?? ''
  }, [defaultNodeId, enabledNodes, historyNodeId])

  const batchSelectOptions = useMemo<SearchableSelectOption[]>(() => {
    const batches = jobsData?.batches ?? []
    return batches.map((b) => ({
      value: b.batchId,
      label: `${b.batchId} · ${b.nodeId}（共 ${b.total}：成功 ${b.succeeded} / 失败 ${b.failed}${b.pausedNodeDisabled > 0 ? ` / 暂停 ${b.pausedNodeDisabled}` : ''}）`,
      keywords: [b.batchId, b.nodeId],
    }))
  }, [jobsData?.batches])

  const summary = jobsData?.summary
  const statPills = useMemo<StatPillItem[]>(() => {
    const s = summary ?? syncStatus
    return [
      {
        id: 'pending',
        label: '等待',
        value: s ? s.pending : undefined,
        tone: 'neutral',
      },
      {
        id: 'running',
        label: '执行中',
        value: s ? s.running : undefined,
        tone: s && s.running > 0 ? 'info' : 'neutral',
      },
      {
        id: 'cleanup',
        label: '暂存清理',
        value: s ? s.cleanupStaging : undefined,
        tone: 'neutral',
      },
      {
        id: 'succeeded',
        label: '已成功',
        value: s ? s.succeeded : undefined,
        tone: 'ok',
      },
      {
        id: 'failed',
        label: '失败',
        value: s ? s.failed : undefined,
        tone: s && s.failed > 0 ? 'err' : 'neutral',
      },
      {
        id: 'paused',
        label: '节点已停用暂停',
        value: s ? s.pausedNodeDisabled : undefined,
        tone: s && s.pausedNodeDisabled > 0 ? 'warn' : 'neutral',
        title: '绑定 WebDAV 节点已停用，任务暂停等待节点恢复启用，绝不计入已成功',
      },
    ]
  }, [summary, syncStatus])

  const items = jobsData?.items ?? EMPTY_SYNC_ITEMS
  const retryableItemsInPage = useMemo(
    () => items.filter(isRetryableJob),
    [items],
  )
  const selectedSet = useMemo(() => new Set(selectedJobIds), [selectedJobIds])
  const allPageRetryableSelected =
    retryableItemsInPage.length > 0 &&
    retryableItemsInPage.every((it) => selectedSet.has(it.jobId))

  const handleToggleSelectAllPage = () => {
    if (allPageRetryableSelected) {
      setSelectedJobIds([])
      return
    }
    setSelectedJobIds(retryableItemsInPage.map((it) => it.jobId))
  }

  const handleToggleSelectRow = (jobId: string) => {
    setSelectedJobIds((prev) =>
      prev.includes(jobId) ? prev.filter((id) => id !== jobId) : [...prev, jobId],
    )
  }

  const handleSearchChange = (nextVal: string) => {
    setSearchInput(nextVal)
    const trimmed = nextVal.trim()
    if (
      trimmed &&
      (looksLikeCredentialString(trimmed) ||
        containsEmbeddedCredential(trimmed))
    ) {
      setCredentialSearchBlocked(true)
      if (searchTimerRef.current !== null) {
        window.clearTimeout(searchTimerRef.current)
        searchTimerRef.current = null
      }
      return
    }
    setCredentialSearchBlocked(false)
    if (isComposingRef.current) return
    if (searchTimerRef.current !== null) {
      window.clearTimeout(searchTimerRef.current)
    }
    searchTimerRef.current = window.setTimeout(() => {
      searchTimerRef.current = null
      if (!mountedRef.current) return
      setCommittedSearch(nextVal)
      if (page > 1) {
        onUpdateUrlSearch(
          buildStorageSyncUrlSearch({
            status: statusFilter,
            nodeId: nodeIdFilter,
            sourceKind: sourceKindFilter,
            page: 1,
            pageSize,
          }),
        )
      }
    }, SEARCH_DEBOUNCE_MS)
  }

  const handleBatchFilterChange = (nextBatch: string) => {
    const normalizedBatch = nextBatch || ALL_BATCHES_VALUE
    setBatchFilter(normalizedBatch)
    if (page > 1) {
      onUpdateUrlSearch(
        buildStorageSyncUrlSearch({
          status: statusFilter,
          nodeId: nodeIdFilter,
          sourceKind: sourceKindFilter,
          page: 1,
          pageSize,
        }),
      )
    }
  }

  const handleClearFilters = () => {
    if (searchTimerRef.current !== null) {
      window.clearTimeout(searchTimerRef.current)
      searchTimerRef.current = null
    }
    setSearchInput('')
    setCommittedSearch('')
    setCredentialSearchBlocked(false)
    setBatchFilter(ALL_BATCHES_VALUE)
    setJ09Focus(null)
    onUpdateUrlSearch(
      buildStorageSyncUrlSearch({
        status: 'all',
        nodeId: 'all',
        sourceKind: 'all',
        page: 1,
        pageSize,
      }),
    )
  }

  const hasActiveFilters =
    statusFilter !== 'all' ||
    nodeIdFilter !== 'all' ||
    sourceKindFilter !== 'all' ||
    batchFilter !== ALL_BATCHES_VALUE ||
    Boolean(activeJ09) ||
    searchInput.trim().length > 0

  // J10 跳转至 `/task-logs` 精确查看本次手动补传/重试操作记录
  const handleJumpToTaskLogOperation = (operationId: string) => {
    if (!onOpenOperationInTaskLogs || !canTriggerConsoleHandoff('J10')) return
    const canvas = document.querySelector<HTMLElement>(
      '[data-slot="app-canvas"]',
    )
    saveConsoleReturnSnapshot(
      '/storage/sync',
      {
        filters: {
          ...(statusFilter !== 'all' ? { status: statusFilter } : {}),
          ...(nodeIdFilter !== 'all' ? { node_id: nodeIdFilter } : {}),
          ...(sourceKindFilter !== 'all'
            ? { source_kind: sourceKindFilter }
            : {}),
        },
        page,
        pageSize,
        scrollTop: canvas?.scrollTop ?? 0,
        scrollContainerSelector: '[data-slot="app-canvas"]',
      },
      { sessionEpoch: sessionEpochRef.current },
    )
    const published = publishConsoleHandoff(
      { flowId: 'J10', operationId },
      { sessionEpoch: sessionEpochRef.current },
    )
    if (published) {
      onOpenOperationInTaskLogs()
    }
  }

  // 执行历史图片补传
  const handleConfirmHistorySync = async () => {
    if (
      historySubmitting ||
      !resolvedHistoryNodeId ||
      typeof dataSource.startStorageSyncHistory !== 'function'
    ) {
      return
    }
    const targetNode = enabledNodes.find((n) => n.id === resolvedHistoryNodeId)
    if (!targetNode) {
      toast.error('目标节点已停用或不存在，请选择已启用节点。')
      return
    }

    writeAbortRef.current?.abort()
    const controller = new AbortController()
    writeAbortRef.current = controller
    const startEpoch = sessionEpochRef.current
    setHistorySubmitting(true)
    setSyncWriteAlert(null)
    try {
      const res = await dataSource.startStorageSyncHistory(
        { nodeId: targetNode.id },
        controller.signal,
      )
      if (
        !mountedRef.current ||
        controller.signal.aborted ||
        startEpoch !== sessionEpochRef.current
      ) {
        return
      }
      setConfirmIntent(null)
      setLastHistoryResult(res)
      toast.success(
        `历史图片补传已入队 ${res.enqueued} 项（已扫描 ${res.scanned} 项，后台异步同步中）`,
      )
      void Promise.allSettled([loadSyncJobs(), loadSyncStatus()])
    } catch (err) {
      if (isAbortError(err) || !mountedRef.current) return
      const classified = classifyStorageError(err, '发起历史图片补传失败')
      if (classified.kind === 'maintenance') setMaintenanceMode(true)
      if (classified.outcomeUnknown || classified.kind === 'maintenance') {
        setConfirmIntent(null)
        setSyncWriteAlert({
          kind: classified.outcomeUnknown ? 'outcome_unknown' : 'maintenance',
          actionLabel: '历史图片补传',
          message: classified.message,
        })
      }
      toast.error(classified.message)
    } finally {
      if (writeAbortRef.current === controller) writeAbortRef.current = null
      if (mountedRef.current) setHistorySubmitting(false)
    }
  }

  // 单行重试（严格非空 jobId）
  const handleRetrySingleJob = async (job: MediaSyncJobItem) => {
    const cleanJobId = job.jobId.trim()
    if (
      !cleanJobId ||
      job.status !== 'failed' ||
      retryingJobId ||
      bulkRetrying ||
      isRefreshError ||
      maintenanceMode ||
      typeof dataSource.retryStorageSync !== 'function'
    ) {
      return
    }
    writeAbortRef.current?.abort()
    const controller = new AbortController()
    writeAbortRef.current = controller
    const startEpoch = sessionEpochRef.current
    setRetryingJobId(cleanJobId)
    try {
      const res = await dataSource.retryStorageSync(
        { mode: 'jobs', jobIds: [cleanJobId] },
        controller.signal,
      )
      if (
        !mountedRef.current ||
        controller.signal.aborted ||
        startEpoch !== sessionEpochRef.current
      ) {
        return
      }
      setLastRetryResult({ modeLabel: `单条重试 (${cleanJobId})`, result: res })
      if (res.retried > 0) {
        toast.success(`已重新入队 ${res.retried} 条失败任务`)
      } else {
        toast.warning('未重新入队任何任务（可能节点已停用或状态已变更）')
      }
      void Promise.allSettled([loadSyncJobs(), loadSyncStatus()])
    } catch (err) {
      if (isAbortError(err) || !mountedRef.current) return
      const classified = classifyStorageError(err, '重试同步作业失败')
      if (classified.kind === 'maintenance') setMaintenanceMode(true)
      toast.error(classified.message)
    } finally {
      if (writeAbortRef.current === controller) writeAbortRef.current = null
      if (mountedRef.current) setRetryingJobId('')
    }
  }

  // 勾选多项重试（严格校验非空，绝不因空数组扩大为全量！）
  const handleRetrySelectedJobs = async () => {
    const cleanIds = selectedJobIds
      .map((id) => id.trim())
      .filter((id) => id.length > 0)
    if (
      cleanIds.length === 0 ||
      bulkRetrying ||
      retryingJobId ||
      isRefreshError ||
      maintenanceMode ||
      typeof dataSource.retryStorageSync !== 'function'
    ) {
      return
    }
    writeAbortRef.current?.abort()
    const controller = new AbortController()
    writeAbortRef.current = controller
    const startEpoch = sessionEpochRef.current
    setBulkRetrying(true)
    try {
      const res = await dataSource.retryStorageSync(
        { mode: 'jobs', jobIds: cleanIds },
        controller.signal,
      )
      if (
        !mountedRef.current ||
        controller.signal.aborted ||
        startEpoch !== sessionEpochRef.current
      ) {
        return
      }
      setSelectedJobIds([])
      setLastRetryResult({
        modeLabel: `已选 ${cleanIds.length} 项批量重试`,
        result: res,
      })
      toast.success(`已重新入队 ${res.retried} 条失败任务`)
      void Promise.allSettled([loadSyncJobs(), loadSyncStatus()])
    } catch (err) {
      if (isAbortError(err) || !mountedRef.current) return
      const classified = classifyStorageError(err, '批量重试失败任务出错')
      if (classified.kind === 'maintenance') setMaintenanceMode(true)
      toast.error(classified.message)
    } finally {
      if (writeAbortRef.current === controller) writeAbortRef.current = null
      if (mountedRef.current) setBulkRetrying(false)
    }
  }

  // 高危：全量重试全部失败任务（独立二次确认）
  const handleConfirmRetryAll = async () => {
    if (
      bulkRetrying ||
      typeof dataSource.retryStorageSync !== 'function'
    ) {
      return
    }
    writeAbortRef.current?.abort()
    const controller = new AbortController()
    writeAbortRef.current = controller
    const startEpoch = sessionEpochRef.current
    setBulkRetrying(true)
    setSyncWriteAlert(null)
    try {
      const res = await dataSource.retryStorageSync(
        { mode: 'all', confirmAll: true },
        controller.signal,
      )
      if (
        !mountedRef.current ||
        controller.signal.aborted ||
        startEpoch !== sessionEpochRef.current
      ) {
        return
      }
      setConfirmIntent(null)
      setSelectedJobIds([])
      setLastRetryResult({ modeLabel: '全量重试失败任务', result: res })
      toast.success(`已重新入队 ${res.retried} 条失败任务`)
      void Promise.allSettled([loadSyncJobs(), loadSyncStatus()])
    } catch (err) {
      if (isAbortError(err) || !mountedRef.current) return
      const classified = classifyStorageError(err, '全量重试失败任务出错')
      if (classified.kind === 'maintenance') setMaintenanceMode(true)
      if (classified.outcomeUnknown || classified.kind === 'maintenance') {
        setConfirmIntent(null)
        setSyncWriteAlert({
          kind: classified.outcomeUnknown ? 'outcome_unknown' : 'maintenance',
          actionLabel: '全量重试失败任务',
          message: classified.message,
        })
      }
      toast.error(classified.message)
    } finally {
      if (writeAbortRef.current === controller) writeAbortRef.current = null
      if (mountedRef.current) setBulkRetrying(false)
    }
  }

  const totalFailedCount =
    syncStatus?.failed ?? jobsData?.summary.failed ?? 0
  const totalPausedCount =
    syncStatus?.pausedNodeDisabled ??
    jobsData?.summary.pausedNodeDisabled ??
    0

  const isFirstLoad = jobsLoading && jobsData === null && !jobsError
  const showSkeleton = useDelayedLoading(isFirstLoad, 150)

  const canJumpJ10 =
    Boolean(onOpenOperationInTaskLogs) && canTriggerConsoleHandoff('J10')

  return (
    <div className="space-y-3">
      {/* J09 精确单图定位横幅（纯内存消费，绝不进 URL） */}
      {activeJ09 && (
        <div
          role="region"
          aria-label="单图同步队列定位"
          data-testid="j09-focus-banner"
          className="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-[var(--primary-soft-border)] bg-[var(--primary-soft)]/50 px-3.5 py-2.5 text-[12.5px]"
        >
          <div className="flex min-w-0 flex-1 flex-wrap items-center gap-2">
            <Badge variant="primary">来自图片管理（J09）</Badge>
            {activeJ09.rel && (
              <span className="min-w-0 break-all text-[var(--foreground)]">
                路径：<code className="font-mono-tech">{activeJ09.rel}</code>
              </span>
            )}
            {activeJ09.nodeId && (
              <span className="text-[var(--muted-foreground)]">
                节点：
                <code className="font-mono-tech text-[var(--foreground)]">
                  {activeJ09.nodeId}
                </code>
              </span>
            )}
          </div>
          <div className="flex shrink-0 flex-wrap items-center gap-1.5">
            {onReturnToGallery && (
              <Button
                type="button"
                variant="outline"
                size="xs"
                onClick={onReturnToGallery}
              >
                <ArrowLeft className="size-3" aria-hidden="true" />
                <span>返回图片管理</span>
              </Button>
            )}
            <Button
              type="button"
              variant="ghost"
              size="xs"
              onClick={() => {
                const j09NodeId = activeJ09.nodeId
                setJ09Focus(null)
                // 若当前 URL 的 node_id 正是 J09 写入的定位节点，清除单图定位时一并清空 node_id
                if (j09NodeId && nodeIdFilter === j09NodeId) {
                  onUpdateUrlSearch(
                    buildStorageSyncUrlSearch({
                      status: statusFilter,
                      nodeId: 'all',
                      sourceKind: sourceKindFilter,
                      page: 1,
                      pageSize,
                    }),
                  )
                }
              }}
            >
              <X className="size-3" aria-hidden="true" />
              <span>清除单图定位</span>
            </Button>
          </div>
        </div>
      )}

      {/* 1. DawmUI 两行筛选与操作工具栏 */}
      <section aria-label="同步队列筛选工具栏">
        <div className="dk-toolbar-box space-y-2 rounded-xl border border-[var(--border)] bg-[var(--card)] px-3 py-2.5 shadow-[var(--shadow-sm)]">
          {/* Row 1：筛选条件 + 右侧业务写入动作 */}
          <div className="flex flex-wrap items-center gap-2">
            <div className="dk-tb-filters flex min-w-0 flex-1 flex-wrap items-center gap-2">
              <Select
                value={statusFilter}
                onValueChange={(next) =>
                  onUpdateUrlSearch(
                    buildStorageSyncUrlSearch({
                      status: next as StorageSyncUrlStatus | 'all',
                      nodeId: nodeIdFilter,
                      sourceKind: sourceKindFilter,
                      page: 1,
                      pageSize,
                    }),
                  )
                }
              >
                <SelectTrigger
                  size="sm"
                  filtered={statusFilter !== 'all'}
                  aria-label="按同步状态筛选"
                  className="w-[144px] shrink-0 px-2.5 text-[12.5px]"
                >
                  <SelectValue placeholder="全部状态" />
                </SelectTrigger>
                <SelectContent>
                  {SYNC_STATUS_OPTIONS.map((opt) => (
                    <SelectItem key={opt.value} value={opt.value}>
                      {opt.label}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>

              <SearchableSelect
                value={effectiveNodeFilter}
                onValueChange={(next) => {
                  // 用户主动切换节点或放宽至「全部节点」时，移除 J09 的 nodeId 锁定（保留 rel 定位）
                  setJ09Focus((prev) => {
                    if (!prev?.nodeId) return prev
                    const { nodeId: _dropped, ...rest } = prev
                    return rest.rel || rest.taskId ? rest : null
                  })
                  onUpdateUrlSearch(
                    buildStorageSyncUrlSearch({
                      status: statusFilter,
                      nodeId: next,
                      sourceKind: sourceKindFilter,
                      page: 1,
                      pageSize,
                    }),
                  )
                }}
                options={nodeFilterOptions}
                allOption={{ value: 'all', label: '全部节点' }}
                placeholder="全部节点"
                searchPlaceholder="搜索节点…"
                emptyText="无匹配节点"
                ariaLabel="按目标节点筛选"
                filtered={effectiveNodeFilter !== 'all'}
                searchThreshold={8}
                className="w-[156px] shrink-0"
              />

              <SearchableSelect
                value={batchFilter}
                onValueChange={handleBatchFilterChange}
                options={batchSelectOptions}
                allOption={{
                  value: ALL_BATCHES_VALUE,
                  label: '全部批次（跨批）',
                }}
                placeholder="全部批次"
                searchPlaceholder="搜索批次 ID…"
                emptyText="暂无历史批次"
                ariaLabel="按补传批次筛选"
                filtered={batchFilter !== ALL_BATCHES_VALUE}
                searchThreshold={8}
                className="w-[168px] shrink-0"
              />

              <Select
                value={sourceKindFilter}
                onValueChange={(next) =>
                  onUpdateUrlSearch(
                    buildStorageSyncUrlSearch({
                      status: statusFilter,
                      nodeId: nodeIdFilter,
                      sourceKind: next as StorageSyncUrlSourceKind | 'all',
                      page: 1,
                      pageSize,
                    }),
                  )
                }
              >
                <SelectTrigger
                  size="sm"
                  filtered={sourceKindFilter !== 'all'}
                  aria-label="按来源位置筛选"
                  className="w-[120px] shrink-0 px-2.5 text-[12.5px]"
                >
                  <SelectValue placeholder="全部来源" />
                </SelectTrigger>
                <SelectContent>
                  {SYNC_SOURCE_KIND_OPTIONS.map((opt) => (
                    <SelectItem key={opt.value} value={opt.value}>
                      {opt.label}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>

              <ExpandableSearchInput
                value={searchInput}
                onChange={handleSearchChange}
                onClear={() => {
                  if (searchTimerRef.current !== null) {
                    window.clearTimeout(searchTimerRef.current)
                    searchTimerRef.current = null
                  }
                  setSearchInput('')
                  setCommittedSearch('')
                  setCredentialSearchBlocked(false)
                  if (page > 1) {
                    onUpdateUrlSearch(
                      buildStorageSyncUrlSearch({
                        status: statusFilter,
                        nodeId: nodeIdFilter,
                        sourceKind: sourceKindFilter,
                        page: 1,
                        pageSize,
                      }),
                    )
                  }
                }}
                onCompositionStart={() => {
                  isComposingRef.current = true
                }}
                onCompositionEnd={(e) => {
                  isComposingRef.current = false
                  handleSearchChange(e.currentTarget.value)
                }}
                inputRef={searchInputRef}
                ariaLabel="搜索同步作业"
                placeholder="搜索路径、作业 ID、错误…"
                clearLabel="清空搜索"
              />

              <ClearFiltersButton
                visible={hasActiveFilters}
                onClear={handleClearFilters}
                label="清除筛选"
                focusAfterClearRef={searchInputRef}
              />
            </div>

            <div className="dk-tb-actions ml-auto flex shrink-0 flex-wrap items-center gap-1.5">
              <Button
                type="button"
                variant="primary"
                size="sm"
                disabled={
                  maintenanceMode ||
                  historySubmitting ||
                  enabledNodes.length === 0 ||
                  typeof dataSource.startStorageSyncHistory !== 'function'
                }
                title={
                  enabledNodes.length === 0
                    ? '请先在「节点配置」启用至少一个 WebDAV 节点'
                    : undefined
                }
                onClick={() => setConfirmIntent({ kind: 'history' })}
                className="h-8 gap-1.5 px-3 text-[12.5px]"
              >
                <UploadCloud className="size-3.5" aria-hidden="true" />
                <span>历史图片补传</span>
              </Button>

              <Button
                type="button"
                variant="outline"
                size="sm"
                disabled={
                  maintenanceMode ||
                  bulkRetrying ||
                  isRefreshError ||
                  totalFailedCount === 0 ||
                  typeof dataSource.retryStorageSync !== 'function'
                }
                onClick={() =>
                  setConfirmIntent({
                    kind: 'retry_all',
                    failedCount: totalFailedCount,
                    pausedCount: totalPausedCount,
                  })
                }
                className="h-8 gap-1.5 px-2.5 text-[12.5px] text-[var(--status-abnormal)] hover:text-[var(--status-abnormal)]"
              >
                <RotateCcw className="size-3.5" aria-hidden="true" />
                <span>重试全部失败任务</span>
              </Button>
            </div>
          </div>

          {/* Row 2：实时分布胶囊 + 勾选批量重试 + 刷新 */}
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div role="status" aria-live="polite" className="min-w-0">
              <StatPills
                items={statPills}
                loading={isFirstLoad}
                ariaLabel="同步队列状态分布"
              />
            </div>

            <div className="dk-toolbar-maint ml-auto flex shrink-0 items-center gap-1.5">
              <Button
                type="button"
                variant="outline"
                size="xs"
                disabled={
                  selectedJobIds.length === 0 ||
                  bulkRetrying ||
                  Boolean(retryingJobId) ||
                  isRefreshError ||
                  maintenanceMode
                }
                onClick={() => void handleRetrySelectedJobs()}
              >
                {bulkRetrying ? (
                  <Loader2
                    className="size-3 animate-spin"
                    aria-hidden="true"
                  />
                ) : (
                  <RotateCcw className="size-3" aria-hidden="true" />
                )}
                <span>
                  重试已选（{selectedJobIds.length}）
                </span>
              </Button>

              <RefreshIconButton
                compact
                fetching={jobsLoading}
                stale={isRefreshError}
                label="刷新同步队列"
                onRefresh={async () => {
                  await Promise.allSettled([
                    loadSyncJobs(),
                    loadSyncStatus(),
                    loadStorageNodes(),
                  ])
                }}
              />
            </div>
          </div>

          {credentialSearchBlocked && (
            <p
              role="alert"
              className="text-[11.5px] text-[var(--status-abnormal)]"
            >
              不支持使用凭据或令牌原文检索同步队列，已阻止发送查询。
            </p>
          )}
          {statusError && (
            <p className="text-[11.5px] text-[var(--status-limited)]">
              全局同步摘要读取降级：{statusError}
            </p>
          )}
        </div>
      </section>

      {/* 2. 跨批次概览条（两批重叠清晰并存，绝不混批覆盖） */}
      {jobsData && jobsData.batches.length > 0 && (
        <section
          aria-label="补传批次汇总"
          className="rounded-xl border border-[var(--border)] bg-[var(--card)] px-3.5 py-2.5 shadow-[var(--shadow-sm)]"
        >
          <div className="mb-2 flex flex-wrap items-center justify-between gap-2 text-[12px]">
            <div className="flex items-center gap-1.5 font-medium text-[var(--foreground)]">
              <Layers className="size-3.5 text-[var(--primary-text)]" aria-hidden="true" />
              <span>最近批次（共 {jobsData.batches.length} 批，支持跨批汇总与单批切换）</span>
            </div>
            {batchFilter !== ALL_BATCHES_VALUE && (
              <button
                type="button"
                onClick={() => handleBatchFilterChange(ALL_BATCHES_VALUE)}
                className="cursor-pointer text-[11.5px] text-[var(--primary-text)] hover:underline"
              >
                切回全部批次
              </button>
            )}
          </div>
          <div className="flex flex-wrap gap-2">
            {jobsData.batches.map((b) => {
              const active = batchFilter === b.batchId
              return (
                <button
                  key={b.batchId}
                  type="button"
                  onClick={() =>
                    handleBatchFilterChange(
                      active ? ALL_BATCHES_VALUE : b.batchId,
                    )
                  }
                  className={cn(
                    'flex min-w-0 cursor-pointer flex-wrap items-center gap-1.5 rounded-lg border px-2.5 py-1.5 text-left text-[11.5px] transition-colors',
                    active
                      ? 'border-[var(--primary)] bg-[var(--primary-soft)] text-[var(--foreground)]'
                      : 'border-[var(--border)] bg-[var(--canvas)]/60 text-[var(--muted-foreground)] hover:border-[var(--border-strong)] hover:text-[var(--foreground)]',
                  )}
                >
                  <code className="font-mono-tech font-medium text-[var(--foreground)]">
                    {b.batchId}
                  </code>
                  <span>· {b.nodeId}</span>
                  <span className="num-tabular">共 {b.total}</span>
                  <span className="text-[var(--status-normal)] num-tabular">
                    成功 {b.succeeded}
                  </span>
                  {b.pending > 0 && (
                    <span className="num-tabular">待处理 {b.pending}</span>
                  )}
                  {b.failed > 0 && (
                    <span className="text-[var(--status-abnormal)] num-tabular">
                      失败 {b.failed}
                    </span>
                  )}
                  {b.pausedNodeDisabled > 0 && (
                    <span className="text-[var(--status-limited)] num-tabular">
                      停用暂停 {b.pausedNodeDisabled}
                    </span>
                  )}
                </button>
              )
            })}
          </div>
        </section>
      )}

      {/* 3. 历史图片补传入队回执（明确分离「已入队」与「已完成」，展示 6 类跳过 + J10 入口） */}
      {lastHistoryResult && (
        <section
          role="status"
          aria-label="历史补传入队结果"
          data-testid="history-sync-result-banner"
          className="space-y-2 rounded-xl border border-[var(--status-normal-border)] bg-[var(--status-normal-bg)]/45 p-3.5 text-[12.5px]"
        >
          <div className="flex flex-wrap items-start justify-between gap-2">
            <div className="flex min-w-0 items-start gap-2">
              <CheckCircle2
                className="mt-0.5 size-4 shrink-0 text-[var(--status-normal)]"
                aria-hidden="true"
              />
              <div className="min-w-0 space-y-0.5">
                <p className="font-semibold text-[var(--foreground)]">
                  历史补传已入队 {lastHistoryResult.enqueued} 项（非已完成同步）
                </p>
                <p className="text-[12px] text-[var(--muted-foreground)]">
                  批次{' '}
                  <code className="font-mono-tech text-[var(--foreground)]">
                    {lastHistoryResult.batchId || '—'}
                  </code>{' '}
                  · 目标节点{' '}
                  <code className="font-mono-tech text-[var(--foreground)]">
                    {lastHistoryResult.nodeId || '—'}
                  </code>{' '}
                  · 扫描 {lastHistoryResult.scanned} 项。入队仅表示已排入后台补传队列，最终结果以队列逐项完成状态为准。
                </p>
              </div>
            </div>
            <div className="flex shrink-0 flex-wrap items-center gap-1.5">
              {canJumpJ10 && lastHistoryResult.operationId && (
                <Button
                  type="button"
                  variant="outline"
                  size="xs"
                  data-testid="j10-history-task-log-btn"
                  onClick={() =>
                    handleJumpToTaskLogOperation(lastHistoryResult.operationId!)
                  }
                >
                  <ClipboardList className="size-3" aria-hidden="true" />
                  <span>在任务日志中查看本次操作</span>
                </Button>
              )}
              <Button
                type="button"
                variant="ghost"
                size="xs"
                onClick={() => setLastHistoryResult(null)}
              >
                关闭提示
              </Button>
            </div>
          </div>

          <dl className="grid grid-cols-2 gap-2 border-t border-[var(--border)]/70 pt-2 text-[11.5px] sm:grid-cols-3 lg:grid-cols-6">
            <div>
              <dt className="text-[var(--muted-foreground)]">已同步跳过</dt>
              <dd className="font-medium num-tabular text-[var(--foreground)]">
                {lastHistoryResult.skippedAlreadySynced}
              </dd>
            </div>
            <div>
              <dt className="text-[var(--muted-foreground)]">已在队列跳过</dt>
              <dd className="font-medium num-tabular text-[var(--foreground)]">
                {lastHistoryResult.skippedAlreadyQueued}
              </dd>
            </div>
            <div>
              <dt className="text-[var(--muted-foreground)]">无本地原图</dt>
              <dd className="font-medium num-tabular text-[var(--foreground)]">
                {lastHistoryResult.skippedNoLocal}
              </dd>
            </div>
            <div>
              <dt className="text-[var(--muted-foreground)]">非系统归属</dt>
              <dd className="font-medium num-tabular text-[var(--foreground)]">
                {lastHistoryResult.skippedUnowned}
              </dd>
            </div>
            <div>
              <dt className="text-[var(--muted-foreground)]">已过期跳过</dt>
              <dd className="font-medium num-tabular text-[var(--foreground)]">
                {lastHistoryResult.skippedExpired}
              </dd>
            </div>
            <div>
              <dt className="text-[var(--muted-foreground)]">归属其他节点</dt>
              <dd className="font-medium num-tabular text-[var(--foreground)]">
                {lastHistoryResult.skippedOtherNode}
              </dd>
            </div>
          </dl>
        </section>
      )}

      {/* 重试结果回执 + J10 入口 */}
      {lastRetryResult && (
        <div
          role="status"
          data-testid="retry-sync-result-banner"
          className="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-[var(--border)] bg-[var(--card)] px-3.5 py-2.5 text-[12.5px]"
        >
          <div className="flex min-w-0 items-center gap-2">
            <Info className="size-4 shrink-0 text-[var(--primary-text)]" aria-hidden="true" />
            <span>
              {lastRetryResult.modeLabel}：已重新入队{' '}
              <strong className="num-tabular">
                {lastRetryResult.result.retried}
              </strong>{' '}
              条作业（后台异步执行，非已完成同步）。
            </span>
          </div>
          <div className="flex shrink-0 items-center gap-1.5">
            {canJumpJ10 && lastRetryResult.result.operationId && (
              <Button
                type="button"
                variant="outline"
                size="xs"
                data-testid="j10-retry-task-log-btn"
                onClick={() =>
                  handleJumpToTaskLogOperation(
                    lastRetryResult.result.operationId!,
                  )
                }
              >
                <ClipboardList className="size-3" aria-hidden="true" />
                <span>在任务日志中查看本次操作</span>
              </Button>
            )}
            <Button
              type="button"
              variant="ghost"
              size="xs"
              onClick={() => setLastRetryResult(null)}
            >
              关闭
            </Button>
          </div>
        </div>
      )}

      {/* 写操作结果未知 / 维护态持久化告警横幅（绝不诱导重复提交，提供刷新核对入口） */}
      {syncWriteAlert && (
        <div
          role="alert"
          data-testid="sync-write-alert-banner"
          className="flex flex-wrap items-start justify-between gap-2 rounded-xl border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/65 px-3.5 py-2.5 text-[12.5px]"
        >
          <div className="flex min-w-0 flex-1 items-start gap-2">
            <ShieldAlert
              className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
              aria-hidden="true"
            />
            <div className="min-w-0 space-y-0.5">
              <p className="font-semibold text-[var(--foreground)]">
                {syncWriteAlert.kind === 'outcome_unknown'
                  ? `${syncWriteAlert.actionLabel}结果未知，请先刷新队列核对，切勿盲目重试`
                  : `${syncWriteAlert.actionLabel}未执行（系统处于维护态或同步已暂停）`}
              </p>
              <p className="break-all text-[12px] text-[var(--muted-foreground)]">
                {syncWriteAlert.message}
              </p>
            </div>
          </div>
          <div className="flex shrink-0 items-center gap-1.5">
            <Button
              type="button"
              variant="outline"
              size="xs"
              onClick={() =>
                void Promise.allSettled([loadSyncJobs(), loadSyncStatus()])
              }
            >
              刷新队列核对
            </Button>
            <Button
              type="button"
              variant="ghost"
              size="xs"
              onClick={() => setSyncWriteAlert(null)}
            >
              关闭
            </Button>
          </div>
        </div>
      )}

      {/* 节点停用暂停语义提醒（强调不计入成功） */}
      {totalPausedCount > 0 && (
        <div
          role="note"
          className="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/45 px-3.5 py-2 text-[12px] text-[var(--foreground)]"
        >
          <div className="flex min-w-0 items-center gap-2">
            <PauseCircle
              className="size-4 shrink-0 text-[var(--status-limited)]"
              aria-hidden="true"
            />
            <span>
              当前有 <strong className="num-tabular">{totalPausedCount}</strong>{' '}
              条作业因目标 WebDAV 节点停用处于「节点已停用暂停」状态（不计入成功，也不会自动改投其他节点）；重新启用对应节点后将自动恢复。
            </span>
          </div>
          {onNavigateToNodes && (
            <Button
              type="button"
              variant="outline"
              size="xs"
              onClick={onNavigateToNodes}
            >
              <ExternalLink className="size-3" aria-hidden="true" />
              <span>前往节点配置</span>
            </Button>
          )}
        </div>
      )}

      {/* 同范围刷新错误横幅（保旧表并锁写） */}
      {isRefreshError && (
        <div
          role="alert"
          className="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/60 px-3.5 py-2.5 text-[12.5px]"
        >
          <div className="flex items-center gap-2">
            <ShieldAlert
              className="size-4 shrink-0 text-[var(--status-abnormal)]"
              aria-hidden="true"
            />
            <span>
              刷新同步队列失败：{jobsError}（已保留旧列表并暂时锁定重试操作）
            </span>
          </div>
          <Button
            type="button"
            variant="outline"
            size="xs"
            onClick={() => void loadSyncJobs()}
          >
            重试加载
          </Button>
        </div>
      )}

      {/* 4. 同步作业分页表（桌面表格 / 窄屏卡片流，零横向页面溢出） */}
      <section
        aria-label="同步作业列表"
        className="overflow-hidden rounded-xl border border-[var(--border)] bg-[var(--card)] shadow-[var(--shadow-sm)]"
      >
        {showSkeleton ? (
          <div
            aria-label="正在加载同步作业骨架"
            className="space-y-2 p-4"
          >
            {Array.from({ length: 5 }, (_, idx) => (
              <div key={idx} className="console-skeleton h-10 w-full rounded-md" />
            ))}
          </div>
        ) : jobsError && !jobsData ? (
          <div
            role="alert"
            className="flex flex-col items-center justify-center gap-3 px-6 py-12 text-center"
          >
            <AlertTriangle
              className="size-7 text-[var(--status-abnormal)]"
              aria-hidden="true"
            />
            <p className="text-[14px] font-semibold text-[var(--foreground)]">
              加载同步作业队列失败
            </p>
            <p className="text-[12.5px] text-[var(--muted-foreground)]">
              {jobsError}
            </p>
            <Button
              type="button"
              variant="primary"
              size="sm"
              onClick={() => void loadSyncJobs()}
            >
              重新加载
            </Button>
          </div>
        ) : jobsData && items.length === 0 ? (
          activeJ09?.rel ? (
            <div
              role="status"
              data-testid="j09-empty-present-state"
              className="flex flex-col items-center justify-center gap-3 px-6 py-12 text-center"
            >
              <Info
                className="size-8 text-[var(--primary-text)]"
                aria-hidden="true"
              />
              <div className="max-w-md space-y-1">
                <p className="text-[14.5px] font-semibold text-[var(--foreground)]">
                  该图片当前已不在同步队列中
                </p>
                <p className="break-all text-[12.5px] text-[var(--muted-foreground)]">
                  目标路径{' '}
                  <code className="font-mono-tech text-[var(--foreground)]">
                    {activeJ09.rel}
                  </code>{' '}
                  当前无挂起或失败同步作业（可能已完成同步、已清理或尚未触发补传）。
                </p>
              </div>
              <div className="flex flex-wrap items-center justify-center gap-2">
                {onReturnToGallery && (
                  <Button
                    type="button"
                    variant="primary"
                    size="sm"
                    onClick={onReturnToGallery}
                  >
                    <ArrowLeft className="size-3.5" aria-hidden="true" />
                    <span>返回图片管理</span>
                  </Button>
                )}
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  onClick={handleClearFilters}
                >
                  查看全部同步队列
                </Button>
              </div>
            </div>
          ) : (
            <EmptyState
              variant="table"
              framed={false}
              tone="neutral"
              title={
                hasActiveFilters ? '没有符合条件的同步作业' : '同步队列为空'
              }
              description={
                hasActiveFilters
                  ? '当前筛选条件下没有匹配的同步任务，请调整或清除筛选条件。'
                  : '当前暂无待处理、失败或历史补传同步作业。'
              }
              className="min-h-[260px]"
            />
          )
        ) : isMobile ? (
          <div className="divide-y divide-[var(--border)]">
            {items.map((job) => {
              const retryable = isRetryableJob(job)
              const checked = selectedSet.has(job.jobId)
              const isRowRetrying = retryingJobId === job.jobId
              return (
                <article
                  key={job.jobId}
                  className="space-y-2 p-3.5 text-[12.5px]"
                >
                  <div className="flex items-start justify-between gap-2">
                    <div className="flex min-w-0 items-center gap-2">
                      <input
                        type="checkbox"
                        aria-label={`选择作业 ${job.jobId}`}
                        checked={checked}
                        disabled={
                          !retryable ||
                          isRefreshError ||
                          maintenanceMode ||
                          bulkRetrying ||
                          Boolean(retryingJobId)
                        }
                        onChange={() => handleToggleSelectRow(job.jobId)}
                        className="size-4 rounded border-[var(--border-strong)] accent-[var(--primary)]"
                      />
                      <Badge variant={syncJobStatusBadgeVariant(job.status)}>
                        {formatSyncJobStatusLabel(job.status)}
                      </Badge>
                      <span className="text-[11.5px] text-[var(--muted-foreground)]">
                        {formatSyncSourceKindLabel(job.sourceKind)}
                      </span>
                    </div>
                    <span className="shrink-0 text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                      {job.attempts}/{job.maxAttempts} 次
                    </span>
                  </div>

                  <p className="font-mono-tech break-all text-[12px] text-[var(--foreground)]">
                    {job.rel}
                  </p>

                  <div className="flex flex-wrap gap-x-3 gap-y-1 text-[11.5px] text-[var(--muted-foreground)]">
                    <span className="break-all">节点：{job.nodeId}</span>
                    {job.batchId && (
                      <span className="break-all">批次：{job.batchId}</span>
                    )}
                    <span className="break-all">ID：{job.jobId}</span>
                  </div>

                  {job.lastError && (
                    <p className="break-all rounded-md bg-[var(--status-abnormal-bg)]/50 px-2.5 py-1.5 text-[11.5px] text-[var(--status-abnormal)]">
                      {job.lastError}
                    </p>
                  )}

                  <div className="flex items-center justify-between gap-2 pt-1">
                    <span className="text-[11px] text-[var(--subtle-foreground)] num-tabular">
                      {formatReplicaDateTime(job.updatedAt)}
                    </span>
                    {retryable ? (
                      <Button
                        type="button"
                        variant="outline"
                        size="xs"
                        disabled={
                          isRowRetrying ||
                          bulkRetrying ||
                          isRefreshError ||
                          maintenanceMode
                        }
                        onClick={() => void handleRetrySingleJob(job)}
                      >
                        {isRowRetrying ? (
                          <Loader2
                            className="size-3 animate-spin"
                            aria-hidden="true"
                          />
                        ) : (
                          <RotateCcw className="size-3" aria-hidden="true" />
                        )}
                        <span>重试</span>
                      </Button>
                    ) : job.status === 'paused_node_disabled' ? (
                      <span className="text-[11px] text-[var(--status-limited)]">
                        需先启用节点
                      </span>
                    ) : null}
                  </div>
                </article>
              )
            })}
          </div>
        ) : (
          <div className="console-scroll overflow-x-auto">
            <table className="w-full min-w-[780px] border-collapse text-left text-[13px]">
              <thead className="border-b border-[var(--border)] bg-[var(--canvas)]/65 text-[12px] text-[var(--muted-foreground)]">
                <tr>
                  <th className="w-10 px-3 py-2.5">
                    <input
                      type="checkbox"
                      aria-label="全选当前页失败作业"
                      checked={allPageRetryableSelected}
                      disabled={
                        retryableItemsInPage.length === 0 ||
                        isRefreshError ||
                        maintenanceMode ||
                        bulkRetrying ||
                        Boolean(retryingJobId)
                      }
                      onChange={handleToggleSelectAllPage}
                      className="size-4 rounded border-[var(--border-strong)] accent-[var(--primary)]"
                    />
                  </th>
                  <th className="px-3 py-2.5 font-medium">状态</th>
                  <th className="px-3 py-2.5 font-medium">图片相对路径 / 作业 ID</th>
                  <th className="px-3 py-2.5 font-medium">目标节点 / 批次</th>
                  <th className="px-3 py-2.5 font-medium">来源</th>
                  <th className="px-3 py-2.5 font-medium">尝试</th>
                  <th className="px-3 py-2.5 font-medium">最近错误（已脱敏）</th>
                  <th className="px-3 py-2.5 font-medium">更新时间</th>
                  <th className="px-3 py-2.5 text-right font-medium">操作</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-[var(--border)]/70">
                {items.map((job) => {
                  const retryable = isRetryableJob(job)
                  const checked = selectedSet.has(job.jobId)
                  const isRowRetrying = retryingJobId === job.jobId
                  return (
                    <tr
                      key={job.jobId}
                      className="transition-colors hover:bg-[var(--hover)]/50"
                    >
                      <td className="px-3 py-2.5 align-top">
                        <input
                          type="checkbox"
                          aria-label={`选择作业 ${job.jobId}`}
                          checked={checked}
                          disabled={
                            !retryable ||
                            isRefreshError ||
                            maintenanceMode ||
                            bulkRetrying ||
                            Boolean(retryingJobId)
                          }
                          onChange={() => handleToggleSelectRow(job.jobId)}
                          className="mt-0.5 size-4 rounded border-[var(--border-strong)] accent-[var(--primary)]"
                        />
                      </td>
                      <td className="px-3 py-2.5 align-top whitespace-nowrap">
                        <Badge variant={syncJobStatusBadgeVariant(job.status)}>
                          {formatSyncJobStatusLabel(job.status)}
                        </Badge>
                      </td>
                      <td className="max-w-[260px] px-3 py-2.5 align-top">
                        <p className="font-mono-tech break-all text-[12px] text-[var(--foreground)]">
                          {job.rel}
                        </p>
                        <p className="font-mono-tech mt-0.5 break-all text-[11px] text-[var(--muted-foreground)]">
                          {job.jobId}
                        </p>
                      </td>
                      <td className="max-w-[180px] px-3 py-2.5 align-top">
                        <p className="font-mono-tech break-all text-[12px] text-[var(--foreground)]">
                          {job.nodeId}
                        </p>
                        {job.batchId && (
                          <p className="font-mono-tech mt-0.5 break-all text-[11px] text-[var(--muted-foreground)]">
                            {job.batchId}
                          </p>
                        )}
                      </td>
                      <td className="px-3 py-2.5 align-top whitespace-nowrap text-[12px] text-[var(--muted-foreground)]">
                        {formatSyncSourceKindLabel(job.sourceKind)}
                      </td>
                      <td className="px-3 py-2.5 align-top whitespace-nowrap text-[12px] num-tabular text-[var(--foreground)]">
                        {job.attempts} / {job.maxAttempts}
                      </td>
                      <td className="max-w-[240px] px-3 py-2.5 align-top">
                        {job.lastError ? (
                          <p className="break-all text-[12px] text-[var(--status-abnormal)]">
                            {job.lastError}
                          </p>
                        ) : (
                          <span className="text-[12px] text-[var(--subtle-foreground)]">
                            —
                          </span>
                        )}
                      </td>
                      <td className="px-3 py-2.5 align-top whitespace-nowrap text-[12px] num-tabular text-[var(--muted-foreground)]">
                        {formatReplicaDateTime(job.updatedAt)}
                      </td>
                      <td className="px-3 py-2.5 text-right align-top whitespace-nowrap">
                        {retryable ? (
                          <Button
                            type="button"
                            variant="outline"
                            size="xs"
                            disabled={
                              isRowRetrying ||
                              bulkRetrying ||
                              isRefreshError ||
                              maintenanceMode
                            }
                            onClick={() => void handleRetrySingleJob(job)}
                          >
                            {isRowRetrying ? (
                              <Loader2
                                className="size-3 animate-spin"
                                aria-hidden="true"
                              />
                            ) : (
                              <RotateCcw className="size-3" aria-hidden="true" />
                            )}
                            <span>重试</span>
                          </Button>
                        ) : job.status === 'paused_node_disabled' ? (
                          <span className="text-[11.5px] text-[var(--status-limited)]">
                            节点已停用
                          </span>
                        ) : (
                          <span className="text-[11.5px] text-[var(--subtle-foreground)]">
                            —
                          </span>
                        )}
                      </td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}
      </section>

      {/* 5. 底部统一分页器（50 / 100 / 200，完整支持 >50 失败分页） */}
      <DataTablePagination
        page={jobsData?.page ?? page}
        pageSize={pageSize}
        total={jobsData?.total ?? 0}
        itemCount={items.length}
        pageSizes={ALLOWED_STORAGE_SYNC_JOBS_PAGE_SIZES}
        disabled={jobsLoading || !jobsData}
        ariaLabel="同步队列分页"
        navAriaLabel="同步队列分页导航"
        onPageChange={(nextPage) =>
          onUpdateUrlSearch(
            buildStorageSyncUrlSearch({
              status: statusFilter,
              nodeId: nodeIdFilter,
              sourceKind: sourceKindFilter,
              page: nextPage,
              pageSize,
            }),
          )
        }
        onPageSizeChange={(nextRaw) => {
          const valid = parseStorageSyncJobsPageSize(nextRaw)
          if (!valid || valid === pageSize) return
          writeStorageSyncJobsPageSizePreference(valid)
          onUpdateUrlSearch(
            buildStorageSyncUrlSearch({
              status: statusFilter,
              nodeId: nodeIdFilter,
              sourceKind: sourceKindFilter,
              page: 1,
              pageSize: valid,
            }),
          )
        }}
      />

      {/* 二次确认：历史图片补传（仅允许选择已启用节点） */}
      <ConfirmActionDialog
        open={confirmIntent?.kind === 'history'}
        onOpenChange={(open) => {
          if (!open) setConfirmIntent(null)
        }}
        title="发起历史图片补传"
        description="扫描本地有效原图并将尚未同步至目标节点的记录加入后台补传队列。该操作仅执行入队，不代表立即可读完成。"
        warningNote="已停用的 WebDAV 节点不可选；归属其他节点、已同步或非系统归属图片将自动跳过并统计。"
        confirmLabel="确认发起补传"
        submittingLabel="入队中…"
        submitting={historySubmitting}
        confirmDisabled={!resolvedHistoryNodeId}
        onConfirm={handleConfirmHistorySync}
      >
        <div className="space-y-1.5">
          <span className="block text-[12.5px] font-medium text-[var(--foreground)]">
            目标 WebDAV 节点（仅已启用节点可选）
          </span>
          <SearchableSelect
            value={resolvedHistoryNodeId}
            onValueChange={(nextId) => {
              const target = storageNodes.find((n) => n.id === nextId)
              if (target && !target.enabled) return
              setHistoryNodeId(nextId)
            }}
            options={historyTargetNodeOptions}
            placeholder="请选择已启用的目标节点"
            searchPlaceholder="搜索节点…"
            emptyText="无可用启用节点"
            ariaLabel="历史补传目标节点"
            searchThreshold={8}
            className="w-full"
          />
        </div>
      </ConfirmActionDialog>

      {/* 二次确认：重试全部失败任务 */}
      <ConfirmActionDialog
        open={confirmIntent?.kind === 'retry_all'}
        onOpenChange={(open) => {
          if (!open) setConfirmIntent(null)
        }}
        title="重试全部失败同步任务"
        description="该高危操作会将队列中所有处于「失败」状态的同步作业重新排入后台队列执行补传。"
        summaryItems={
          confirmIntent?.kind === 'retry_all'
            ? [
                {
                  label: '待重新入队失败任务',
                  value: `${confirmIntent.failedCount} 条`,
                  tone: 'danger',
                },
                {
                  label: '节点停用暂停任务（本次不重试）',
                  value: `${confirmIntent.pausedCount} 条`,
                  tone: confirmIntent.pausedCount > 0 ? 'warning' : 'default',
                },
              ]
            : undefined
        }
        warningNote="处于「节点已停用暂停」状态的任务不会随本次操作重试，也不会转移至其他节点；本次操作将记入任务日志审计。"
        confirmLabel="确认全部重试"
        submittingLabel="提交中…"
        confirmVariant="destructive"
        submitting={bulkRetrying}
        onConfirm={handleConfirmRetryAll}
      />
    </div>
  )
}
