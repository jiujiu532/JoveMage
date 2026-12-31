import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  AlertTriangle,
  CheckCircle2,
  Database,
  HardDrive,
  Loader2,
  PauseCircle,
  RefreshCw,
  RotateCcw,
  ShieldAlert,
  Trash2,
  UploadCloud,
} from 'lucide-react'
import { toast } from 'sonner'
import type {
  ImageStorageNodeItem,
  ImageStorageSummary,
  StorageReconcileResult,
  StorageRetentionRunResult,
  StorageSyncErrorItem,
  StorageSyncHistoryResult,
  StorageSyncStatusSnapshot,
} from '@/contracts/console'
import { isAbortError } from '@/api/http'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import { onForcedNavigationBypass } from '@/hooks/useUnsavedGuard'
import { formatReplicaDateTime, sanitizeSyncError } from '@/lib/mediaReplica'
import { cn } from '@/lib/utils'
import { ConfirmActionDialog } from '@/components/console/ConfirmActionDialog'
import { EmptyState } from '@/components/console/EmptyState'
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
import { StretchSwitch } from '@/components/ui/stretch-switch'
import {
  classifyGalleryError,
  formatGalleryBytes,
  formatGalleryMb,
  hasActiveStorageSyncWork,
  isMaintenanceError,
  resolvePreferredHistoryTargetNode,
  restoreModalReturnFocus,
} from './galleryHelpers'

export interface GalleryStorageModalProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  storageSummary: ImageStorageSummary | null
  filteredTotal: number
  filteredTotalSize: number
  onStorageSummaryUpdated: (summary: ImageStorageSummary | null) => void
  onSyncStatusUpdated: (status: StorageSyncStatusSnapshot | null) => void
  onGalleryChanged: () => void | Promise<unknown>
  onMaintenanceDetected?: () => void
}

type StorageConfirmIntent =
  | {
      readonly kind: 'history'
      readonly node: ImageStorageNodeItem
      readonly usedFallbackDefault: boolean
    }
  | {
      readonly kind: 'retry_all'
      readonly failedCount: number
      readonly pausedNodeDisabledCount: number
    }
  | {
      readonly kind: 'retention'
    }

type ActiveWriteKind =
  | 'history'
  | 'retry_all'
  | 'retry_job'
  | 'reconcile'
  | 'retention'
  | null

interface ActionFeedback {
  readonly tone: 'success' | 'warning' | 'error'
  readonly title: string
  readonly message: string
}

const POLL_INTERVAL_MS = 3000
const RECONCILE_ALL_NODES_VALUE = '__all_enabled_nodes__'

function formatSourceKindLabel(sourceKind: string): string {
  const normalized = sourceKind.trim().toLowerCase()
  if (normalized === 'staging') return '暂存补传'
  if (normalized === 'history') return '历史补传'
  if (normalized === 'local') return '双存储同步'
  return normalized
}

function isPausedNodeDisabledError(item: StorageSyncErrorItem): boolean {
  return item.status.trim().toLowerCase() === 'paused_node_disabled'
}

function errorItemKey(item: StorageSyncErrorItem, idx: number): string {
  return item.jobId.trim() || `${item.rel}-${item.nodeId}-${item.updatedAt}-${idx}`
}

function renderNullableMetric(value: number | null): string {
  return value === null ? '未执行/未返回' : String(value)
}

function isDocumentVisible(): boolean {
  return (
    typeof document === 'undefined' || document.visibilityState !== 'hidden'
  )
}

/**
 * 多副本存储运维弹层：
 * - 打开时并行独立读取同步状态（省略 batchId 恢复最近活跃批次）、白名单存储节点切片与磁盘摘要；
 * - 单飞 `setTimeout(3000)` 轮询仅在弹层打开、非维护、非暂停且有进行中任务时运行，收尾自动刷新图库与磁盘摘要；
 * - 严格区分节点停用、队列暂停、503 全局维护三态；
 * - 历史补传、全量重试、实际保留清理均经独立 `ConfirmActionDialog` 二次确认；单作业重试缺 `jobId` 直接禁用绝不降级全量。
 */
