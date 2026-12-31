import * as React from 'react'
import {
  AlertTriangle,
  Check,
  Copy,
  Download,
  ExternalLink,
  Eye,
  FolderSearch,
  Info,
  Loader2,
  ShieldAlert,
} from 'lucide-react'
import { toast } from 'sonner'
import { isAbortError } from '@/api/http'
import { sanitizeSafeErrorText } from '@/api/schemas'
import {
  CollapsibleErrorBar,
  CopyIconButton,
} from '@/components/console/CollapsibleErrorBar'
import { DrawerPagerNav } from '@/components/console/DrawerPagerNav'
import {
  PrivateMediaImage,
  buildCopyablePrivateMediaLink,
  downloadPrivateMedia,
} from '@/components/console/PrivateMediaImage'
import { RefreshIconButton } from '@/components/console/RefreshIconButton'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from '@/components/ui/dialog'
import {
  ConsoleServiceError,
  type ImageTaskArtifactItem,
  type ImageTaskDetailResponse,
} from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import { useDelayedLoading } from '@/hooks/useDelayedLoading'
import { useDrawerPager } from '@/hooks/useDrawerPager'
import { useIsMobileViewport } from '@/hooks/useMediaQuery'
import {
  buildArtifactDownloadFilename,
  formatFileSize,
  formatRecoveryReason,
  formatTaskCallerKindLabel,
  formatTaskChannelLabel,
  formatTaskElapsed,
  formatTaskOperationLabel,
  formatTaskTimestampUtc8,
  generationStateMeta,
  recoveryStateMeta,
  resolveArtifactDisplayMeta,
  settlementStateMeta,
  storageSummaryMeta,
  type ArtifactDisplayMeta,
} from '@/features/image-tasks/imageTasksMeta'
import { copyTextSafely, restoreFocusSafely } from '@/features/logs/logsFormat'
import { isValidOpsTaskId } from '@/lib/opsHandoff'
import { cn } from '@/lib/utils'

export interface ImageTaskDetailModalProps {
  open: boolean
  taskId: string | null
  expectedChannel?: string | null
  expectedCallerKind?: string | null
  /** 从图片任务台账打开时传入当前页有序任务 ID 列表；从单条日志/图库深链打开时传空自动隐藏翻阅器 */
  orderedTaskIds?: readonly string[]
  onSelectTaskId?: (nextTaskId: string) => void
  onOpenChange: (open: boolean) => void
  onOpenInGallery: (taskId: string, imageIndex?: number) => void
  onOpenInPendingVerification: (taskId: string) => void
}

type DetailErrorCategory =
  | 'not_found'
  | 'unavailable'
  | 'mismatch'
  | 'validation'
  | 'forbidden'
  | 'generic'

type DetailLoadState =
  | { status: 'loading' }
  | { status: 'loaded'; detail: ImageTaskDetailResponse }
  | { status: 'error'; category: DetailErrorCategory; title: string; message: string }

interface PreviewArtifactState {
  readonly scopeKey: string
  readonly artifact: ImageTaskArtifactItem
  readonly meta: ArtifactDisplayMeta
}

function classifyDetailError(err: unknown): {
  category: DetailErrorCategory
  title: string
  message: string
} {
  if (err instanceof ConsoleServiceError) {
    if (err.status === 404) {
      return {
        category: 'not_found',
        title: '未找到对应图片任务',
        message:
          '未找到该图片任务，可能已被清理、未创建可见任务记录或不属于当前历史。',
      }
    }
    if (err.status === 503 || err.kind === 'maintenance' || err.kind === 'unavailable') {
      return {
        category: 'unavailable',
        title: '图片任务查询暂不可用',
        message:
          sanitizeSafeErrorText(err.message) ??
          '后端任务存储读取暂不可用或处于维护状态，请稍后重试。',
      }
    }
    if (err.status === 403) {
      return {
        category: 'forbidden',
        title: '无权访问或归属校验未通过',
        message:
          sanitizeSafeErrorText(err.message) ??
          '当前会话无权访问该任务或归属校验未通过。',
      }
    }
    if (err.status === 409 || err.code === 'task_id_mismatch') {
      return {
        category: 'mismatch',
        title: '任务核验冲突，已拒绝展示',
        message:
          sanitizeSafeErrorText(err.message) ??
          '返回的任务记录与请求目标或来源证据不一致，已拒绝展示。',
      }
    }
    if (err.status === 400 || err.kind === 'validation') {
      return {
        category: 'validation',
        title: '任务号格式无效',
        message:
          sanitizeSafeErrorText(err.message) ??
          '任务 ID 格式不合法，无法查询对应图片任务。',
      }
    }
    return {
      category: 'generic',
      title: '读取图片任务详情失败',
      message:
        sanitizeSafeErrorText(err.message) ??
        '读取图片任务详情失败，请稍后重试。',
    }
  }
  return {
    category: 'generic',
    title: '读取图片任务详情失败',
    message:
      err instanceof Error
        ? (sanitizeSafeErrorText(err.message) ??
          '读取图片任务详情失败，请稍后重试。')
        : '读取图片任务详情失败，请稍后重试。',
  }
}

function relatedLogBadgeVariant(
  bucket: string,
  statusCode: number,
): 'normal' | 'limited' | 'abnormal' | 'neutral' {
  const b = bucket.trim().toLowerCase()
  if (b === 'success' || (statusCode >= 200 && statusCode < 300)) return 'normal'
  if (b === 'limited' || statusCode === 429) return 'limited'
  if (b === 'failed' || statusCode >= 400) return 'abnormal'
  return 'neutral'
}

function settlementNarrative(detail: ImageTaskDetailResponse): string {
  const s = detail.settlement
  if (s.state === 'settled') {
    if (s.usageEntryAggregatedOrPruned) {
      return '已完成唯一用量结算；对应的原始用量明细行已归并或按保留策略清理，但已结算事实不受影响。'
    }
    if (s.usageEntryPresent) {
      return '已完成唯一用量结算，且保留对应的独立用量明细行。'
    }
    return '已完成唯一用量结算。'
  }
  return settlementStateMeta(s.state).description
}

/**
 * 共享图片任务详情弹窗（供系统日志详情抽屉、图片任务台账、待核验列表共用）：
 * - 按需调用 `getImageTaskDetail(taskId, signal)`，严格绑定 `sessionEpoch`，关闭或切换 `taskId` 立即 abort；
 * - 二次复核 `item.taskId === taskId` 及 `expectedChannel` / `expectedCallerKind`，失配立即清除详情拒显；
 * - 生成状态、计量结算状态、恢复记录、逐图副本与关联日志分维度清晰展示，绝不渲染/复制/导出 `resolution_token`；
 * - 逐层 Esc 仅关闭顶层（先关原图预览弹窗，再关任务详情弹窗），关闭后回焦原触发元素。
 */
export function ImageTaskDetailModal({
  open,
  taskId,
  expectedChannel,
  expectedCallerKind,
  orderedTaskIds,
  onSelectTaskId,
  onOpenChange,
  onOpenInGallery,
  onOpenInPendingVerification,
}: ImageTaskDetailModalProps) {
  const { dataSource } = useConsoleServices()
  const session = useAuthSession()
  const isMobile = useIsMobileViewport()

  const trimmedTaskId = (taskId ?? '').trim()
  const normalizedExpectedChannel = (expectedChannel ?? '').trim().toLowerCase()
  const normalizedExpectedCallerKind = (expectedCallerKind ?? '')
    .trim()
    .toLowerCase()
  const isOpen = open && Boolean(trimmedTaskId) && session.authenticated
  const scopeKey = isOpen
    ? `${session.sessionEpoch}|${trimmedTaskId}|${normalizedExpectedChannel}|${normalizedExpectedCallerKind}`
    : ''

  const [entry, setEntry] = React.useState<{
    scopeKey: string
    state: DetailLoadState
  }>({
    scopeKey: '',
    state: { status: 'loading' },
  })
  const [previewScoped, setPreviewScoped] =
    React.useState<PreviewArtifactState | null>(null)
  const [downloadingIndex, setDownloadingIndex] = React.useState<number | null>(
    null,
  )
  const [copiedPreviewLink, setCopiedPreviewLink] = React.useState(false)
  const [manualRefreshing, setManualRefreshing] = React.useState(false)

  const requestSeqRef = React.useRef(0)
  const activeControllerRef = React.useRef<AbortController | null>(null)
  const downloadAbortRef = React.useRef<AbortController | null>(null)
  const outerReturnFocusRef = React.useRef<HTMLElement | null>(null)
  const previewReturnFocusRef = React.useRef<HTMLElement | null>(null)
  const wasOpenRef = React.useRef(false)
  const handledOuterFocusRef = React.useRef(false)
  const previewCopyTimerRef = React.useRef<number | null>(null)
  const mountedRef = React.useRef(true)
  const isOpenRef = React.useRef(isOpen)
  const activeScopeKeyRef = React.useRef(scopeKey)
  const onOpenChangeRef = React.useRef(onOpenChange)

  React.useLayoutEffect(() => {
    isOpenRef.current = isOpen
    activeScopeKeyRef.current = scopeKey
    onOpenChangeRef.current = onOpenChange
  })

  const activePreview =
    previewScoped && previewScoped.scopeKey === scopeKey ? previewScoped : null

  const pager = useDrawerPager({
    open: isOpen,
    activeId: trimmedTaskId || null,
    orderedIds: orderedTaskIds ?? [],
    onSelect: (nextId) => {
      setPreviewScoped(null)
      onSelectTaskId?.(nextId)
    },
    shortcutDisabled: Boolean(activePreview),
  })

  const abortActiveFetch = React.useCallback(() => {
    requestSeqRef.current += 1
    if (activeControllerRef.current) {
      activeControllerRef.current.abort()
      activeControllerRef.current = null
    }
  }, [])

  const abortActiveDownload = React.useCallback(() => {
    if (downloadAbortRef.current) {
      downloadAbortRef.current.abort()
      downloadAbortRef.current = null
    }
  }, [])

  const restoreOuterFocusOnce = React.useCallback(() => {
    if (handledOuterFocusRef.current) return
    handledOuterFocusRef.current = true
    const target = outerReturnFocusRef.current
    outerReturnFocusRef.current = null
    restoreFocusSafely(target)
  }, [])

  React.useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
      isOpenRef.current = false
      abortActiveFetch()
      abortActiveDownload()
      if (previewCopyTimerRef.current !== null) {
        window.clearTimeout(previewCopyTimerRef.current)
        previewCopyTimerRef.current = null
      }
    }
  }, [abortActiveDownload, abortActiveFetch])

  // 浏览器 pagehide 立即 abort 详情与下载请求、关闭内层原图预览与外层弹窗并清空内存详情
  React.useEffect(() => {
    if (typeof window === 'undefined') return
    const handlePageHide = () => {
      const wasCurrentlyOpen = isOpenRef.current
      isOpenRef.current = false
      abortActiveFetch()
      abortActiveDownload()
      if (previewCopyTimerRef.current !== null) {
        window.clearTimeout(previewCopyTimerRef.current)
        previewCopyTimerRef.current = null
      }
      setDownloadingIndex(null)
      setCopiedPreviewLink(false)
      setManualRefreshing(false)
      setPreviewScoped(null)
      setEntry({ scopeKey: '', state: { status: 'loading' } })
      previewReturnFocusRef.current = null
      outerReturnFocusRef.current = null
      if (wasCurrentlyOpen) {
        onOpenChangeRef.current(false)
      }
    }
    window.addEventListener('pagehide', handlePageHide)
    return () => {
      window.removeEventListener('pagehide', handlePageHide)
    }
  }, [abortActiveDownload, abortActiveFetch])

  // 关闭时回焦原触发元素（或回退到 #console-page-heading），并立即释放 returnFocusRef
  React.useEffect(() => {
    if (isOpen) {
      wasOpenRef.current = true
      handledOuterFocusRef.current = false
      return
    }
    abortActiveDownload()
    if (wasOpenRef.current) {
      wasOpenRef.current = false
      restoreOuterFocusOnce()
    }
  }, [abortActiveDownload, isOpen, restoreOuterFocusOnce])

  const executeFetch = React.useCallback(
    (
      targetScopeKey: string,
      targetTaskId: string,
      targetExpectedChannel: string,
      targetExpectedCallerKind: string,
    ): Promise<void> => {
      abortActiveFetch()
      if (!isValidOpsTaskId(targetTaskId)) return Promise.resolve()
      const fetchDetail = dataSource.getImageTaskDetail
      if (typeof fetchDetail !== 'function') return Promise.resolve()

      const seq = requestSeqRef.current + 1
      requestSeqRef.current = seq
      const controller = new AbortController()
      activeControllerRef.current = controller

      return (async () => {
        try {
          const res = await fetchDetail(targetTaskId, controller.signal)
          if (
            !mountedRef.current ||
            seq !== requestSeqRef.current ||
            controller.signal.aborted
          ) {
            return
          }

          // 响应二次核验 1：任务号必须大小写精确一致
          if (res.item.taskId !== targetTaskId) {
            setEntry({
              scopeKey: targetScopeKey,
              state: {
                status: 'error',
                category: 'mismatch',
                title: '任务号核验错配，已拒绝展示',
                message: `返回的图片任务号（${res.item.taskId}）与请求目标（${targetTaskId}）不一致，已清除详情并拒绝展示。`,
              },
            })
            return
          }

          // 响应二次核验 2：调用方传入 expectedChannel / expectedCallerKind 时严格全等核验（含空串拒显，杜绝绕过）
          const actualChannel = (res.item.channelId ?? '').trim().toLowerCase()
          const actualCallerKind = (res.item.callerKind ?? '')
            .trim()
            .toLowerCase()
          const mismatchParts: string[] = []
          if (
            targetExpectedChannel &&
            actualChannel !== targetExpectedChannel
          ) {
            mismatchParts.push(
              `渠道不匹配（预期 ${targetExpectedChannel}，实际 ${actualChannel || '空值'}）`,
            )
          }
          if (
            targetExpectedCallerKind &&
            actualCallerKind !== targetExpectedCallerKind
          ) {
            mismatchParts.push(
              `调用方归属不匹配（预期 ${targetExpectedCallerKind}，实际 ${actualCallerKind || '空值'}）`,
            )
          }

          if (mismatchParts.length > 0) {
            setEntry({
              scopeKey: targetScopeKey,
              state: {
                status: 'error',
                category: 'mismatch',
                title: '任务归属核验错配，已拒绝展示',
                message: `返回的图片任务与来源日志核验不一致：${mismatchParts.join('；')}。已清除详情并拒绝展示该记录。`,
              },
            })
            return
          }

          setEntry({
            scopeKey: targetScopeKey,
            state: { status: 'loaded', detail: res },
          })
        } catch (err) {
          if (
            !mountedRef.current ||
            seq !== requestSeqRef.current ||
            controller.signal.aborted ||
            isAbortError(err)
          ) {
            return
          }
          const classified = classifyDetailError(err)
          setEntry({
            scopeKey: targetScopeKey,
            state: {
              status: 'error',
              category: classified.category,
              title: classified.title,
              message: classified.message,
            },
          })
        } finally {
          if (activeControllerRef.current === controller) {
            activeControllerRef.current = null
          }
        }
      })()
    },
    [abortActiveFetch, dataSource],
  )

  React.useEffect(() => {
    if (!isOpen || !scopeKey || !trimmedTaskId) {
      abortActiveFetch()
      abortActiveDownload()
      return
    }
    void executeFetch(
      scopeKey,
      trimmedTaskId,
      normalizedExpectedChannel,
      normalizedExpectedCallerKind,
    )
    return () => {
      abortActiveFetch()
      abortActiveDownload()
    }
  }, [
    abortActiveDownload,
    abortActiveFetch,
    executeFetch,
    isOpen,
    normalizedExpectedCallerKind,
    normalizedExpectedChannel,
    scopeKey,
    trimmedTaskId,
  ])

  const syncPreconditionError: DetailLoadState | null = !isOpen
    ? null
    : !isValidOpsTaskId(trimmedTaskId)
      ? {
          status: 'error',
          category: 'validation',
          title: '任务号格式无效',
          message:
            '任务 ID 格式不合法，仅允许 1–128 位字母、数字及 _ . : -，且不能为 "." 或包含 ".."。',
        }
      : typeof dataSource.getImageTaskDetail !== 'function'
        ? {
            status: 'error',
            category: 'unavailable',
            title: '当前数据源不支持任务详情查询',
            message: '当前控制台数据源未装配图片任务详情接口。',
          }
        : null

  const effectiveState: DetailLoadState =
    syncPreconditionError ??
    (entry.scopeKey === scopeKey ? entry.state : { status: 'loading' })
  const detail =
    effectiveState.status === 'loaded' ? effectiveState.detail : null
  const isInitialLoading = effectiveState.status === 'loading'
  const showSkeleton = useDelayedLoading(isInitialLoading, 150)

  const handleManualRefresh = React.useCallback(async () => {
    if (!isOpen || !scopeKey || !trimmedTaskId) return
    setManualRefreshing(true)
    try {
      await executeFetch(
        scopeKey,
        trimmedTaskId,
        normalizedExpectedChannel,
        normalizedExpectedCallerKind,
      )
    } finally {
      if (mountedRef.current) {
        setManualRefreshing(false)
      }
    }
  }, [
    executeFetch,
    isOpen,
    normalizedExpectedCallerKind,
    normalizedExpectedChannel,
    scopeKey,
    trimmedTaskId,
  ])

  const handleDownloadArtifact = async (
    artifact: ImageTaskArtifactItem,
    meta: ArtifactDisplayMeta,
  ) => {
    if (!detail || !meta.canPreviewOrDownload || !isOpenRef.current) return
    const filename = buildArtifactDownloadFilename(artifact, detail.item.taskId)
    abortActiveDownload()
    const controller = new AbortController()
    downloadAbortRef.current = controller
    const startScopeKey = scopeKey
    setDownloadingIndex(artifact.imageIndex)
    try {
      await downloadPrivateMedia(dataSource, {
        url: meta.safeOriginalUrl,
        fallbackLogicalPath: meta.fallbackOriginalLogicalPath || null,
        filename,
        signal: controller.signal,
      })
      if (
        !mountedRef.current ||
        !isOpenRef.current ||
        controller.signal.aborted ||
        activeScopeKeyRef.current !== startScopeKey
      ) {
        return
      }
      toast.success(`已开始下载 ${filename}`)
    } catch (err) {
      if (
        !mountedRef.current ||
        !isOpenRef.current ||
        controller.signal.aborted ||
        activeScopeKeyRef.current !== startScopeKey ||
        isAbortError(err)
      ) {
        return
      }
      const msg =
        err instanceof Error
          ? (sanitizeSafeErrorText(err.message) ?? '无法下载该私有原图')
          : '无法下载该私有原图'
      toast.error(msg)
    } finally {
      if (downloadAbortRef.current === controller) {
        downloadAbortRef.current = null
      }
      if (mountedRef.current) {
        setDownloadingIndex((prev) =>
          prev === artifact.imageIndex ? null : prev,
        )
      }
    }
  }

  const handleCopyPreviewLink = async (meta: ArtifactDisplayMeta) => {
    const link = buildCopyablePrivateMediaLink(
      meta.safeOriginalUrl,
      meta.fallbackOriginalLogicalPath || null,
    )
    if (!link) {
      toast.error('该图片缺少合法的同源私有链接')
      return
    }
    const ok = await copyTextSafely(link)
    if (!mountedRef.current || !isOpenRef.current) return
    if (ok) {
      setCopiedPreviewLink(true)
      toast.success('已复制同源私有图片链接')
      if (previewCopyTimerRef.current !== null) {
        window.clearTimeout(previewCopyTimerRef.current)
      }
      previewCopyTimerRef.current = window.setTimeout(() => {
        setCopiedPreviewLink(false)
        previewCopyTimerRef.current = null
      }, 1500)
    } else {
      toast.error('复制链接失败')
    }
  }

  const closePreview = () => {
    setPreviewScoped(null)
    setCopiedPreviewLink(false)
  }

  const genMeta = detail
    ? generationStateMeta(detail.item.generationState || detail.item.status)
    : null
  const settleMeta = detail ? settlementStateMeta(detail.settlement.state) : null
  const storageMeta = detail
    ? storageSummaryMeta(detail.item.storageSummary)
    : null
  const recMeta = detail ? recoveryStateMeta(detail.recovery.state) : null

  const canShowGalleryButton = Boolean(
    detail &&
      (detail.artifacts.length > 0 ||
        detail.item.succeededCount > 0 ||
        detail.item.status === 'succeeded' ||
        detail.item.status === 'result_saved'),
  )
  const canShowPendingButton = Boolean(
    detail && detail.item.status === 'pending_verification',
  )

  return (
    <>
      <Dialog
        open={isOpen}
        onOpenChange={(nextOpen) => {
          if (!nextOpen) {
            if (activePreview) {
              closePreview()
              return
            }
            abortActiveFetch()
            abortActiveDownload()
            onOpenChange(false)
          }
        }}
      >
        <DialogContent
          side={isMobile ? 'bottom' : 'right'}
          data-testid="image-task-detail-modal"
          aria-busy={isInitialLoading}
          onOpenAutoFocus={(event) => {
            const active = document.activeElement
            const contentEl = event.currentTarget
            if (
              active instanceof HTMLElement &&
              active !== document.body &&
              !(contentEl instanceof HTMLElement && contentEl.contains(active))
            ) {
              outerReturnFocusRef.current = active
            }
          }}
          onCloseAutoFocus={(event) => {
            event.preventDefault()
            restoreOuterFocusOnce()
          }}
          onEscapeKeyDown={(event) => {
            if (activePreview) {
              event.preventDefault()
            }
          }}
          onPointerDownOutside={(event) => {
            if (activePreview) {
              event.preventDefault()
            }
          }}
          onInteractOutside={(event) => {
            if (activePreview) {
              event.preventDefault()
            }
          }}
          className={cn(
            'z-[60] flex flex-col p-0',
            isMobile
              ? 'max-h-[90dvh]'
              : 'w-[min(780px,calc(100vw-24px))] max-w-none',
          )}
        >
          {/* 顶栏 */}
          <header className="flex shrink-0 items-start justify-between gap-3 border-b border-[var(--border)] px-5 py-3.5 pr-12">
            <div className="min-w-0 space-y-1">
              <div className="flex flex-wrap items-center gap-2">
                <DialogTitle>图片任务详情</DialogTitle>
                <DrawerPagerNav pager={pager} />
              </div>
              <DialogDescription className="flex flex-wrap items-center gap-1 text-[12px]">
                <span className="font-mono-tech break-all text-[var(--foreground)]">
                  {trimmedTaskId}
                </span>
                {detail && (
                  <CopyIconButton
                    value={detail.item.taskId}
                    label="复制任务 ID"
                    copiedText="已复制任务 ID"
                  />
                )}
              </DialogDescription>
            </div>

            <div className="flex shrink-0 items-center gap-1.5">
              {canShowGalleryButton && detail && (
                <Button
                  variant="outline"
                  size="sm"
                  onClick={() => {
                    onOpenChange(false)
                    onOpenInGallery(detail.item.taskId)
                  }}
                >
                  <FolderSearch
                    className="size-3.5"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                  <span>在图库查看此任务</span>
                </Button>
              )}
              {canShowPendingButton && detail && (
                <Button
                  variant="primary"
                  size="sm"
                  onClick={() => {
                    onOpenChange(false)
                    onOpenInPendingVerification(detail.item.taskId)
                  }}
                >
                  <ExternalLink
                    className="size-3.5"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                  <span>前往待核验处理</span>
                </Button>
              )}
              <RefreshIconButton
                compact
                fetching={manualRefreshing}
                label="刷新图片任务详情"
                onRefresh={handleManualRefresh}
              />
            </div>
          </header>

          {/* 主内容滚动区 */}
          <div className="console-scroll min-h-0 flex-1 overflow-y-auto px-5 py-4">
            {isInitialLoading ? (
              showSkeleton ? (
                <div
                  data-testid="image-task-detail-skeleton"
                  className="space-y-3"
                >
                  <div className="console-skeleton h-24 rounded-xl" />
                  <div className="console-skeleton h-28 rounded-xl" />
                  <div className="console-skeleton h-36 rounded-xl" />
                </div>
              ) : (
                <div className="flex min-h-[140px] items-center justify-center text-[12.5px] text-[var(--muted-foreground)]">
                  正在读取图片任务详情…
                </div>
              )
            ) : effectiveState.status === 'error' ? (
              <div
                role="alert"
                data-error-category={effectiveState.category}
                className="rounded-xl border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/70 p-4"
              >
                <div className="flex flex-col gap-3 sm:flex-row sm:items-start sm:justify-between">
                  <div className="flex items-start gap-2.5">
                    {effectiveState.category === 'mismatch' ? (
                      <ShieldAlert
                        className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
                        aria-hidden="true"
                      />
                    ) : (
                      <AlertTriangle
                        className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
                        aria-hidden="true"
                      />
                    )}
                    <div className="space-y-1">
                      <p className="text-[13.5px] font-semibold text-[var(--foreground)]">
                        {effectiveState.title}
                      </p>
                      <p className="text-[12.5px] leading-relaxed text-[var(--muted-foreground)]">
                        {effectiveState.message}
                      </p>
                    </div>
                  </div>
                  {effectiveState.category !== 'not_found' &&
                    effectiveState.category !== 'validation' &&
                    effectiveState.category !== 'mismatch' && (
                      <Button
                        variant="outline"
                        size="sm"
                        onClick={() => void handleManualRefresh()}
                      >
                        重新加载
                      </Button>
                    )}
                </div>
              </div>
            ) : (
              detail && (
                <div className="divide-y divide-[var(--border)]">
                  {/* 1. 三维独立状态总览（平铺去套卡） */}
                  <section
                    aria-label="任务状态总览"
                    className="space-y-3 py-4 first:pt-0 last:pb-0"
                  >
                    <div className="flex flex-wrap items-center gap-1.5">
                      <Badge variant="primary">
                        {formatTaskChannelLabel(detail.item.channelId)}
                      </Badge>
                      {detail.item.lineId && (
                        <Badge variant="neutral">{detail.item.lineId}</Badge>
                      )}
                      <Badge variant="info">
                        {formatTaskOperationLabel(detail.item.operation)}
                      </Badge>
                      <Badge variant="neutral">{detail.item.model || '—'}</Badge>
                      <Badge variant="neutral">
                        {formatTaskCallerKindLabel(detail.item.callerKind)}
                        {detail.item.callerLabel
                          ? ` · ${detail.item.callerLabel}`
                          : ''}
                      </Badge>
                    </div>

                    <div className="grid grid-cols-1 gap-3 sm:grid-cols-3 sm:gap-4 sm:divide-x sm:divide-[var(--border)]">
                      <div className="space-y-1">
                        <div className="text-[11px] text-[var(--muted-foreground)]">
                          生成状态
                        </div>
                        <div>
                          {genMeta && (
                            <Badge variant={genMeta.variant}>
                              {genMeta.label}
                            </Badge>
                          )}
                        </div>
                      </div>
                      <div className="space-y-1 sm:pl-4">
                        <div className="text-[11px] text-[var(--muted-foreground)]">
                          计量结算状态
                        </div>
                        <div>
                          {settleMeta && (
                            <Badge variant={settleMeta.variant}>
                              {settleMeta.label}
                            </Badge>
                          )}
                        </div>
                      </div>
                      <div className="space-y-1 sm:pl-4">
                        <div className="text-[11px] text-[var(--muted-foreground)]">
                          存储副本摘要
                        </div>
                        <div>
                          {storageMeta && (
                            <Badge variant={storageMeta.variant}>
                              {storageMeta.label}
                            </Badge>
                          )}
                        </div>
                      </div>
                    </div>

                    <div className="flex flex-wrap items-center justify-between gap-2 pt-0.5 text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                      <span>
                        张数：成功{' '}
                        <strong className="text-[var(--foreground)]">
                          {detail.item.succeededCount}
                        </strong>{' '}
                        / 请求{' '}
                        <strong className="text-[var(--foreground)]">
                          {detail.item.requestedCount}
                        </strong>{' '}
                        · 耗时：
                        <strong className="text-[var(--foreground)]">
                          {formatTaskElapsed(detail.item.elapsedMs)}
                        </strong>
                      </span>
                      <span>
                        快照时间：{formatTaskTimestampUtc8(detail.asOf)}
                      </span>
                    </div>
                  </section>

                  {/* 2. 基础信息 */}
                  <section
                    aria-label="基础信息"
                    className="space-y-2.5 py-4 first:pt-0 last:pb-0"
                  >
                    <h3 className="text-[13px] font-semibold text-[var(--foreground)]">
                      基础信息
                    </h3>
                    <dl className="grid grid-cols-1 gap-x-4 gap-y-2 text-[12px] sm:grid-cols-2">
                      <div className="flex justify-between gap-2 border-b border-[var(--border)]/60 pb-1.5">
                        <dt className="text-[var(--muted-foreground)]">
                          账号别名
                        </dt>
                        <dd className="font-mono-tech text-right text-[var(--foreground)]">
                          {detail.item.accountAlias || '—'}
                        </dd>
                      </div>
                      <div className="flex justify-between gap-2 border-b border-[var(--border)]/60 pb-1.5">
                        <dt className="text-[var(--muted-foreground)]">
                          渠道 / 线路
                        </dt>
                        <dd className="text-right text-[var(--foreground)]">
                          {[
                            formatTaskChannelLabel(detail.item.channelId),
                            detail.item.lineId,
                          ]
                            .filter(Boolean)
                            .join(' / ')}
                        </dd>
                      </div>
                      <div className="flex justify-between gap-2 border-b border-[var(--border)]/60 pb-1.5">
                        <dt className="text-[var(--muted-foreground)]">
                          创建时间（UTC+8）
                        </dt>
                        <dd className="font-mono-tech num-tabular text-right text-[var(--foreground)]">
                          {formatTaskTimestampUtc8(detail.item.createdAt)}
                        </dd>
                      </div>
                      <div className="flex justify-between gap-2 border-b border-[var(--border)]/60 pb-1.5">
                        <dt className="text-[var(--muted-foreground)]">
                          更新时间（UTC+8）
                        </dt>
                        <dd className="font-mono-tech num-tabular text-right text-[var(--foreground)]">
                          {formatTaskTimestampUtc8(detail.item.updatedAt)}
                        </dd>
                      </div>
                      {detail.item.errorCode && (
                        <div className="flex justify-between gap-2 border-b border-[var(--border)]/60 pb-1.5">
                          <dt className="text-[var(--muted-foreground)]">
                            错误码
                          </dt>
                          <dd className="font-mono-tech text-right text-[var(--status-abnormal)]">
                            {detail.item.errorCode}
                          </dd>
                        </div>
                      )}
                      {detail.item.errorHttpStatus !== null && (
                        <div className="flex justify-between gap-2 border-b border-[var(--border)]/60 pb-1.5">
                          <dt className="text-[var(--muted-foreground)]">
                            HTTP 状态码
                          </dt>
                          <dd className="font-mono-tech num-tabular text-right text-[var(--foreground)]">
                            {detail.item.errorHttpStatus}
                          </dd>
                        </div>
                      )}
                    </dl>
                  </section>

                  {/* 3. 计量结算状态（独立于生成状态与存储状态） */}
                  <section
                    aria-label="计量结算状态"
                    className="space-y-2.5 py-4 first:pt-0 last:pb-0"
                  >
                    <div className="flex items-center justify-between gap-2">
                      <h3 className="text-[13px] font-semibold text-[var(--foreground)]">
                        计量结算状态
                      </h3>
                      {settleMeta && (
                        <Badge variant={settleMeta.variant}>
                          {settleMeta.label}
                        </Badge>
                      )}
                    </div>
                    <p className="text-[12.5px] leading-relaxed text-[var(--foreground)]">
                      {settlementNarrative(detail)}
                    </p>
                    <p className="text-[11.5px] text-[var(--muted-foreground)]">
                      计量结算独立于生成终态与文件存储副本状态：文件过期或远端补传失败不会撤销已结算用量。
                    </p>
                    <div className="flex flex-wrap gap-1.5">
                      <Badge
                        variant={
                          detail.settlement.taskUsageRecorded
                            ? 'info'
                            : 'neutral'
                        }
                      >
                        任务计量标记：
                        {detail.settlement.taskUsageRecorded ? '已记录' : '未记录'}
                      </Badge>
                      <Badge
                        variant={
                          detail.settlement.dedupUsageSettled
                            ? 'info'
                            : 'neutral'
                        }
                      >
                        防重结算事实：
                        {detail.settlement.dedupUsageSettled ? '已结算' : '未结算'}
                      </Badge>
                      <Badge
                        variant={
                          detail.settlement.usageEntryPresent
                            ? 'info'
                            : 'neutral'
                        }
                      >
                        独立明细：
                        {detail.settlement.usageEntryPresent
                          ? '保留中'
                          : '未见独立行'}
                      </Badge>
                      {detail.settlement.usageEntryAggregatedOrPruned && (
                        <Badge variant="limited">
                          明细已归并或清理（不影响已结算事实）
                        </Badge>
                      )}
                      <Badge variant="neutral">
                        已结算张数：{detail.settlement.settledCount}
                      </Badge>
                    </div>
                  </section>

                  {/* 4. 恢复尝试记录 */}
                  <section
                    aria-label="恢复尝试记录"
                    className="space-y-2.5 py-4 first:pt-0 last:pb-0"
                  >
                    <div className="flex items-center justify-between gap-2">
                      <h3 className="text-[13px] font-semibold text-[var(--foreground)]">
                        恢复尝试记录
                      </h3>
                      {recMeta && (
                        <Badge variant={recMeta.variant}>{recMeta.label}</Badge>
                      )}
                    </div>
                    <dl className="grid grid-cols-1 gap-x-4 gap-y-2 text-[12px] sm:grid-cols-2">
                      <div className="flex justify-between gap-2 border-b border-[var(--border)]/60 pb-1.5">
                        <dt className="text-[var(--muted-foreground)]">
                          自动回查能力
                        </dt>
                        <dd className="text-right text-[var(--foreground)]">
                          {detail.recovery.canAutoRecover
                            ? '支持（原任务只读回查）'
                            : '不支持 / 已停止'}
                        </dd>
                      </div>
                      <div className="flex justify-between gap-2 border-b border-[var(--border)]/60 pb-1.5">
                        <dt className="text-[var(--muted-foreground)]">
                          上游回查轮次
                        </dt>
                        <dd className="font-mono-tech num-tabular text-right text-[var(--foreground)]">
                          {detail.recovery.maxExternalAttempts > 0
                            ? `${detail.recovery.externalAttempts} / ${detail.recovery.maxExternalAttempts} 轮`
                            : `${detail.recovery.externalAttempts} 轮（无外部回查上限）`}
                        </dd>
                      </div>
                      <div className="flex justify-between gap-2 border-b border-[var(--border)]/60 pb-1.5">
                        <dt className="text-[var(--muted-foreground)]">
                          本地复核次数
                        </dt>
                        <dd className="font-mono-tech num-tabular text-right text-[var(--foreground)]">
                          {detail.recovery.localAttempts} 次
                        </dd>
                      </div>
                      {detail.recovery.source && (
                        <div className="flex justify-between gap-2 border-b border-[var(--border)]/60 pb-1.5">
                          <dt className="text-[var(--muted-foreground)]">
                            恢复来源
                          </dt>
                          <dd className="font-mono-tech text-right text-[var(--foreground)]">
                            {detail.recovery.source}
                          </dd>
                        </div>
                      )}
                      {detail.recovery.nextAttemptAt > 0 && (
                        <div className="flex justify-between gap-2 border-b border-[var(--border)]/60 pb-1.5">
                          <dt className="text-[var(--muted-foreground)]">
                            下次处理时间
                          </dt>
                          <dd className="font-mono-tech num-tabular text-right text-[var(--foreground)]">
                            {formatTaskTimestampUtc8(
                              detail.recovery.nextAttemptAt,
                            )}
                          </dd>
                        </div>
                      )}
                      {detail.recovery.deadlineAt > 0 && (
                        <div className="flex justify-between gap-2 border-b border-[var(--border)]/60 pb-1.5">
                          <dt className="text-[var(--muted-foreground)]">
                            回查截止时间
                          </dt>
                          <dd className="font-mono-tech num-tabular text-right text-[var(--foreground)]">
                            {formatTaskTimestampUtc8(
                              detail.recovery.deadlineAt,
                            )}
                          </dd>
                        </div>
                      )}
                    </dl>
                    {detail.recovery.reasonCode && (
                      <div className="border-l-2 border-[var(--border-strong)] pl-3 text-[12px] leading-relaxed text-[var(--foreground)]">
                        <span className="font-medium text-[var(--muted-foreground)]">
                          原因说明：
                        </span>
                        <span>
                          {formatRecoveryReason(detail.recovery.reasonCode)}
                        </span>
                      </div>
                    )}
                  </section>

                  {/* 5. 逐图产物与副本状态 */}
                  <section
                    aria-label="产物图片与存储副本"
                    className="space-y-2.5 py-4 first:pt-0 last:pb-0"
                  >
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <h3 className="text-[13px] font-semibold text-[var(--foreground)]">
                        产物图片与存储副本（{detail.artifacts.length} 张）
                      </h3>
                      <span className="text-[11.5px] text-[var(--muted-foreground)]">
                        文件过期不抹掉生成成功，补传失败不改生成状态
                      </span>
                    </div>

                    {detail.artifacts.length === 0 ? (
                      <p className="py-5 text-center text-[12.5px] text-[var(--muted-foreground)]">
                        暂无可展示的图片产物（任务尚未落盘图片、已失败或图库记录不存在）。
                      </p>
                    ) : (
                      <div className="divide-y divide-[var(--border)]">
                        {detail.artifacts.map((artifact) => {
                          const meta = resolveArtifactDisplayMeta(artifact)
                          const sizeLabel = formatFileSize(artifact.size)
                          const isDownloading =
                            downloadingIndex === artifact.imageIndex

                          return (
                            <article
                              key={`artifact-${artifact.imageIndex}-${artifact.rel || 'norel'}`}
                              data-artifact-index={artifact.imageIndex}
                              className="flex flex-col gap-3 py-3 first:pt-1 last:pb-0 sm:flex-row sm:items-start sm:justify-between"
                            >
                              <div className="min-w-0 flex-1 space-y-2">
                                <div className="flex flex-wrap items-center gap-1.5">
                                  <span className="text-[12.5px] font-semibold text-[var(--foreground)] num-tabular">
                                    <span aria-hidden="true">
                                      图 #{artifact.imageIndex + 1}
                                    </span>
                                    <span className="sr-only">
                                      图 #{artifact.imageIndex + 1}（index:{' '}
                                      {artifact.imageIndex}）
                                    </span>
                                  </span>
                                  <Badge
                                    variant={meta.variant}
                                    title={meta.hint}
                                  >
                                    {meta.label}
                                  </Badge>
                                  {!artifact.readable && (
                                    <Badge variant="abnormal">不可读</Badge>
                                  )}
                                  {artifact.width && artifact.height && (
                                    <span className="text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                                      {artifact.width}×{artifact.height}
                                    </span>
                                  )}
                                  {sizeLabel && (
                                    <span className="text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                                      {sizeLabel}
                                    </span>
                                  )}
                                  {artifact.webdavNodeId && (
                                    <span className="text-[11.5px] text-[var(--muted-foreground)]">
                                      节点 {artifact.webdavNodeId}
                                    </span>
                                  )}
                                </div>

                                <div className="flex flex-wrap items-center gap-1.5 text-[11.5px]">
                                  <span
                                    className={cn(
                                      'rounded px-1.5 py-0.5 font-medium',
                                      artifact.localAvailable
                                        ? 'bg-[var(--status-normal-bg)] text-[var(--status-normal)]'
                                        : artifact.localExpired
                                          ? 'bg-[var(--status-limited-bg)] text-[var(--status-limited)]'
                                          : 'bg-[var(--elevated)] text-[var(--muted-foreground)]',
                                    )}
                                  >
                                    本地：
                                    {artifact.localAvailable
                                      ? '可用'
                                      : artifact.localExpired
                                        ? '已过期'
                                        : '无'}
                                  </span>
                                  <span
                                    className={cn(
                                      'rounded px-1.5 py-0.5 font-medium',
                                      artifact.stagingAvailable
                                        ? 'bg-[var(--status-limited-bg)] text-[var(--status-limited)]'
                                        : 'bg-[var(--elevated)] text-[var(--muted-foreground)]',
                                    )}
                                  >
                                    暂存：
                                    {artifact.stagingAvailable ? '可读' : '无'}
                                  </span>
                                  <span
                                    className={cn(
                                      'rounded px-1.5 py-0.5 font-medium',
                                      artifact.webdavNodeDisabled
                                        ? 'bg-[var(--status-limited-bg)] text-[var(--status-limited)]'
                                        : artifact.webdavAvailable
                                          ? 'bg-[var(--status-info-bg)] text-[var(--status-info)]'
                                          : artifact.remoteExpired
                                            ? 'bg-[var(--status-limited-bg)] text-[var(--status-limited)]'
                                            : 'bg-[var(--elevated)] text-[var(--muted-foreground)]',
                                    )}
                                  >
                                    远端 WebDAV：
                                    {artifact.webdavNodeDisabled
                                      ? '节点已停用'
                                      : artifact.webdavAvailable
                                        ? '可用'
                                        : artifact.remoteExpired
                                          ? '已过期'
                                          : '无'}
                                  </span>
                                </div>

                                <p className="text-[11.5px] leading-relaxed text-[var(--muted-foreground)]">
                                  {meta.hint}
                                </p>

                                {meta.replica.sanitizedError && (
                                  <CollapsibleErrorBar
                                    title="同步失败原因"
                                    summary={meta.replica.sanitizedError}
                                    detail={meta.replica.sanitizedError}
                                    copyValue={meta.replica.sanitizedError}
                                    copyLabel="复制同步错误信息"
                                    copiedText="已复制同步错误信息"
                                    resetKey={`${detail.item.taskId}-${artifact.imageIndex}`}
                                  />
                                )}
                              </div>

                              <div className="flex shrink-0 flex-wrap items-center gap-1.5">
                                <Button
                                  variant="outline"
                                  size="sm"
                                  disabled={!meta.canPreviewOrDownload}
                                  title={
                                    meta.canPreviewOrDownload
                                      ? '按需读取并预览同源私有原图'
                                      : meta.hint
                                  }
                                  onClick={(event) => {
                                    previewReturnFocusRef.current =
                                      event.currentTarget
                                    setPreviewScoped({
                                      scopeKey,
                                      artifact,
                                      meta,
                                    })
                                  }}
                                >
                                  <Eye
                                    className="size-3.5"
                                    aria-hidden="true"
                                  />
                                  <span>预览原图</span>
                                </Button>
                                <Button
                                  variant="outline"
                                  size="sm"
                                  disabled={
                                    !meta.canPreviewOrDownload || isDownloading
                                  }
                                  onClick={() =>
                                    void handleDownloadArtifact(artifact, meta)
                                  }
                                >
                                  {isDownloading ? (
                                    <Loader2
                                      className="size-3.5 animate-spin"
                                      aria-hidden="true"
                                    />
                                  ) : (
                                    <Download
                                      className="size-3.5"
                                      aria-hidden="true"
                                    />
                                  )}
                                  <span>
                                    {isDownloading ? '下载中…' : '下载原图'}
                                  </span>
                                </Button>
                                <Button
                                  variant="ghost"
                                  size="sm"
                                  onClick={() => {
                                    onOpenChange(false)
                                    onOpenInGallery(
                                      detail.item.taskId,
                                      artifact.imageIndex,
                                    )
                                  }}
                                >
                                  <FolderSearch
                                    className="size-3.5"
                                    aria-hidden="true"
                                  />
                                  <span>在图库定位此图</span>
                                </Button>
                              </div>
                            </article>
                          )
                        })}
                      </div>
                    )}
                  </section>

                  {/* 6. 关联调用日志（改用 divide-y 紧凑行，去逐条圆角卡边框） */}
                  <section
                    aria-label="已核验关联日志"
                    className="space-y-2.5 py-4 first:pt-0 last:pb-0"
                  >
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <h3 className="text-[13px] font-semibold text-[var(--foreground)]">
                        已核验关联日志（{detail.relatedLogs.items.length} 条）
                      </h3>
                      {detail.relatedLogs.truncated && (
                        <Badge variant="limited">
                          已截断 · 仅展示最近部分已核验记录
                        </Badge>
                      )}
                    </div>

                    {detail.relatedLogs.truncated && (
                      <div
                        role="note"
                        className="flex items-start gap-2 rounded-lg border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/50 px-3 py-2 text-[12px] text-[var(--foreground)]"
                      >
                        <Info
                          className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
                          aria-hidden="true"
                        />
                        <span>
                          该任务的候选关联日志超出单次展示上限，已发生截断，下方仅列出最近部分通过结构化任务号与归属核验的日志。
                        </span>
                      </div>
                    )}

                    {detail.relatedLogs.items.length === 0 ? (
                      <p className="py-4 text-center text-[12px] text-[var(--muted-foreground)]">
                        暂无已核验关联日志。普通日志可能延迟、已被清理或缺少任务号，不影响图片任务、图库与计量事实。
                      </p>
                    ) : (
                      <div className="divide-y divide-[var(--border)]">
                        {detail.relatedLogs.items.map((logItem) => (
                          <div
                            key={logItem.id}
                            className="py-2.5 text-[12px] first:pt-1 last:pb-0"
                          >
                            <div className="flex flex-wrap items-center justify-between gap-2">
                              <div className="flex flex-wrap items-center gap-1.5">
                                <span className="font-mono-tech text-[11.5px] text-[var(--muted-foreground)]">
                                  {formatTaskTimestampUtc8(logItem.time)}
                                </span>
                                <Badge
                                  variant={relatedLogBadgeVariant(
                                    logItem.statusBucket,
                                    logItem.statusCode,
                                  )}
                                >
                                  {logItem.statusCode > 0
                                    ? `HTTP ${logItem.statusCode}`
                                    : logItem.statusBucket || '记录'}
                                </Badge>
                                {logItem.endpoint && (
                                  <Badge variant="neutral">
                                    {logItem.endpoint}
                                  </Badge>
                                )}
                                {logItem.model && (
                                  <Badge variant="neutral">
                                    {logItem.model}
                                  </Badge>
                                )}
                                {logItem.errorCode && (
                                  <Badge variant="limited">
                                    {logItem.errorCode}
                                  </Badge>
                                )}
                              </div>
                              <span className="font-mono-tech text-[11px] text-[var(--subtle-foreground)]">
                                {logItem.id}
                              </span>
                            </div>
                            {logItem.summary && (
                              <p className="mt-1 break-words text-[12px] text-[var(--foreground)]">
                                {logItem.summary}
                              </p>
                            )}
                          </div>
                        ))}
                      </div>
                    )}
                  </section>
                </div>
              )
            )}
          </div>
        </DialogContent>
      </Dialog>

      {/* 内层单图受控原图预览弹窗（逐层 Esc 优先关闭此层并回焦原按钮） */}
      <Dialog
        open={Boolean(activePreview && detail)}
        onOpenChange={(nextOpen) => {
          if (!nextOpen) {
            closePreview()
          }
        }}
      >
        <DialogContent
          side="center"
          overlayClassName="z-[69]"
          data-testid="image-task-artifact-preview-modal"
          onCloseAutoFocus={(event) => {
            event.preventDefault()
            const target = previewReturnFocusRef.current
            previewReturnFocusRef.current = null
            restoreFocusSafely(target)
          }}
          className="z-[70] flex max-h-[90dvh] w-[min(860px,calc(100vw-24px))] max-w-none flex-col gap-3 p-4"
        >
          {activePreview && detail && (
            <>
              <div className="flex flex-wrap items-center justify-between gap-2 pr-8">
                <div className="min-w-0">
                  <DialogTitle className="text-[14.5px]">
                    原图预览 · 图 #{activePreview.artifact.imageIndex + 1}
                  </DialogTitle>
                  <DialogDescription className="truncate font-mono-tech text-[11.5px]">
                    {activePreview.artifact.rel
                      ? activePreview.artifact.rel.split('/').pop() ||
                        activePreview.artifact.rel
                      : detail.item.taskId}
                  </DialogDescription>
                </div>
                <div className="flex items-center gap-1.5">
                  <Button
                    variant="outline"
                    size="sm"
                    onClick={() => void handleCopyPreviewLink(activePreview.meta)}
                  >
                    {copiedPreviewLink ? (
                      <Check
                        className="size-3.5 text-[var(--status-normal)]"
                        aria-hidden="true"
                      />
                    ) : (
                      <Copy className="size-3.5" aria-hidden="true" />
                    )}
                    <span>{copiedPreviewLink ? '已复制' : '复制私有链接'}</span>
                  </Button>
                  <Button
                    variant="primary"
                    size="sm"
                    disabled={
                      downloadingIndex === activePreview.artifact.imageIndex
                    }
                    onClick={() =>
                      void handleDownloadArtifact(
                        activePreview.artifact,
                        activePreview.meta,
                      )
                    }
                  >
                    <Download className="size-3.5" aria-hidden="true" />
                    <span>下载原图</span>
                  </Button>
                </div>
              </div>

              <PrivateMediaImage
                src={activePreview.meta.safeOriginalUrl}
                fallbackLogicalPath={
                  activePreview.meta.fallbackOriginalLogicalPath || null
                }
                kind="original"
                lazy={false}
                alt={`任务 ${detail.item.taskId} 产物图 #${activePreview.artifact.imageIndex + 1}`}
                className="min-h-[260px] flex-1 rounded-xl border border-[var(--border)] bg-[var(--canvas)]"
                imgClassName="max-h-[70dvh]"
              />
            </>
          )}
        </DialogContent>
      </Dialog>
    </>
  )
}