export function GalleryStorageModal({
  open,
  onOpenChange,
  storageSummary,
  filteredTotal,
  filteredTotalSize,
  onStorageSummaryUpdated,
  onSyncStatusUpdated,
  onGalleryChanged,
  onMaintenanceDetected,
}: GalleryStorageModalProps) {
  const { auth, dataSource } = useConsoleServices()
  const session = useAuthSession()

  const canSyncHistory = typeof dataSource.startStorageSyncHistory === 'function'
  const canRetrySync = typeof dataSource.retryStorageSync === 'function'
  const canReconcile = typeof dataSource.reconcileImageStorage === 'function'
  const canRunRetention = typeof dataSource.runImageRetention === 'function'

  // 独立读状态
  const [summaryLoading, setSummaryLoading] = useState(false)
  const [summaryError, setSummaryError] = useState('')

  const [syncStatus, setSyncStatus] =
    useState<StorageSyncStatusSnapshot | null>(null)
  const [syncLoading, setSyncLoading] = useState(false)
  const [syncError, setSyncError] = useState('')
  const [pollingArmed, setPollingArmed] = useState(false)

  const [storageNodes, setStorageNodes] = useState<ImageStorageNodeItem[]>([])
  const [defaultNodeId, setDefaultNodeId] = useState('')
  const [selectedHistoryNodeId, setSelectedHistoryNodeId] = useState('')
  const [nodesLoading, setNodesLoading] = useState(false)
  const [nodesError, setNodesError] = useState('')

  const [maintenanceMode, setMaintenanceMode] = useState(false)
  const [manualRefreshAllLoading, setManualRefreshAllLoading] = useState(false)
  const [manualSyncRefreshing, setManualSyncRefreshing] = useState(false)
  const isPolling = open && pollingArmed && !maintenanceMode

  // 写操作与结果状态
  const [activeWrite, setActiveWrite] = useState<ActiveWriteKind>(null)
  const [retryingJobKey, setRetryingJobKey] = useState('')
  const [confirmIntent, setConfirmIntent] =
    useState<StorageConfirmIntent | null>(null)
  const [feedback, setFeedback] = useState<ActionFeedback | null>(null)
  const [followUpWarning, setFollowUpWarning] = useState('')

  const [verifyRemoteOnReconcile, setVerifyRemoteOnReconcile] = useState(false)
  const [reconcileNodeId, setReconcileNodeId] = useState(
    RECONCILE_ALL_NODES_VALUE,
  )

  const [lastHistoryResult, setLastHistoryResult] =
    useState<StorageSyncHistoryResult | null>(null)
  const [lastReconcileResult, setLastReconcileResult] =
    useState<StorageReconcileResult | null>(null)
  const [lastRetentionResult, setLastRetentionResult] =
    useState<StorageRetentionRunResult | null>(null)

  // 生命周期、并发控制与单飞轮询引用
  const mountedRef = useRef(true)
  const openRef = useRef(open)
  const maintenanceModeRef = useRef(maintenanceMode)
  const sessionEpochRef = useRef(session.sessionEpoch)
  const modalRunIdRef = useRef(0)
  const pollTimerRef = useRef<number | null>(null)
  const syncAbortRef = useRef<AbortController | null>(null)
  const summaryAbortRef = useRef<AbortController | null>(null)
  const nodesAbortRef = useRef<AbortController | null>(null)
  const writeAbortRef = useRef<AbortController | null>(null)
  const syncInFlightRef = useRef(false)
  const writeInFlightRef = useRef(false)
  const hadActiveWorkRef = useRef(false)
  const pausedByHiddenRef = useRef(false)
  const trackedBatchIdRef = useRef('')

  const returnFocusRef = useRef<HTMLElement | null>(null)
  const wasOpenRef = useRef(false)
  const handledCloseFocusRef = useRef(false)

  const onStorageSummaryUpdatedRef = useRef(onStorageSummaryUpdated)
  const onSyncStatusUpdatedRef = useRef(onSyncStatusUpdated)
  const onGalleryChangedRef = useRef(onGalleryChanged)
  const onMaintenanceDetectedRef = useRef(onMaintenanceDetected)

  useEffect(() => {
    openRef.current = open
    maintenanceModeRef.current = maintenanceMode
    sessionEpochRef.current = session.sessionEpoch
    onStorageSummaryUpdatedRef.current = onStorageSummaryUpdated
    onSyncStatusUpdatedRef.current = onSyncStatusUpdated
    onGalleryChangedRef.current = onGalleryChanged
    onMaintenanceDetectedRef.current = onMaintenanceDetected
  })

  const clearPollTimerOnly = useCallback(() => {
    if (pollTimerRef.current !== null) {
      window.clearTimeout(pollTimerRef.current)
      pollTimerRef.current = null
    }
  }, [])

  const clearPollTimer = useCallback(() => {
    clearPollTimerOnly()
    setPollingArmed(false)
  }, [clearPollTimerOnly])

  const stopAllReadsAndPollingRefsOnly = useCallback(() => {
    modalRunIdRef.current += 1
    clearPollTimerOnly()
    syncAbortRef.current?.abort()
    syncAbortRef.current = null
    summaryAbortRef.current?.abort()
    summaryAbortRef.current = null
    nodesAbortRef.current?.abort()
    nodesAbortRef.current = null
    syncInFlightRef.current = false
    hadActiveWorkRef.current = false
    pausedByHiddenRef.current = false
  }, [clearPollTimerOnly])

  const stopAllReadsAndPolling = useCallback(() => {
    stopAllReadsAndPollingRefsOnly()
    setPollingArmed(false)
  }, [stopAllReadsAndPollingRefsOnly])

  const abortActiveWrite = useCallback(() => {
    writeAbortRef.current?.abort()
    writeAbortRef.current = null
    writeInFlightRef.current = false
  }, [])

  const enterMaintenanceMode = useCallback(() => {
    clearPollTimer()
    syncAbortRef.current?.abort()
    syncAbortRef.current = null
    syncInFlightRef.current = false
    hadActiveWorkRef.current = false
    pausedByHiddenRef.current = false
    maintenanceModeRef.current = true
    setMaintenanceMode(true)
    setConfirmIntent(null)
    onMaintenanceDetectedRef.current?.()
  }, [clearPollTimer])

  // 节点预选解析
  const nodeResolution = useMemo(
    () =>
      resolvePreferredHistoryTargetNode({
        nodes: storageNodes,
        defaultNodeId,
        currentSelectedNodeId: selectedHistoryNodeId,
      }),
    [storageNodes, defaultNodeId, selectedHistoryNodeId],
  )

  const enabledNodes = nodeResolution.enabledNodes
  const effectiveSelectedNode = nodeResolution.selectedNode
  const effectiveSelectedNodeId = nodeResolution.selectedNodeId

  const fetchSummary = useCallback(
    async (
      runId: number,
      startEpoch: number,
      options?: { silent?: boolean },
    ): Promise<boolean> => {
      if (typeof dataSource.getImageStorageSummary !== 'function') return false
      const silent = options?.silent ?? false
      summaryAbortRef.current?.abort()
      const controller = new AbortController()
      summaryAbortRef.current = controller
      if (!silent) {
        setSummaryLoading(true)
        setSummaryError('')
      }
      try {
        const res = await dataSource.getImageStorageSummary(controller.signal)
        if (
          !mountedRef.current ||
          !openRef.current ||
          runId !== modalRunIdRef.current ||
          startEpoch !== sessionEpochRef.current ||
          controller.signal.aborted
        ) {
          return false
        }
        setSummaryError('')
        onStorageSummaryUpdatedRef.current(res)
        return true
      } catch (err) {
        if (
          isAbortError(err) ||
          !mountedRef.current ||
          runId !== modalRunIdRef.current ||
          startEpoch !== sessionEpochRef.current
        ) {
          return false
        }
        if (isMaintenanceError(err)) {
          enterMaintenanceMode()
          return false
        }
        if (!silent) {
          const classified = classifyGalleryError(
            err,
            '读取磁盘与图库空间摘要失败',
          )
          setSummaryError(classified.message)
        }
        return false
      } finally {
        if (summaryAbortRef.current === controller) {
          summaryAbortRef.current = null
        }
        if (mountedRef.current && runId === modalRunIdRef.current && !silent) {
          setSummaryLoading(false)
        }
      }
    },
    [dataSource, enterMaintenanceMode],
  )

  const fetchNodes = useCallback(
    async (runId: number, startEpoch: number): Promise<boolean> => {
      if (typeof dataSource.getImageStorageNodes !== 'function') {
        setStorageNodes([])
        setDefaultNodeId('')
        setSelectedHistoryNodeId('')
        setNodesError('当前数据源未提供存储节点配置读取接口，历史补传已禁用。')
        return false
      }
      nodesAbortRef.current?.abort()
      const controller = new AbortController()
      nodesAbortRef.current = controller
      setNodesLoading(true)
      setNodesError('')
      try {
        const snapshot = await dataSource.getImageStorageNodes(
          controller.signal,
        )
        if (
          !mountedRef.current ||
          !openRef.current ||
          runId !== modalRunIdRef.current ||
          startEpoch !== sessionEpochRef.current ||
          controller.signal.aborted
        ) {
          return false
        }
        const nextNodes = Array.isArray(snapshot.nodes) ? snapshot.nodes : []
        const nextDefault = String(snapshot.defaultNodeId ?? '').trim()
        setStorageNodes(nextNodes)
        setDefaultNodeId(nextDefault)
        setSelectedHistoryNodeId((prev) => {
          const resolved = resolvePreferredHistoryTargetNode({
            nodes: nextNodes,
            defaultNodeId: nextDefault,
            currentSelectedNodeId: prev,
          })
          return resolved.selectedNodeId
        })
        return true
      } catch (err) {
        if (
          isAbortError(err) ||
          !mountedRef.current ||
          runId !== modalRunIdRef.current ||
          startEpoch !== sessionEpochRef.current
        ) {
          return false
        }
        // 节点读取失败必须立即清空旧节点列表，仅禁用历史补传提交，绝不拖垮图库或其他状态
        setStorageNodes([])
        setDefaultNodeId('')
        setSelectedHistoryNodeId('')
        if (isMaintenanceError(err)) {
          enterMaintenanceMode()
          return false
        }
        const classified = classifyGalleryError(
          err,
          '读取存储节点配置失败，已禁用历史补传提交；不影响查看磁盘与同步状态。',
        )
        setNodesError(classified.message)
        return false
      } finally {
        if (nodesAbortRef.current === controller) {
          nodesAbortRef.current = null
        }
        if (mountedRef.current && runId === modalRunIdRef.current) {
          setNodesLoading(false)
        }
      }
    },
    [dataSource, enterMaintenanceMode],
  )

  const fetchSyncStatusRef = useRef<
    (options: {
      runId: number
      startEpoch: number
      silent?: boolean
      omitBatchId?: boolean
      explicitBatchId?: string
    }) => Promise<boolean>
  >(async () => false)

  const fetchSyncStatus = useCallback(
    async (options: {
      runId: number
      startEpoch: number
      silent?: boolean
      omitBatchId?: boolean
      explicitBatchId?: string
    }): Promise<boolean> => {
      const { runId, startEpoch, silent = false, omitBatchId = false, explicitBatchId } =
        options
      if (typeof dataSource.getStorageSyncStatus !== 'function') return false
      if (silent && syncInFlightRef.current) return false

      clearPollTimer()
      syncAbortRef.current?.abort()
      const controller = new AbortController()
      syncAbortRef.current = controller
      syncInFlightRef.current = true
      if (!silent) {
        setSyncLoading(true)
        setSyncError('')
      }

      const effectiveBatchId = omitBatchId
        ? ''
        : (explicitBatchId ?? trackedBatchIdRef.current).trim()

      try {
        const nextStatus = await dataSource.getStorageSyncStatus(
          effectiveBatchId ? { batchId: effectiveBatchId } : undefined,
          controller.signal,
        )
        if (
          !mountedRef.current ||
          !openRef.current ||
          runId !== modalRunIdRef.current ||
          startEpoch !== sessionEpochRef.current ||
          controller.signal.aborted
        ) {
          return false
        }

        maintenanceModeRef.current = false
        setMaintenanceMode(false)
        setSyncError('')
        setSyncStatus(nextStatus)
        if (nextStatus.activeBatchId) {
          trackedBatchIdRef.current = nextStatus.activeBatchId
        }
        onSyncStatusUpdatedRef.current(nextStatus)

        const activeNow = hasActiveStorageSyncWork(nextStatus)
        const justFinishedWork =
          hadActiveWorkRef.current && !activeNow && !nextStatus.paused
        hadActiveWorkRef.current = activeNow

        if (justFinishedWork) {
          void Promise.resolve(onGalleryChangedRef.current()).catch(() => undefined)
          // 后台 3s 轮询收尾使用静默刷新，绝不触发手动「刷新全部状态」按钮旋转
          void fetchSummary(runId, startEpoch, { silent: true })
        }

        // 单飞轮询：严格在本次请求彻底结束且页面可见时再安排 3000ms 下次读取
        if (activeNow && openRef.current && runId === modalRunIdRef.current) {
          if (!isDocumentVisible()) {
            pausedByHiddenRef.current = true
            setPollingArmed(false)
          } else {
            pausedByHiddenRef.current = false
            setPollingArmed(true)
            pollTimerRef.current = window.setTimeout(() => {
              pollTimerRef.current = null
              if (
                !mountedRef.current ||
                !openRef.current ||
                runId !== modalRunIdRef.current ||
                startEpoch !== sessionEpochRef.current ||
                !auth.getSession().authenticated
              ) {
                setPollingArmed(false)
                return
              }
              if (!isDocumentVisible()) {
                pausedByHiddenRef.current = true
                setPollingArmed(false)
                return
              }
              void fetchSyncStatusRef.current({
                runId,
                startEpoch,
                silent: true,
              })
            }, POLL_INTERVAL_MS)
          }
        } else {
          pausedByHiddenRef.current = false
          setPollingArmed(false)
        }

        return true
      } catch (err) {
        if (
          isAbortError(err) ||
          !mountedRef.current ||
          runId !== modalRunIdRef.current ||
          startEpoch !== sessionEpochRef.current
        ) {
          return false
        }
        clearPollTimer()
        hadActiveWorkRef.current = false
        if (isMaintenanceError(err)) {
          enterMaintenanceMode()
          return false
        }
        const classified = classifyGalleryError(err, '读取存储同步状态失败')
        setSyncError(classified.message)
        return false
      } finally {
        if (syncAbortRef.current === controller) {
          syncAbortRef.current = null
        }
        if (runId === modalRunIdRef.current) {
          syncInFlightRef.current = false
          if (mountedRef.current) {
            setSyncLoading(false)
          }
        }
      }
    },
    [auth, clearPollTimer, dataSource, enterMaintenanceMode, fetchSummary],
  )

  useEffect(() => {
    fetchSyncStatusRef.current = fetchSyncStatus
  }, [fetchSyncStatus])

  const loadAllParallel = useCallback(
    async (options?: {
      omitBatchId?: boolean
      clearFeedback?: boolean
      manual?: boolean
    }) => {
      if (!openRef.current || !auth.getSession().authenticated) return
      stopAllReadsAndPolling()
      const runId = modalRunIdRef.current
      const startEpoch = sessionEpochRef.current
      if (options?.manual) {
        setManualRefreshAllLoading(true)
      }
      if (options?.clearFeedback) {
        setFeedback(null)
        setFollowUpWarning('')
      }
      if (options?.omitBatchId) {
        trackedBatchIdRef.current = ''
      }
      try {
        await Promise.allSettled([
          fetchSyncStatus({
            runId,
            startEpoch,
            silent: false,
            omitBatchId: Boolean(options?.omitBatchId),
          }),
          fetchNodes(runId, startEpoch),
          fetchSummary(runId, startEpoch),
        ])
      } finally {
        if (
          options?.manual &&
          mountedRef.current &&
          runId === modalRunIdRef.current
        ) {
          setManualRefreshAllLoading(false)
        }
      }
    },
    [auth, fetchNodes, fetchSummary, fetchSyncStatus, stopAllReadsAndPolling],
  )

  const handleManualSyncRefresh = useCallback(async () => {
    if (!openRef.current || !auth.getSession().authenticated) return
    const runId = modalRunIdRef.current
    const startEpoch = sessionEpochRef.current
    setManualSyncRefreshing(true)
    try {
      await fetchSyncStatus({
        runId,
        startEpoch,
        silent: false,
      })
    } finally {
      if (mountedRef.current && runId === modalRunIdRef.current) {
        setManualSyncRefreshing(false)
      }
    }
  }, [auth, fetchSyncStatus])

  // 打开弹层时并行初始化读取（省略 batchId 恢复最近活跃批次）；关闭时立即停表与中止请求
  useEffect(() => {
    if (!open) {
      stopAllReadsAndPollingRefsOnly()
      abortActiveWrite()
      if (wasOpenRef.current) {
        wasOpenRef.current = false
        if (!handledCloseFocusRef.current) {
          handledCloseFocusRef.current = true
          const target = returnFocusRef.current
          returnFocusRef.current = null
          restoreModalReturnFocus(target)
        }
      }
      return
    }

    wasOpenRef.current = true
    handledCloseFocusRef.current = false
    let cancelled = false
    void Promise.resolve().then(() => {
      if (cancelled || !openRef.current) return
      void loadAllParallel({ omitBatchId: true, clearFeedback: true })
    })

    return () => {
      cancelled = true
      stopAllReadsAndPollingRefsOnly()
      abortActiveWrite()
    }
  }, [
    open,
    session.sessionEpoch,
    loadAllParallel,
    stopAllReadsAndPollingRefsOnly,
    abortActiveWrite,
  ])

  // 订阅强制登出 / 401 失效 / pagehide / 卸载，立即停表、清敏感态与中止在途请求
  useEffect(() => {
    mountedRef.current = true
    const handleForceStop = () => {
      stopAllReadsAndPolling()
      abortActiveWrite()
      if (mountedRef.current) {
        setManualRefreshAllLoading(false)
        setManualSyncRefreshing(false)
        setActiveWrite(null)
        setRetryingJobKey('')
        setConfirmIntent(null)
      }
    }

    const unsubBypass = onForcedNavigationBypass(handleForceStop)
    let lastEpoch = auth.getSession().sessionEpoch
    let lastAuth = auth.getSession().authenticated
    const unsubAuth = auth.subscribe(() => {
      const next = auth.getSession()
      if (next.sessionEpoch !== lastEpoch || next.authenticated !== lastAuth) {
        lastEpoch = next.sessionEpoch
        lastAuth = next.authenticated
        handleForceStop()
        if (mountedRef.current) {
          setSyncStatus(null)
          setStorageNodes([])
          setDefaultNodeId('')
          setSelectedHistoryNodeId('')
          setMaintenanceMode(false)
          setLastHistoryResult(null)
          setLastReconcileResult(null)
          setLastRetentionResult(null)
          setFeedback(null)
          setFollowUpWarning('')
        }
      }
    })

    const handlePageHide = () => {
      handleForceStop()
    }
    const handleVisibilityChange = () => {
      if (!mountedRef.current || !openRef.current) return
      if (!isDocumentVisible()) {
        if (
          pollTimerRef.current !== null ||
          syncInFlightRef.current ||
          hadActiveWorkRef.current
        ) {
          pausedByHiddenRef.current = true
        }
        clearPollTimer()
        if (syncAbortRef.current) {
          syncAbortRef.current.abort()
          syncAbortRef.current = null
        }
        syncInFlightRef.current = false
        if (mountedRef.current) {
          setSyncLoading(false)
        }
        return
      }
      if (
        pausedByHiddenRef.current &&
        openRef.current &&
        !maintenanceModeRef.current &&
        auth.getSession().authenticated &&
        !syncInFlightRef.current
      ) {
        pausedByHiddenRef.current = false
        void fetchSyncStatusRef.current({
          runId: modalRunIdRef.current,
          startEpoch: sessionEpochRef.current,
          silent: true,
        })
      }
    }
    if (typeof window !== 'undefined') {
      window.addEventListener('pagehide', handlePageHide)
    }
    if (typeof document !== 'undefined') {
      document.addEventListener('visibilitychange', handleVisibilityChange)
    }

    return () => {
      mountedRef.current = false
      unsubBypass()
      unsubAuth()
      if (typeof window !== 'undefined') {
        window.removeEventListener('pagehide', handlePageHide)
      }
      if (typeof document !== 'undefined') {
        document.removeEventListener('visibilitychange', handleVisibilityChange)
      }
      stopAllReadsAndPolling()
      abortActiveWrite()
    }
  }, [auth, clearPollTimer, stopAllReadsAndPolling, abortActiveWrite])

  const isBusyWriting = activeWrite !== null
  const writesGloballyDisabled = maintenanceMode || isBusyWriting

  // 执行历史补传（仅在独立二次确认后触发）
  const executeHistorySync = useCallback(
    async (targetNode: ImageStorageNodeItem) => {
      if (
        writeInFlightRef.current ||
        !canSyncHistory ||
        typeof dataSource.startStorageSyncHistory !== 'function' ||
        maintenanceMode
      ) {
        return
      }
      writeInFlightRef.current = true
      setActiveWrite('history')
      setFeedback(null)
      setFollowUpWarning('')
      const startEpoch = sessionEpochRef.current
      const runId = modalRunIdRef.current
      writeAbortRef.current?.abort()
      const controller = new AbortController()
      writeAbortRef.current = controller

      try {
        const res = await dataSource.startStorageSyncHistory(
          { nodeId: targetNode.id },
          controller.signal,
        )
        if (
          !mountedRef.current ||
          !openRef.current ||
          startEpoch !== sessionEpochRef.current ||
          !auth.getSession().authenticated
        ) {
          return
        }
        setConfirmIntent(null)
        setLastHistoryResult(res)
        if (res.batchId) {
          trackedBatchIdRef.current = res.batchId
        }
        setFeedback({
          tone: 'success',
          title: '历史补传任务已入队（非已完成同步）',
          message: `目标节点 ${res.nodeId || targetNode.id} · 批次 ${res.batchId || '—'}：扫描 ${res.scanned} 条，新入队 ${res.enqueued} 条。仅表示任务已加入同步队列，实际上传进度请关注下方批次与队列状态。`,
        })
        toast.success(`历史补传已入队 ${res.enqueued} 条（非已完成同步）`)

        const syncOk = await fetchSyncStatus({
          runId,
          startEpoch,
          silent: false,
          explicitBatchId: res.batchId || undefined,
        })
        if (mountedRef.current && runId === modalRunIdRef.current && !syncOk) {
          setFollowUpWarning(
            '历史补传已成功入队，但随后刷新同步队列状态失败，请手动刷新查看进度，切勿重复发起补传。',
          )
        }
        void Promise.resolve(onGalleryChangedRef.current()).catch(() => undefined)
      } catch (err) {
        if (
          isAbortError(err) ||
          !mountedRef.current ||
          startEpoch !== sessionEpochRef.current
        ) {
          return
        }
        setConfirmIntent(null)
        const classified = classifyGalleryError(err, '发起历史图片补传失败')
        if (classified.kind === 'maintenance') {
          enterMaintenanceMode()
          return
        }
        setFeedback({
          tone: classified.outcomeUnknown ? 'warning' : 'error',
          title: classified.outcomeUnknown
            ? '历史补传提交结果未知，请勿直接重发'
            : '历史补传提交失败',
          message: classified.message,
        })
        toast.error(classified.message)
      } finally {
        if (writeAbortRef.current === controller) {
          writeAbortRef.current = null
        }
        writeInFlightRef.current = false
        if (mountedRef.current) {
          setActiveWrite(null)
        }
      }
    },
    [
      auth,
      canSyncHistory,
      dataSource,
      enterMaintenanceMode,
      fetchSyncStatus,
      maintenanceMode,
    ],
  )

  // 执行单作业失败重试（仅当 jobId 非空才允许）
  const executeSingleJobRetry = useCallback(
    async (errItem: StorageSyncErrorItem, rowKey: string) => {
      const cleanJobId = errItem.jobId.trim()
      if (
        !cleanJobId ||
        isPausedNodeDisabledError(errItem) ||
        Boolean(syncError) ||
        writeInFlightRef.current ||
        !canRetrySync ||
        typeof dataSource.retryStorageSync !== 'function' ||
        maintenanceMode
      ) {
        return
      }

      writeInFlightRef.current = true
      setActiveWrite('retry_job')
      setRetryingJobKey(rowKey)
      setFeedback(null)
      setFollowUpWarning('')
      const startEpoch = sessionEpochRef.current
      const runId = modalRunIdRef.current
      writeAbortRef.current?.abort()
      const controller = new AbortController()
      writeAbortRef.current = controller

      try {
        const res = await dataSource.retryStorageSync(
          { mode: 'jobs', jobIds: [cleanJobId] },
          controller.signal,
        )
        if (
          !mountedRef.current ||
          !openRef.current ||
          startEpoch !== sessionEpochRef.current ||
          !auth.getSession().authenticated
        ) {
          return
        }

        if (res.retried === 0) {
          const warnMsg =
            '未重新入队任何任务（可能节点仍停用或任务已不在可重试状态），不代表同步成功。'
          setFeedback({
            tone: 'warning',
            title: '未重新入队任务（retried = 0）',
            message: warnMsg,
          })
          toast.warning(warnMsg)
        } else {
          const okMsg = `已重新入队 ${res.retried} 个任务（不改绑节点，非已完成同步）。`
          setFeedback({
            tone: 'success',
            title: '已重新入队单条失败任务',
            message: okMsg,
          })
          toast.success(okMsg)
        }

        const syncOk = await fetchSyncStatus({
          runId,
          startEpoch,
          silent: false,
        })
        if (mountedRef.current && runId === modalRunIdRef.current && !syncOk) {
          setFollowUpWarning(
            '重试请求已返回结果，但随后刷新同步队列失败，请手动刷新核对。',
          )
        }
        void Promise.resolve(onGalleryChangedRef.current()).catch(() => undefined)
      } catch (err) {
        if (
          isAbortError(err) ||
          !mountedRef.current ||
          startEpoch !== sessionEpochRef.current
        ) {
          return
        }
        const classified = classifyGalleryError(err, '单作业重试补传失败')
        if (classified.kind === 'maintenance') {
          enterMaintenanceMode()
          return
        }
        setFeedback({
          tone: classified.outcomeUnknown ? 'warning' : 'error',
          title: classified.outcomeUnknown
            ? '重试结果未知，请先刷新核实'
            : '单作业重试失败',
          message: classified.message,
        })
        toast.error(classified.message)
      } finally {
        if (writeAbortRef.current === controller) {
          writeAbortRef.current = null
        }
        writeInFlightRef.current = false
        if (mountedRef.current) {
          setActiveWrite(null)
          setRetryingJobKey('')
        }
      }
    },
    [
      auth,
      canRetrySync,
      dataSource,
      enterMaintenanceMode,
      fetchSyncStatus,
      maintenanceMode,
      syncError,
    ],
  )

  // 执行重试全部失败任务（必须经独立 ConfirmActionDialog 确认后发送 mode='all', confirmAll=true）
  const executeRetryAllFailed = useCallback(async () => {
    if (
      Boolean(syncError) ||
      writeInFlightRef.current ||
      !canRetrySync ||
      typeof dataSource.retryStorageSync !== 'function' ||
      maintenanceMode
    ) {
      return
    }

    writeInFlightRef.current = true
    setActiveWrite('retry_all')
    setFeedback(null)
    setFollowUpWarning('')
    const startEpoch = sessionEpochRef.current
    const runId = modalRunIdRef.current
    writeAbortRef.current?.abort()
    const controller = new AbortController()
    writeAbortRef.current = controller

    try {
      const res = await dataSource.retryStorageSync(
        { mode: 'all', confirmAll: true },
        controller.signal,
      )
      if (
        !mountedRef.current ||
        !openRef.current ||
        startEpoch !== sessionEpochRef.current ||
        !auth.getSession().authenticated
      ) {
        return
      }
      setConfirmIntent(null)

      if (res.retried === 0) {
        const warnMsg =
          '未重新入队任何任务（可能节点仍停用或任务已不在可重试状态），请核查节点启用状态。'
        setFeedback({
          tone: 'warning',
          title: '未重新入队任何失败任务（retried = 0）',
          message: warnMsg,
        })
        toast.warning(warnMsg)
      } else {
        const okMsg = `已重新入队 ${res.retried} 个任务（不改绑节点，非已完成同步）。`
        setFeedback({
          tone: 'success',
          title: '全量失败任务已重新入队',
          message: okMsg,
        })
        toast.success(okMsg)
      }

      const syncOk = await fetchSyncStatus({
        runId,
        startEpoch,
        silent: false,
      })
      if (mountedRef.current && runId === modalRunIdRef.current && !syncOk) {
        setFollowUpWarning(
          '重试请求已完成，但随后刷新同步状态失败，请手动刷新确认队列进度。',
        )
      }
      void Promise.resolve(onGalleryChangedRef.current()).catch(() => undefined)
    } catch (err) {
      if (
        isAbortError(err) ||
        !mountedRef.current ||
        startEpoch !== sessionEpochRef.current
      ) {
        return
      }
      setConfirmIntent(null)
      const classified = classifyGalleryError(err, '重试全部失败任务出错')
      if (classified.kind === 'maintenance') {
        enterMaintenanceMode()
        return
      }
      setFeedback({
        tone: classified.outcomeUnknown ? 'warning' : 'error',
        title: classified.outcomeUnknown
          ? '全量重试结果未知，请先刷新核实'
          : '重试全部失败任务失败',
        message: classified.message,
      })
      toast.error(classified.message)
    } finally {
      if (writeAbortRef.current === controller) {
        writeAbortRef.current = null
      }
      writeInFlightRef.current = false
      if (mountedRef.current) {
        setActiveWrite(null)
      }
    }
  }, [
    auth,
    canRetrySync,
    dataSource,
    enterMaintenanceMode,
    fetchSyncStatus,
    maintenanceMode,
    syncError,
  ])

  // 执行副本核验（默认 verifyRemote=false 零远端请求；勾选时才显式传 verifyRemote=true）
  const executeReconcile = useCallback(async () => {
    if (
      writeInFlightRef.current ||
      !canReconcile ||
      typeof dataSource.reconcileImageStorage !== 'function' ||
      maintenanceMode
    ) {
      return
    }

    writeInFlightRef.current = true
    setActiveWrite('reconcile')
    setFeedback(null)
    setFollowUpWarning('')
    const startEpoch = sessionEpochRef.current
    const runId = modalRunIdRef.current
    writeAbortRef.current?.abort()
    const controller = new AbortController()
    writeAbortRef.current = controller

    const selectedRemoteNode =
      verifyRemoteOnReconcile &&
      reconcileNodeId !== RECONCILE_ALL_NODES_VALUE &&
      enabledNodes.some((n) => n.id === reconcileNodeId)
        ? reconcileNodeId
        : undefined

    try {
      const res = await dataSource.reconcileImageStorage(
        {
          verifyRemote: verifyRemoteOnReconcile,
          ...(selectedRemoteNode ? { nodeId: selectedRemoteNode } : {}),
        },
        controller.signal,
      )
      if (
        !mountedRef.current ||
        !openRef.current ||
        startEpoch !== sessionEpochRef.current ||
        !auth.getSession().authenticated
      ) {
        return
      }
      setLastReconcileResult(res)

      const hasRemoteAnomalies =
        (res.remoteMismatch ?? 0) > 0 ||
        (res.remoteSkippedDisabled ?? 0) > 0 ||
        (res.remoteErrors ?? 0) > 0
      const remoteMissingFromResponse =
        verifyRemoteOnReconcile &&
        res.remoteScanned === null &&
        res.remoteVerified === null

      if (hasRemoteAnomalies) {
        setFeedback({
          tone: 'warning',
          title: '副本核验完成（检测到远端异常或停用跳过项）',
          message:
            '请查看下方本地、暂存与远端分项指标；缺失或未返回字段绝不视为通过。',
        })
        toast.warning('副本核验完成，检测到远端异常或停用节点跳过项')
      } else if (remoteMissingFromResponse) {
        setFeedback({
          tone: 'warning',
          title: '本地核验已完成，远端核验指标未返回',
          message:
            '本次虽请求核验远端副本，但服务端未返回远端统计字段（标注为“未执行/未返回”），请勿将其视为远端全部通过。',
        })
        toast.warning('副本核验完成，但远端统计未返回')
      } else {
        setFeedback({
          tone: 'success',
          title: verifyRemoteOnReconcile
            ? '本地与远端副本核验完成'
            : '本地副本核验完成（未访问远端）',
          message: `本地可用 ${res.available}，本地缺失 ${res.missing}。`,
        })
        toast.success('副本核验完成')
      }

      const [sumOk, syncOk] = await Promise.all([
        fetchSummary(runId, startEpoch),
        fetchSyncStatus({ runId, startEpoch, silent: false }),
      ])
      if (
        mountedRef.current &&
        runId === modalRunIdRef.current &&
        (!sumOk || !syncOk)
      ) {
        setFollowUpWarning(
          '副本核验已完成，但随后刷新磁盘或同步状态失败，请手动刷新核对。',
        )
      }
      void Promise.resolve(onGalleryChangedRef.current()).catch(() => undefined)
    } catch (err) {
      if (
        isAbortError(err) ||
        !mountedRef.current ||
        startEpoch !== sessionEpochRef.current
      ) {
        return
      }
      const classified = classifyGalleryError(err, '执行副本核验失败')
      if (classified.kind === 'maintenance') {
        enterMaintenanceMode()
        return
      }
      setFeedback({
        tone: classified.outcomeUnknown ? 'warning' : 'error',
        title: classified.outcomeUnknown
          ? '副本核验结果未知，请先刷新核实'
          : '执行副本核验失败',
        message: classified.message,
      })
      toast.error(classified.message)
    } finally {
      if (writeAbortRef.current === controller) {
        writeAbortRef.current = null
      }
      writeInFlightRef.current = false
      if (mountedRef.current) {
        setActiveWrite(null)
      }
    }
  }, [
    auth,
    canReconcile,
    dataSource,
    enabledNodes,
    enterMaintenanceMode,
    fetchSummary,
    fetchSyncStatus,
    maintenanceMode,
    reconcileNodeId,
    verifyRemoteOnReconcile,
  ])

  // 执行实际保留期清理（仅在独立强提示 ConfirmActionDialog 确认后触发，绝不自动重试）
  const executeRetentionRun = useCallback(async () => {
    if (
      writeInFlightRef.current ||
      !canRunRetention ||
      typeof dataSource.runImageRetention !== 'function' ||
      maintenanceMode
    ) {
      return
    }

    writeInFlightRef.current = true
    setActiveWrite('retention')
    setFeedback(null)
    setFollowUpWarning('')
    const startEpoch = sessionEpochRef.current
    const runId = modalRunIdRef.current
    writeAbortRef.current?.abort()
    const controller = new AbortController()
    writeAbortRef.current = controller

    try {
      const report = await dataSource.runImageRetention(controller.signal)
      if (
        !mountedRef.current ||
        !openRef.current ||
        startEpoch !== sessionEpochRef.current ||
        !auth.getSession().authenticated
      ) {
        return
      }
      setConfirmIntent(null)
      setLastRetentionResult(report)

      const errTotal =
        report.local.errors + report.remote.errors + report.thumbnails.errors
      const summaryLine = `本地删除 ${report.local.removed}（保护未同步 ${report.local.protectedUnsynced}）、远端删除 ${report.remote.removed}、缩略图删除 ${report.thumbnails.removed}。`

      if (errTotal > 0) {
        setFeedback({
          tone: 'warning',
          title: `保留清理完成，存在 ${errTotal} 项通道错误`,
          message: `${summaryLine}请查看下方三通道明细报告，切勿盲目自动重试。`,
        })
        toast.warning('保留清理完成，但存在部分通道错误')
      } else {
        setFeedback({
          tone: 'success',
          title: '已按已保存策略完成保留期清理',
          message: summaryLine,
        })
        toast.success('保留期实际清理完成')
      }

      const [sumOk, syncOk] = await Promise.all([
        fetchSummary(runId, startEpoch),
        fetchSyncStatus({ runId, startEpoch, silent: false }),
      ])
      if (
        mountedRef.current &&
        runId === modalRunIdRef.current &&
        (!sumOk || !syncOk)
      ) {
        setFollowUpWarning(
          '保留清理已执行完成，但随后刷新磁盘摘要或同步状态失败，请手动刷新核对，切勿重复执行清理。',
        )
      }
      void Promise.resolve(onGalleryChangedRef.current()).catch(() => undefined)
    } catch (err) {
      if (
        isAbortError(err) ||
        !mountedRef.current ||
        startEpoch !== sessionEpochRef.current
      ) {
        return
      }
      setConfirmIntent(null)
      const classified = classifyGalleryError(err, '执行保留期清理失败')
      if (classified.kind === 'maintenance') {
        enterMaintenanceMode()
        return
      }
      setFeedback({
        tone: classified.outcomeUnknown ? 'warning' : 'error',
        title: classified.outcomeUnknown
          ? '保留清理结果未知（可能已部分删除），切勿重发'
          : '执行保留期清理失败',
        message: classified.message,
      })
      toast.error(classified.message)
    } finally {
      if (writeAbortRef.current === controller) {
        writeAbortRef.current = null
      }
      writeInFlightRef.current = false
      if (mountedRef.current) {
        setActiveWrite(null)
      }
    }
  }, [
    auth,
    canRunRetention,
    dataSource,
    enterMaintenanceMode,
    fetchSummary,
    fetchSyncStatus,
    maintenanceMode,
  ])

  const handleConfirmDialogAction = useCallback(async () => {
    if (!confirmIntent) return
    if (confirmIntent.kind === 'history') {
      await executeHistorySync(confirmIntent.node)
      return
    }
    if (confirmIntent.kind === 'retry_all') {
      await executeRetryAllFailed()
      return
    }
    if (confirmIntent.kind === 'retention') {
      await executeRetentionRun()
    }
  }, [
    confirmIntent,
    executeHistorySync,
    executeRetentionRun,
    executeRetryAllFailed,
  ])

  const handleModalOpenChange = useCallback(
    (nextOpen: boolean) => {
      if (!nextOpen && (isBusyWriting || confirmIntent !== null)) return
      if (!nextOpen) {
        setConfirmIntent(null)
      }
      onOpenChange(nextOpen)
    },
    [confirmIntent, isBusyWriting, onOpenChange],
  )

  const diskUsagePercent = useMemo(() => {
    if (!storageSummary || storageSummary.diskTotalMb <= 0) return null
    return Math.min(
      100,
      Math.max(
        0,
        (storageSummary.diskUsedMb / storageSummary.diskTotalMb) * 100,
      ),
    )
  }, [storageSummary])

  const recentErrors = useMemo(
    () => syncStatus?.recentErrors ?? [],
    [syncStatus],
  )
  const failedErrorItems = useMemo(
    () => recentErrors.filter((item) => !isPausedNodeDisabledError(item)),
    [recentErrors],
  )
  const pausedNodeDisabledItems = useMemo(
    () => recentErrors.filter((item) => isPausedNodeDisabledError(item)),
    [recentErrors],
  )

  const showBatchProgress = Boolean(
    syncStatus && (syncStatus.activeBatchId || syncStatus.batchTotal > 0),
  )
  const batchProgressPct = useMemo(() => {
    if (!syncStatus || syncStatus.batchTotal <= 0) return 0
    const done = syncStatus.batchSucceeded + syncStatus.batchFailed
    return Math.min(
      100,
      Math.max(0, Math.round((done / syncStatus.batchTotal) * 100)),
    )
  }, [syncStatus])

  const historySyncDisabled =
    writesGloballyDisabled ||
    !canSyncHistory ||
    nodesLoading ||
    Boolean(nodesError) ||
    !effectiveSelectedNode

  const confirmDialogConfig = useMemo(() => {
    if (!confirmIntent) return null
    if (confirmIntent.kind === 'history') {
      const node = confirmIntent.node
      return {
        title: '确认发起历史图片补传',
        description:
          '将按服务端授权索引扫描未同步至目标 WebDAV 节点的本地原图并加入后台补传队列（仅入队，不代表已完成同步）。',
        summaryItems: [
          {
            label: '目标 WebDAV 节点',
            value: `${node.name || node.id}（${node.id}）`,
          },
          {
            label: '节点来源说明',
            value: confirmIntent.usedFallbackDefault
              ? '默认节点未配置或已停用，使用已预选启用节点'
              : '系统默认/已选启用节点',
            tone: confirmIntent.usedFallbackDefault
              ? ('warning' as const)
              : ('default' as const),
          },
          {
            label: '本地原图安全',
            value: '不删除历史正式本地图；重复触发自动跳过已核验与排队项',
          },
        ],
        confirmLabel: '确认加入补传队列',
        submittingLabel: '正在提交入队…',
        confirmVariant: 'primary' as const,
      }
    }
    if (confirmIntent.kind === 'retry_all') {
      return {
        title: '确认重试全部失败补传任务',
        description:
          '将把当前所有处于失败状态的补传作业重新加入队列（仅重新入队，不改绑原目标 WebDAV 节点）。',
        summaryItems: [
          {
            label: '当前失败任务数',
            value: `${confirmIntent.failedCount} 个`,
            tone: 'danger' as const,
          },
          {
            label: '节点已停用暂停任务',
            value: `${confirmIntent.pausedNodeDisabledCount} 个（需先启用节点）`,
            tone:
              confirmIntent.pausedNodeDisabledCount > 0
                ? ('warning' as const)
                : ('default' as const),
          },
        ],
        warningNote:
          '此操作将对全部失败同步作业批量重新入队；若对应节点仍停用或任务已不在可重试状态，将返回 0 且不会改绑其他节点。',
        confirmLabel: '确认重试全部失败任务',
        submittingLabel: '正在重新入队…',
        confirmVariant: 'primary' as const,
      }
    }
    return {
      title: '确认按已保存策略执行实际保留清理',
      description:
        '本操作将按系统已保存的保留策略实际删除到期文件（非预演模式），涵盖本地正式原图、WebDAV 远端原图（若已开启远端自动清理）与本地缩略图缓存。',
      summaryItems: [
        {
          label: '执行性质',
          value: '实际删除到期文件（不可恢复，非预演）',
          tone: 'danger' as const,
        },
        {
          label: '未同步原图保护',
          value: '自动保护未同步的唯一本地原图与待补传暂存件',
        },
        {
          label: '失败处理',
          value: '不自动重试；若遇异常请先刷新核实已清理范围',
        },
      ],
      warningNote:
        '此操作将立即按系统已保存的保留策略实际删除到期文件（非预演），已删除文件无法恢复。如取消本次确认，将不会发送任何清理请求。',
      confirmLabel: '确认实际执行清理',
      submittingLabel: '正在执行保留清理…',
      confirmVariant: 'destructive' as const,
    }
  }, [confirmIntent])

  return (
    <>
      <Dialog open={open} onOpenChange={handleModalOpenChange}>
        <DialogContent
          side="center"
          hideCloseButton={isBusyWriting}
          onOpenAutoFocus={(event) => {
            const active = document.activeElement
            const contentEl = event.currentTarget
            if (
              active instanceof HTMLElement &&
              active !== document.body &&
              !(contentEl instanceof HTMLElement && contentEl.contains(active))
            ) {
              returnFocusRef.current = active
            }
          }}
          onCloseAutoFocus={(event) => {
            event.preventDefault()
            handledCloseFocusRef.current = true
            const target = returnFocusRef.current
            returnFocusRef.current = null
            restoreModalReturnFocus(target)
          }}
          onEscapeKeyDown={(event) => {
            if (isBusyWriting || confirmIntent !== null) event.preventDefault()
          }}
          onPointerDownOutside={(event) => {
            if (isBusyWriting || confirmIntent !== null) event.preventDefault()
          }}
          onInteractOutside={(event) => {
            if (isBusyWriting || confirmIntent !== null) event.preventDefault()
          }}
          className="flex max-h-[90dvh] w-[min(860px,calc(100vw-20px))] flex-col overflow-hidden p-0"
        >
          {/* 顶栏 */}
          <header className="flex shrink-0 flex-wrap items-start justify-between gap-3 border-b border-[var(--border)] px-5 py-4 pr-12">
            <div className="min-w-0 space-y-1">
              <div className="flex flex-wrap items-center gap-2">
                <Database
                  className="size-4 shrink-0 text-[var(--primary)]"
                  aria-hidden="true"
                />
                <DialogTitle>多副本存储与同步运维</DialogTitle>
                {maintenanceMode && (
                  <Badge variant="abnormal">系统维护中</Badge>
                )}
                {!maintenanceMode && syncStatus?.paused && (
                  <Badge variant="limited">队列已暂停</Badge>
                )}
                {!maintenanceMode && isPolling && (
                  <Badge variant="info">3s 自动轮询中</Badge>
                )}
              </div>
              <DialogDescription className="text-[12.5px] leading-relaxed">
                独立查看本地磁盘、全目录统计、WebDAV 补传队列与批次进度；存储模式、节点凭据与保留天数请在「系统设置 → 图片存储」配置。
              </DialogDescription>
            </div>
          </header>

          {/* 主体滚动区 */}
          <div className="console-scroll min-h-0 flex-1 space-y-5 overflow-y-auto px-5 py-4">
            {/* 全局 503 维护态横幅（与队列暂停、节点停用严格独立） */}
            {maintenanceMode && (
              <div
                role="alert"
                className="flex flex-wrap items-start justify-between gap-3 rounded-xl border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/70 px-3.5 py-3 text-[12.5px] text-[var(--foreground)]"
              >
                <div className="flex min-w-0 flex-1 items-start gap-2">
                  <ShieldAlert
                    className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
                    aria-hidden="true"
                  />
                  <div className="space-y-0.5">
                    <p className="font-semibold text-[var(--status-abnormal)]">
                      系统维护模式中
                    </p>
                    <p className="leading-relaxed text-[var(--muted-foreground)]">
                      服务端正在维护或执行恢复，已停止自动轮询并禁止全部存储写操作。待维护恢复后，请先点击「重新读取状态」核实最新状态，切勿重放旧写请求。
                    </p>
                  </div>
                </div>
                <Button
                  variant="outline"
                  size="sm"
                  disabled={syncLoading || isBusyWriting}
                  onClick={() =>
                    void loadAllParallel({
                      omitBatchId: true,
                      clearFeedback: false,
                    })
                  }
                >
                  <RefreshCw className="size-3.5" aria-hidden="true" />
                  <span>重新读取状态</span>
                </Button>
              </div>
            )}

            {/* 操作反馈横幅 */}
            {feedback && (
              <div
                role={feedback.tone === 'error' ? 'alert' : 'status'}
                className={cn(
                  'flex items-start gap-2 rounded-xl border px-3.5 py-2.5 text-[12.5px]',
                  feedback.tone === 'success' &&
                    'border-[var(--status-normal-border)] bg-[var(--status-normal-bg)]/60',
                  feedback.tone === 'warning' &&
                    'border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/60',
                  feedback.tone === 'error' &&
                    'border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/65',
                )}
              >
                {feedback.tone === 'success' ? (
                  <CheckCircle2
                    className="mt-0.5 size-4 shrink-0 text-[var(--status-normal)]"
                    aria-hidden="true"
                  />
                ) : (
                  <AlertTriangle
                    className={cn(
                      'mt-0.5 size-4 shrink-0',
                      feedback.tone === 'error'
                        ? 'text-[var(--status-abnormal)]'
                        : 'text-[var(--status-limited)]',
                    )}
                    aria-hidden="true"
                  />
                )}
                <div className="min-w-0 space-y-0.5">
                  <p className="font-semibold text-[var(--foreground)]">
                    {feedback.title}
                  </p>
                  <p className="leading-relaxed text-[var(--muted-foreground)]">
                    {feedback.message}
                  </p>
                </div>
              </div>
            )}

            {followUpWarning && (
              <div
                role="status"
                className="flex items-start gap-2 rounded-xl border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/55 px-3.5 py-2.5 text-[12px] text-[var(--foreground)]"
              >
                <AlertTriangle
                  className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
                  aria-hidden="true"
                />
                <span>{followUpWarning}</span>
              </div>
            )}

            {/* 1. 本地磁盘与图库计数分列摘要 */}
            <section className="space-y-3" aria-label="本地磁盘与图库计数">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="space-y-0.5">
                  <h3 className="flex items-center gap-1.5 text-[13.5px] font-semibold text-[var(--foreground)]">
                    <HardDrive className="size-4 text-[var(--primary)]" aria-hidden="true" />
                    <span>本地磁盘与图库计数（独立口径）</span>
                  </h3>
                  <p className="text-[12px] text-[var(--muted-foreground)]">
                    本地原图计数、全目录记录（含仅远端）与当前筛选命中数严格分列展示，绝不混算。
                  </p>
                </div>
              </div>

              {summaryError && (
                <div
                  role="alert"
                  className="rounded-lg border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/45 px-3 py-2 text-[12px] text-[var(--foreground)]"
                >
                  磁盘摘要读取失败：{summaryError}（不影响下方同步状态查看）
                </div>
              )}

              <div className="grid grid-cols-2 gap-2.5 sm:grid-cols-4">
                <div className="rounded-xl border border-[var(--border)] bg-[var(--canvas)]/70 px-3 py-2.5">
                  <p className="text-[11.5px] text-[var(--muted-foreground)]">
                    磁盘总量
                  </p>
                  <p className="mt-1 text-[14px] font-semibold num-tabular">
                    {storageSummary
                      ? formatGalleryMb(storageSummary.diskTotalMb)
                      : summaryLoading
                        ? '读取中…'
                        : '—'}
                  </p>
                </div>
                <div className="rounded-xl border border-[var(--border)] bg-[var(--canvas)]/70 px-3 py-2.5">
                  <p className="text-[11.5px] text-[var(--muted-foreground)]">
                    已用空间
                  </p>
                  <p className="mt-1 text-[14px] font-semibold num-tabular">
                    {storageSummary
                      ? formatGalleryMb(storageSummary.diskUsedMb)
                      : '—'}
                  </p>
                </div>
                <div className="rounded-xl border border-[var(--border)] bg-[var(--canvas)]/70 px-3 py-2.5">
                  <p className="text-[11.5px] text-[var(--muted-foreground)]">
                    剩余空间
                  </p>
                  <p className="mt-1 text-[14px] font-semibold num-tabular">
                    {storageSummary
                      ? formatGalleryMb(storageSummary.diskFreeMb)
                      : '—'}
                  </p>
                </div>
                <div className="rounded-xl border border-[var(--border)] bg-[var(--canvas)]/70 px-3 py-2.5">
                  <p className="text-[11.5px] text-[var(--muted-foreground)]">
                    本地图库占用
                  </p>
                  <p className="mt-1 text-[14px] font-semibold num-tabular">
                    {storageSummary
                      ? formatGalleryBytes(storageSummary.imageSizeBytes)
                      : '—'}
                  </p>
                </div>
              </div>

              {diskUsagePercent !== null && (
                <div className="space-y-1 rounded-xl border border-[var(--border)] bg-[var(--canvas)]/45 px-3 py-2">
                  <div className="flex items-center justify-between text-[11.5px]">
                    <span className="text-[var(--muted-foreground)]">
                      磁盘使用率
                    </span>
                    <span className="font-medium num-tabular">
                      {diskUsagePercent.toFixed(1)}%
                    </span>
                  </div>
                  <div className="h-1.5 w-full overflow-hidden rounded-full bg-[var(--elevated)]">
                    <div
                      className="h-full rounded-full bg-[var(--primary)] transition-[width] duration-200"
                      style={{ width: `${diskUsagePercent.toFixed(1)}%` }}
                    />
                  </div>
                </div>
              )}

              <div className="grid grid-cols-1 gap-2 rounded-xl border border-[var(--border)] bg-[var(--canvas)]/55 px-3.5 py-2.5 text-[12px] sm:grid-cols-3">
                <div>
                  <span className="text-[var(--muted-foreground)]">
                    本地磁盘原图：
                  </span>
                  <strong className="num-tabular text-[var(--foreground)]">
                    {storageSummary ? `${storageSummary.imageCount} 张` : '—'}
                  </strong>
                </div>
                <div>
                  <span className="text-[var(--muted-foreground)]">
                    全目录记录：
                  </span>
                  <strong className="num-tabular text-[var(--foreground)]">
                    {storageSummary && storageSummary.catalogCount !== null
                      ? `${storageSummary.catalogCount} 条`
                      : '未返回'}
                  </strong>
                </div>
                <div>
                  <span className="text-[var(--muted-foreground)]">
                    当前筛选命中：
                  </span>
                  <strong className="num-tabular text-[var(--foreground)]">
                    {filteredTotal} 张 / {formatGalleryBytes(filteredTotalSize)}
                  </strong>
                </div>
              </div>
            </section>

            {/* 2. WebDAV 同步队列状态与批次进度 */}
            <section
              className="space-y-3 border-t border-[var(--border)] pt-4"
              aria-label="WebDAV 同步队列与批次进度"
            >
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="space-y-0.5">
                  <div className="flex flex-wrap items-center gap-2">
                    <h3 className="text-[13.5px] font-semibold text-[var(--foreground)]">
                      WebDAV 补传队列状态
                    </h3>
                    {syncStatus && syncStatus.total > 0 && (
                      <Badge variant="neutral">总任务 {syncStatus.total}</Badge>
                    )}
                    {syncStatus && syncStatus.cleanupStaging > 0 && (
                      <Badge variant="limited">
                        待清暂存 {syncStatus.cleanupStaging}
                      </Badge>
                    )}
                  </div>
                  <p className="text-[12px] text-[var(--muted-foreground)]">
                    全局队列统计与当前历史批次分开展示；所有错误信息已二次脱敏。
                  </p>
                </div>

                <Button
                  variant="outline"
                  size="sm"
                  disabled={syncLoading || isBusyWriting}
                  onClick={() => void handleManualSyncRefresh()}
                >
                  {manualSyncRefreshing ? (
                    <Loader2 className="size-3.5 animate-spin" aria-hidden="true" />
                  ) : (
                    <RefreshCw className="size-3.5" aria-hidden="true" />
                  )}
                  <span>刷新队列</span>
                </Button>
              </div>

              {syncError && (
                <div
                  role="alert"
                  className="rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/55 px-3 py-2 text-[12px] text-[var(--foreground)]"
                >
                  读取同步队列状态失败：{syncError}（自动轮询已停止，已锁定依赖旧队列快照的重试操作，请先刷新队列恢复）
                </div>
              )}

              {/* 队列暂停提示（独立于 503 全局维护态与节点停用） */}
              {syncStatus?.paused && !maintenanceMode && (
                <div
                  role="status"
                  className="flex items-start gap-2 rounded-xl border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/55 px-3.5 py-2.5 text-[12px] text-[var(--foreground)]"
                >
                  <PauseCircle
                    className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
                    aria-hidden="true"
                  />
                  <div className="space-y-0.5">
                    <p className="font-semibold">同步队列已暂停（paused）</p>
                    <p className="text-[var(--muted-foreground)]">
                      后台补传派发处于暂停态，已自动停止 3 秒轮询；待系统解除队列暂停后点击刷新即可恢复监控。
                    </p>
                  </div>
                </div>
              )}

              <div className="grid grid-cols-2 gap-2 sm:grid-cols-5">
                <div className="rounded-xl border border-[var(--border)] bg-[var(--canvas)]/60 px-3 py-2">
                  <p className="text-[11px] text-[var(--muted-foreground)]">待补传</p>
                  <p className="mt-0.5 text-[15px] font-semibold num-tabular">
                    {syncStatus ? syncStatus.pending : '—'}
                  </p>
                </div>
                <div className="rounded-xl border border-[var(--border)] bg-[var(--canvas)]/60 px-3 py-2">
                  <p className="text-[11px] text-[var(--muted-foreground)]">
                    运行/清暂存
                  </p>
                  <p className="mt-0.5 text-[15px] font-semibold text-[var(--status-info)] num-tabular">
                    {syncStatus
                      ? syncStatus.running + syncStatus.cleanupStaging
                      : '—'}
                  </p>
                </div>
                <div className="rounded-xl border border-[var(--border)] bg-[var(--canvas)]/60 px-3 py-2">
                  <p className="text-[11px] text-[var(--muted-foreground)]">已完成</p>
                  <p className="mt-0.5 text-[15px] font-semibold text-[var(--status-normal)] num-tabular">
                    {syncStatus ? syncStatus.succeeded : '—'}
                  </p>
                </div>
                <div
                  className={cn(
                    'rounded-xl border px-3 py-2',
                    (syncStatus?.failed ?? 0) > 0
                      ? 'border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/50'
                      : 'border-[var(--border)] bg-[var(--canvas)]/60',
                  )}
                >
                  <p className="text-[11px] text-[var(--muted-foreground)]">
                    补传失败
                  </p>
                  <p
                    className={cn(
                      'mt-0.5 text-[15px] font-semibold num-tabular',
                      (syncStatus?.failed ?? 0) > 0 &&
                        'text-[var(--status-abnormal)]',
                    )}
                  >
                    {syncStatus ? syncStatus.failed : '—'}
                  </p>
                </div>
                <div
                  className={cn(
                    'rounded-xl border px-3 py-2',
                    (syncStatus?.pausedNodeDisabled ?? 0) > 0
                      ? 'border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/50'
                      : 'border-[var(--border)] bg-[var(--canvas)]/60',
                  )}
                >
                  <p className="text-[11px] text-[var(--muted-foreground)]">
                    节点停用暂停
                  </p>
                  <p
                    className={cn(
                      'mt-0.5 text-[15px] font-semibold num-tabular',
                      (syncStatus?.pausedNodeDisabled ?? 0) > 0 &&
                        'text-[var(--status-limited)]',
                    )}
                  >
                    {syncStatus ? syncStatus.pausedNodeDisabled : '—'}
                  </p>
                </div>
              </div>

              {/* 活跃历史补传批次进度 */}
              {showBatchProgress && syncStatus && (
                <div className="space-y-2 rounded-xl border border-[var(--border)] bg-[var(--canvas)]/55 p-3">
                  <div className="flex flex-wrap items-center justify-between gap-2 text-[12px]">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="font-semibold text-[var(--foreground)]">
                        最近历史同步批次进度
                      </span>
                      {syncStatus.activeBatchId && (
                        <code className="font-mono-tech rounded border border-[var(--border)] bg-[var(--card)] px-1.5 py-0.5 text-[11px]">
                          {syncStatus.activeBatchId}
                        </code>
                      )}
                    </div>
                    <span className="font-semibold num-tabular">
                      {batchProgressPct}%
                    </span>
                  </div>
                  <div className="h-1.5 w-full overflow-hidden rounded-full bg-[var(--elevated)]">
                    <div
                      className="h-full rounded-full bg-[var(--primary)] transition-[width] duration-200"
                      style={{ width: `${batchProgressPct}%` }}
                    />
                  </div>
                  <div className="flex flex-wrap gap-x-4 gap-y-1 text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                    <span>
                      批次总计 <strong className="text-[var(--foreground)]">{syncStatus.batchTotal}</strong>
                    </span>
                    <span>
                      成功 <strong className="text-[var(--status-normal)]">{syncStatus.batchSucceeded}</strong>
                    </span>
                    <span>
                      失败 <strong className="text-[var(--status-abnormal)]">{syncStatus.batchFailed}</strong>
                    </span>
                    <span>
                      待处理 <strong className="text-[var(--foreground)]">{syncStatus.batchPending}</strong>
                    </span>
                  </div>
                </div>
              )}

              {/* 3. 手动历史补传 */}
              <div className="space-y-2.5 rounded-xl border border-[var(--border)] bg-[var(--canvas)]/45 p-3.5">
                <div className="space-y-0.5">
                  <p className="text-[12.5px] font-semibold text-[var(--foreground)]">
                    历史图片补传至 WebDAV（手动触发 + 二次确认）
                  </p>
                  <p className="text-[11.5px] leading-relaxed text-[var(--muted-foreground)]">
                    扫描未同步的本地原图并加入后台同步队列；绝不删除历史正式本地原图。
                  </p>
                </div>

                {nodesError && (
                  <div
                    role="alert"
                    className="rounded-lg border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/50 px-3 py-2 text-[12px] text-[var(--foreground)]"
                  >
                    读取存储节点配置失败：{nodesError}（已清空旧节点列表并仅禁用历史补传提交）
                  </div>
                )}

                {!nodesLoading && !nodesError && enabledNodes.length === 0 && (
                  <EmptyState
                    variant="quiet"
                    tone="neutral"
                    title="当前暂无已启用的 WebDAV 节点"
                    description="已禁用历史补传；请前往「系统设置 → 图片存储」添加并启用节点。"
                  />
                )}

                {!nodesLoading &&
                  !nodesError &&
                  nodeResolution.usedFallbackDefault &&
                  effectiveSelectedNode && (
                    <p className="rounded-lg border border-[var(--status-info-border)] bg-[var(--status-info-bg)]/45 px-3 py-1.5 text-[11.5px] text-[var(--foreground)]">
                      默认写入节点未配置或已停用，已自动预选启用节点：
                      <strong>
                        {effectiveSelectedNode.name || effectiveSelectedNode.id}
                        （{effectiveSelectedNode.id}）
                      </strong>
                    </p>
                  )}

                <div className="flex flex-col gap-2 sm:flex-row sm:items-center">
                  <div className="min-w-0 flex-1">
                    <Select
                      value={effectiveSelectedNodeId}
                      disabled={
                        writesGloballyDisabled ||
                        nodesLoading ||
                        Boolean(nodesError) ||
                        enabledNodes.length === 0
                      }
                      onValueChange={(val) => setSelectedHistoryNodeId(val)}
                    >
                      <SelectTrigger
                        aria-label="选择历史补传目标 WebDAV 节点"
                        className="h-9 w-full"
                      >
                        <SelectValue
                          placeholder={
                            nodesLoading
                              ? '正在读取启用节点…'
                              : nodesError
                                ? '节点加载失败'
                                : '暂无可用启用节点'
                          }
                        />
                      </SelectTrigger>
                      <SelectContent>
                        {enabledNodes.map((node) => {
                          const isDefault =
                            node.id === nodeResolution.defaultEnabledNode?.id
                          return (
                            <SelectItem key={node.id} value={node.id}>
                              {node.name || node.id}（{node.id}）
                              {isDefault ? ' · 默认' : ''}
                            </SelectItem>
                          )
                        })}
                      </SelectContent>
                    </Select>
                  </div>

                  <Button
                    variant="primary"
                    size="sm"
                    disabled={historySyncDisabled}
                    onClick={() => {
                      if (!effectiveSelectedNode) return
                      setConfirmIntent({
                        kind: 'history',
                        node: effectiveSelectedNode,
                        usedFallbackDefault: nodeResolution.usedFallbackDefault,
                      })
                    }}
                    className="h-9 shrink-0 px-3.5"
                  >
                    {activeWrite === 'history' ? (
                      <Loader2 className="size-3.5 animate-spin" aria-hidden="true" />
                    ) : (
                      <UploadCloud className="size-3.5" aria-hidden="true" />
                    )}
                    <span>
                      {activeWrite === 'history' ? '入队提交中…' : '同步历史图片'}
                    </span>
                  </Button>
                </div>

                {lastHistoryResult && (
                  <div className="space-y-1.5 rounded-lg border border-[var(--border)] bg-[var(--card)] p-3 text-[12px]">
                    <p className="font-semibold text-[var(--status-normal)]">
                      已入队（非已完成同步）· 批次{' '}
                      <code className="font-mono-tech">
                        {lastHistoryResult.batchId || '—'}
                      </code>
                      {lastHistoryResult.nodeId
                        ? ` · 节点 ${lastHistoryResult.nodeId}`
                        : ''}
                    </p>
                    <p className="text-[var(--muted-foreground)] num-tabular">
                      扫描{' '}
                      <strong className="text-[var(--foreground)]">
                        {lastHistoryResult.scanned}
                      </strong>{' '}
                      · 新入队{' '}
                      <strong className="text-[var(--foreground)]">
                        {lastHistoryResult.enqueued}
                      </strong>
                    </p>
                    <div className="grid grid-cols-2 gap-x-3 gap-y-1 text-[11.5px] text-[var(--muted-foreground)] sm:grid-cols-3 num-tabular">
                      <span>
                        已同步跳过：
                        <strong className="text-[var(--foreground)]">
                          {lastHistoryResult.skippedAlreadySynced}
                        </strong>
                      </span>
                      <span>
                        已排队跳过：
                        <strong className="text-[var(--foreground)]">
                          {lastHistoryResult.skippedAlreadyQueued}
                        </strong>
                      </span>
                      <span>
                        无本地跳过：
                        <strong className="text-[var(--foreground)]">
                          {lastHistoryResult.skippedNoLocal}
                        </strong>
                      </span>
                      <span>
                        无归属跳过：
                        <strong className="text-[var(--foreground)]">
                          {lastHistoryResult.skippedUnowned}
                        </strong>
                      </span>
                      <span>
                        已过期跳过：
                        <strong className="text-[var(--foreground)]">
                          {lastHistoryResult.skippedExpired}
                        </strong>
                      </span>
                      <span>
                        其他节点跳过：
                        <strong className="text-[var(--foreground)]">
                          {lastHistoryResult.skippedOtherNode}
                        </strong>
                      </span>
                    </div>
                  </div>
                )}
              </div>

              {/* 4. 失败全量重试与副本核验 */}
              <div className="space-y-3 rounded-xl border border-[var(--border)] bg-[var(--canvas)]/45 p-3.5">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="space-y-0.5">
                    <p className="text-[12.5px] font-semibold text-[var(--foreground)]">
                      失败任务重试与副本核验
                    </p>
                    <p className="text-[11.5px] text-[var(--muted-foreground)]">
                      核验默认仅检查本地与暂存（零远端请求）；仅勾选后才向 WebDAV 发起远端校验。
                    </p>
                  </div>

                  <Button
                    variant="outline"
                    size="sm"
                    disabled={
                      writesGloballyDisabled ||
                      !canRetrySync ||
                      Boolean(syncError) ||
                      !syncStatus ||
                      syncStatus.failed <= 0
                    }
                    title={
                      syncError
                        ? '同步队列状态刷新失败，快照已陈旧，已锁定全量失败重试，请先刷新队列恢复'
                        : undefined
                    }
                    onClick={() => {
                      if (!syncStatus || syncStatus.failed <= 0 || syncError) {
                        return
                      }
                      setConfirmIntent({
                        kind: 'retry_all',
                        failedCount: syncStatus.failed,
                        pausedNodeDisabledCount: syncStatus.pausedNodeDisabled,
                      })
                    }}
                  >
                    {activeWrite === 'retry_all' ? (
                      <Loader2 className="size-3.5 animate-spin" aria-hidden="true" />
                    ) : (
                      <RotateCcw className="size-3.5" aria-hidden="true" />
                    )}
                    <span>
                      重试全部失败任务 ({syncStatus?.failed ?? 0})
                    </span>
                  </Button>
                </div>

                <div className="flex flex-col gap-2.5 border-t border-[var(--border)] pt-3 sm:flex-row sm:items-center sm:justify-between">
                  <div className="flex flex-wrap items-center gap-2.5">
                    <label className="inline-flex cursor-pointer items-center gap-2.5 text-[12.5px] text-[var(--foreground)] select-none">
                      <StretchSwitch
                        size="sm"
                        checked={verifyRemoteOnReconcile}
                        disabled={writesGloballyDisabled || !canReconcile}
                        aria-label="同时核验 WebDAV 远端副本"
                        onCheckedChange={(checked) =>
                          setVerifyRemoteOnReconcile(checked)
                        }
                      />
                      <span>同时核验 WebDAV 远端副本</span>
                    </label>

                    {verifyRemoteOnReconcile && enabledNodes.length > 0 && (
                      <Select
                        value={reconcileNodeId}
                        disabled={writesGloballyDisabled || !canReconcile}
                        onValueChange={setReconcileNodeId}
                      >
                        <SelectTrigger
                          aria-label="指定远端核验目标节点"
                          className="h-8 w-[190px] text-[12px]"
                        >
                          <SelectValue placeholder="全部启用节点" />
                        </SelectTrigger>
                        <SelectContent>
                          <SelectItem value={RECONCILE_ALL_NODES_VALUE}>
                            全部启用节点
                          </SelectItem>
                          {enabledNodes.map((node) => (
                            <SelectItem key={node.id} value={node.id}>
                              仅节点：{node.name || node.id}
                            </SelectItem>
                          ))}
                        </SelectContent>
                      </Select>
                    )}
                  </div>

                  <Button
                    variant="outline"
                    size="sm"
                    disabled={writesGloballyDisabled || !canReconcile}
                    onClick={() => void executeReconcile()}
                    className="shrink-0"
                  >
                    {activeWrite === 'reconcile' ? (
                      <Loader2 className="size-3.5 animate-spin" aria-hidden="true" />
                    ) : (
                      <CheckCircle2 className="size-3.5" aria-hidden="true" />
                    )}
                    <span>
                      {activeWrite === 'reconcile'
                        ? '核验中…'
                        : verifyRemoteOnReconcile
                          ? '核验本地与远端副本'
                          : '核验本地副本'}
                    </span>
                  </Button>
                </div>

                {lastReconcileResult && (
                  <div className="space-y-2 rounded-lg border border-[var(--border)] bg-[var(--card)] p-3 text-[12px]">
                    <p className="font-semibold text-[var(--foreground)]">
                      副本核验报告（服务端未返回字段明确标为“未执行/未返回”）
                    </p>
                    <div className="grid grid-cols-1 gap-2 sm:grid-cols-3">
                      <div className="rounded-lg border border-[var(--border)] bg-[var(--canvas)]/60 p-2.5 text-[11.5px] num-tabular">
                        <p className="font-semibold text-[var(--foreground)]">
                          本地正式原图
                        </p>
                        <p className="mt-1 text-[var(--muted-foreground)]">
                          可用 <strong className="text-[var(--foreground)]">{lastReconcileResult.available}</strong> · 缺失{' '}
                          <strong className="text-[var(--foreground)]">{lastReconcileResult.missing}</strong>
                        </p>
                      </div>
                      <div className="rounded-lg border border-[var(--border)] bg-[var(--canvas)]/60 p-2.5 text-[11.5px] num-tabular">
                        <p className="font-semibold text-[var(--foreground)]">
                          本地私有暂存
                        </p>
                        <p className="mt-1 text-[var(--muted-foreground)]">
                          可用 <strong className="text-[var(--foreground)]">{renderNullableMetric(lastReconcileResult.stagingAvailable)}</strong> · 缺失{' '}
                          <strong className="text-[var(--foreground)]">{renderNullableMetric(lastReconcileResult.stagingMissing)}</strong>
                        </p>
                      </div>
                      <div className="rounded-lg border border-[var(--border)] bg-[var(--canvas)]/60 p-2.5 text-[11.5px] num-tabular">
                        <p className="font-semibold text-[var(--foreground)]">
                          WebDAV 远端副本
                        </p>
                        <p className="mt-1 text-[var(--muted-foreground)]">
                          扫描 <strong className="text-[var(--foreground)]">{renderNullableMetric(lastReconcileResult.remoteScanned)}</strong> · 已核验{' '}
                          <strong className="text-[var(--foreground)]">{renderNullableMetric(lastReconcileResult.remoteVerified)}</strong> · 缺失{' '}
                          <strong className="text-[var(--foreground)]">{renderNullableMetric(lastReconcileResult.remoteMissing)}</strong>
                        </p>
                        <p className="mt-0.5 text-[var(--muted-foreground)]">
                          内容不符 <strong className="text-[var(--foreground)]">{renderNullableMetric(lastReconcileResult.remoteMismatch)}</strong> · 停用跳过{' '}
                          <strong className="text-[var(--foreground)]">{renderNullableMetric(lastReconcileResult.remoteSkippedDisabled)}</strong> · 错误{' '}
                          <strong className="text-[var(--foreground)]">{renderNullableMetric(lastReconcileResult.remoteErrors)}</strong>
                        </p>
                      </div>
                    </div>
                  </div>
                )}
              </div>

              {/* 5. 按已保存策略实际保留清理 */}
              <div className="space-y-2.5 rounded-xl border border-[var(--border)] bg-[var(--canvas)]/45 p-3.5">
                <div className="flex flex-col gap-2.5 sm:flex-row sm:items-center sm:justify-between">
                  <div className="space-y-0.5">
                    <p className="text-[12.5px] font-semibold text-[var(--foreground)]">
                      按已保存策略执行保留期清理（实际删除，非预演）
                    </p>
                    <p className="text-[11.5px] leading-relaxed text-[var(--muted-foreground)]">
                      按系统已保存的本地/远端/缩略图保留天数实际删除到期文件，自动保护未同步原图；严禁自动执行或出错自动重试。
                    </p>
                  </div>
                  <Button
                    variant="destructive"
                    size="sm"
                    disabled={writesGloballyDisabled || !canRunRetention}
                    onClick={() => setConfirmIntent({ kind: 'retention' })}
                    className="shrink-0"
                  >
                    {activeWrite === 'retention' ? (
                      <Loader2 className="size-3.5 animate-spin" aria-hidden="true" />
                    ) : (
                      <Trash2 className="size-3.5" aria-hidden="true" />
                    )}
                    <span>
                      {activeWrite === 'retention'
                        ? '正在执行清理…'
                        : '执行保留期清理'}
                    </span>
                  </Button>
                </div>

                {lastRetentionResult && (
                  <div className="space-y-2 rounded-lg border border-[var(--border)] bg-[var(--card)] p-3 text-[12px]">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <span className="font-semibold text-[var(--foreground)]">
                        保留期实际清理报告
                      </span>
                      <span className="font-mono-tech text-[11px] text-[var(--muted-foreground)]">
                        {formatReplicaDateTime(lastRetentionResult.runAt)}
                      </span>
                    </div>
                    <div className="grid grid-cols-1 gap-2 sm:grid-cols-3">
                      <div className="rounded-lg border border-[var(--border)] bg-[var(--canvas)]/60 p-2.5 text-[11.5px] num-tabular">
                        <div className="flex items-center justify-between gap-1">
                          <span className="font-semibold text-[var(--foreground)]">
                            本地正式原图
                          </span>
                          {lastRetentionResult.local.errors > 0 && (
                            <Badge variant="abnormal">
                              错误 {lastRetentionResult.local.errors}
                            </Badge>
                          )}
                        </div>
                        <p className="mt-1 text-[var(--muted-foreground)]">
                          扫描 <strong>{lastRetentionResult.local.scanned}</strong> · 删除{' '}
                          <strong>{lastRetentionResult.local.removed}</strong> · 释放{' '}
                          <strong>{formatGalleryBytes(lastRetentionResult.local.freedBytes)}</strong>
                        </p>
                        <p className="mt-0.5 text-[var(--muted-foreground)]">
                          保护未同步 <strong>{lastRetentionResult.local.protectedUnsynced}</strong> · 无时间戳跳过{' '}
                          <strong>{lastRetentionResult.local.skippedNoTimestamp}</strong>
                        </p>
                      </div>

                      <div className="rounded-lg border border-[var(--border)] bg-[var(--canvas)]/60 p-2.5 text-[11.5px] num-tabular">
                        <div className="flex flex-wrap items-center justify-between gap-1">
                          <span className="font-semibold text-[var(--foreground)]">
                            WebDAV 远端原图
                          </span>
                          <Badge
                            variant={
                              lastRetentionResult.remote.enabled
                                ? 'info'
                                : 'disabled'
                            }
                          >
                            {lastRetentionResult.remote.enabled
                              ? '自动清理开启'
                              : '自动清理关闭'}
                          </Badge>
                        </div>
                        <p className="mt-1 text-[var(--muted-foreground)]">
                          扫描 <strong>{lastRetentionResult.remote.scanned}</strong> · 候选{' '}
                          <strong>{lastRetentionResult.remote.candidates}</strong> · 删除{' '}
                          <strong>{lastRetentionResult.remote.removed}</strong> · 释放{' '}
                          <strong>{formatGalleryBytes(lastRetentionResult.remote.freedBytes)}</strong>
                        </p>
                        <p className="mt-0.5 text-[var(--muted-foreground)]">
                          保护：无归属 <strong>{lastRetentionResult.remote.protectedUnowned}</strong> / 在途{' '}
                          <strong>{lastRetentionResult.remote.protectedInFlight}</strong> / 不符{' '}
                          <strong>{lastRetentionResult.remote.protectedMismatch}</strong> · 停用跳过{' '}
                          <strong>{lastRetentionResult.remote.skippedDisabled}</strong> · 错误{' '}
                          <strong>{lastRetentionResult.remote.errors}</strong>
                        </p>
                      </div>

                      <div className="rounded-lg border border-[var(--border)] bg-[var(--canvas)]/60 p-2.5 text-[11.5px] num-tabular">
                        <div className="flex items-center justify-between gap-1">
                          <span className="font-semibold text-[var(--foreground)]">
                            本地缩略图缓存
                          </span>
                          {lastRetentionResult.thumbnails.errors > 0 && (
                            <Badge variant="abnormal">
                              错误 {lastRetentionResult.thumbnails.errors}
                            </Badge>
                          )}
                        </div>
                        <p className="mt-1 text-[var(--muted-foreground)]">
                          扫描 <strong>{lastRetentionResult.thumbnails.scanned}</strong> · 删除{' '}
                          <strong>{lastRetentionResult.thumbnails.removed}</strong> · 释放{' '}
                          <strong>{formatGalleryBytes(lastRetentionResult.thumbnails.freedBytes)}</strong>
                        </p>
                      </div>
                    </div>
                  </div>
                )}
              </div>

              {/* 6. 最近同步异常与节点停用暂停记录 */}
              {recentErrors.length > 0 && (
                <div className="space-y-3 rounded-xl border border-[var(--border)] bg-[var(--canvas)]/45 p-3.5">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <p className="text-[12.5px] font-semibold text-[var(--foreground)]">
                      最近同步失败与节点停用暂停记录（已脱敏）
                    </p>
                    <div className="flex flex-wrap items-center gap-1.5">
                      {failedErrorItems.length > 0 && (
                        <Badge variant="abnormal">
                          {failedErrorItems.length} 条失败
                        </Badge>
                      )}
                      {pausedNodeDisabledItems.length > 0 && (
                        <Badge variant="limited">
                          {pausedNodeDisabledItems.length} 条节点停用
                        </Badge>
                      )}
                    </div>
                  </div>

                  {failedErrorItems.length > 0 && (
                    <div className="space-y-2">
                      <p className="text-[11.5px] font-semibold text-[var(--status-abnormal)]">
                        失败作业（仅具合法作业编号支持单作业重试，缺少作业编号禁止降级全量）
                      </p>
                      {failedErrorItems.map((errItem, idx) => {
                        const rowKey = errorItemKey(errItem, idx)
                        const hasJobId = errItem.jobId.trim().length > 0
                        const isThisRetrying = retryingJobKey === rowKey
                        return (
                          <div
                            key={rowKey}
                            className="flex flex-wrap items-start justify-between gap-2 rounded-lg border border-[var(--border)] bg-[var(--card)] p-2.5"
                          >
                            <div className="min-w-0 flex-1 space-y-1">
                              <div className="flex flex-wrap items-center gap-1.5">
                                <Badge variant="abnormal">补传失败</Badge>
                                <code
                                  className="font-mono-tech max-w-full truncate text-[11.5px] font-medium text-[var(--foreground)]"
                                  title={errItem.rel}
                                >
                                  {errItem.rel || '未知相对路径'}
                                </code>
                                {errItem.nodeId && (
                                  <Badge variant="neutral">
                                    节点 {errItem.nodeId}
                                  </Badge>
                                )}
                                {formatSourceKindLabel(errItem.sourceKind) && (
                                  <Badge variant="neutral">
                                    {formatSourceKindLabel(errItem.sourceKind)}
                                  </Badge>
                                )}
                                <Badge variant="limited">
                                  尝试 {errItem.attempts}/{errItem.maxAttempts}
                                </Badge>
                                <span className="text-[11px] text-[var(--muted-foreground)]">
                                  {formatReplicaDateTime(errItem.updatedAt)}
                                </span>
                              </div>
                              <p className="break-words text-[12px] text-[var(--status-abnormal)]">
                                {sanitizeSyncError(errItem.lastError) ||
                                  '远端同步失败，请检查目标节点状态后重试'}
                              </p>
                            </div>

                            <Button
                              variant="outline"
                              size="sm"
                              disabled={
                                writesGloballyDisabled ||
                                !canRetrySync ||
                                Boolean(syncError) ||
                                !hasJobId
                              }
                              title={
                                !hasJobId
                                  ? '该记录缺少作业编号，已禁用单作业重试以防误触发全量重试'
                                  : syncError
                                    ? '同步队列状态刷新失败，快照已陈旧，已锁定单作业重试，请先刷新队列恢复'
                                    : undefined
                              }
                              onClick={() =>
                                void executeSingleJobRetry(errItem, rowKey)
                              }
                              className="h-7 shrink-0 px-2.5 text-[11.5px]"
                            >
                              {isThisRetrying ? (
                                <Loader2
                                  className="size-3 animate-spin"
                                  aria-hidden="true"
                                />
                              ) : (
                                <RotateCcw
                                  className="size-3"
                                  aria-hidden="true"
                                />
                              )}
                              <span>
                                {isThisRetrying
                                  ? '重试中…'
                                  : hasJobId
                                    ? '重试此作业'
                                    : '缺作业 ID'}
                              </span>
                            </Button>
                          </div>
                        )
                      })}
                    </div>
                  )}

                  {pausedNodeDisabledItems.length > 0 && (
                    <div className="space-y-2">
                      <p className="text-[11.5px] font-semibold text-[var(--status-limited)]">
                        节点停用暂停任务（请先前往「系统设置 → 图片存储」启用对应节点）
                      </p>
                      {pausedNodeDisabledItems.map((errItem, idx) => {
                        const rowKey = errorItemKey(errItem, idx)
                        return (
                          <div
                            key={rowKey}
                            className="flex flex-wrap items-start justify-between gap-2 rounded-lg border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/25 p-2.5"
                          >
                            <div className="min-w-0 flex-1 space-y-1">
                              <div className="flex flex-wrap items-center gap-1.5">
                                <Badge variant="limited">节点停用</Badge>
                                <code
                                  className="font-mono-tech max-w-full truncate text-[11.5px] font-medium text-[var(--foreground)]"
                                  title={errItem.rel}
                                >
                                  {errItem.rel || '未知相对路径'}
                                </code>
                                {errItem.nodeId && (
                                  <Badge variant="neutral">
                                    节点 {errItem.nodeId}
                                  </Badge>
                                )}
                                <span className="text-[11px] text-[var(--muted-foreground)]">
                                  {formatReplicaDateTime(errItem.updatedAt)}
                                </span>
                              </div>
                              <p className="break-words text-[12px] text-[var(--muted-foreground)]">
                                {sanitizeSyncError(errItem.lastError) ||
                                  '绑定的 WebDAV 节点已停用，重新启用后可恢复同步。'}
                              </p>
                            </div>
                            <Button
                              variant="outline"
                              size="sm"
                              disabled
                              title="请先在系统设置中启用对应 WebDAV 节点"
                              className="h-7 shrink-0 px-2.5 text-[11.5px]"
                            >
                              需先启用节点
                            </Button>
                          </div>
                        )
                      })}
                    </div>
                  )}
                </div>
              )}
            </section>
          </div>

          {/* 底栏 */}
          <footer className="flex shrink-0 flex-wrap items-center justify-between gap-2 border-t border-[var(--border)] bg-[var(--card)] px-5 py-3">
            <Button
              variant="outline"
              size="sm"
              disabled={
                syncLoading || summaryLoading || nodesLoading || isBusyWriting
              }
              aria-busy={manualRefreshAllLoading}
              onClick={() =>
                void loadAllParallel({
                  omitBatchId: false,
                  clearFeedback: false,
                  manual: true,
                })
              }
            >
              <RefreshCw
                className={cn(
                  'size-3.5',
                  manualRefreshAllLoading && 'animate-spin',
                )}
                aria-hidden="true"
              />
              <span>刷新全部状态</span>
            </Button>

            <Button
              variant="primary"
              size="sm"
              disabled={isBusyWriting}
              onClick={() => handleModalOpenChange(false)}
            >
              关闭
            </Button>
          </footer>
        </DialogContent>
      </Dialog>

      {/* 独立二次确认对话框（始终挂载以保留关闭自动回焦链：历史补传目标节点 / 全量失败重试 / 实际保留清理） */}
      <ConfirmActionDialog
        open={confirmDialogConfig !== null}
        onOpenChange={(nextOpen) => {
          if (!nextOpen && !isBusyWriting) {
            setConfirmIntent(null)
          }
        }}
        title={confirmDialogConfig?.title ?? ''}
        description={confirmDialogConfig?.description ?? ''}
        summaryItems={confirmDialogConfig?.summaryItems ?? []}
        warningNote={confirmDialogConfig?.warningNote}
        confirmLabel={confirmDialogConfig?.confirmLabel}
        submittingLabel={confirmDialogConfig?.submittingLabel}
        confirmVariant={confirmDialogConfig?.confirmVariant ?? 'primary'}
        submitting={isBusyWriting}
        onConfirm={handleConfirmDialogAction}
      />
    </>
  )
}
