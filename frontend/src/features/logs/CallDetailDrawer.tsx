import * as React from 'react'
import {
  AlertTriangle,
  Check,
  ChevronDown,
  ChevronRight,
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
  type CallLinkedTaskImage,
  type CallRecordDetail,
  type CallTraceStageSpan,
  type CallTraceSubEvent,
  type ImageTaskDetailResponse,
} from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import {
  buildArtifactDownloadFilename,
  formatFileSize,
  formatTaskCallerKindLabel,
  formatTaskElapsed,
  formatTaskOperationLabel,
  formatTaskTimestampUtc8,
  generationStateMeta,
  settlementStateMeta,
} from '@/features/image-tasks/imageTasksMeta'
import { useAuthSession } from '@/hooks/useAuthSession'
import { useDelayedLoading } from '@/hooks/useDelayedLoading'
import { useDrawerPager } from '@/hooks/useDrawerPager'
import { formatUtc8DateTime } from '@/lib/formatters'
import {
  buildPrivateMediaLogicalPathFromRel,
  composePrivateMediaUrl,
} from '@/lib/mediaPaths'
import { cn } from '@/lib/utils'
import {
  formatCallChannelLineDisplay,
  formatCallDurationMs,
  formatCallFinalStatusMeta,
  formatCallHttpStatusMeta,
  formatCallIdempotencyLabel,
  formatCallOperationLabel,
  formatCallSettlementLabel,
  formatCallSourceLabel,
  formatCallStageLabel,
  formatCallSubStageLabel,
  formatCallTimeUtc8,
  formatSpanStatusMeta,
  hasHttpVsFinalOutcomeDivergence,
  resolveSafeCallsErrorMessage,
} from './callsFormat'
import { copyTextSafely, restoreFocusSafely } from './logsFormat'

export const CALL_J03_RECHECK_MAX_RETRIES = 3
export const CALL_J03_RECHECK_INTERVAL_MS = 500

export type CallDrawerTarget =
  | {
      readonly kind: 'call'
      readonly callId: string
      readonly allowBoundedRecheck?: boolean
    }
  | {
      readonly kind: 'legacy_task'
      readonly taskId: string
      readonly sourceKind?: 'legacy_task' | 'admin_diagnostic'
    }

export interface CallDetailDrawerProps {
  target: CallDrawerTarget | null
  isMobile: boolean
  /** 当前页稳定有序的 callId 列表（仅 kind === 'call' 时启用翻阅） */
  orderedCallIds?: readonly string[]
  onSelectCallId?: (nextCallId: string) => void
  /** 刷新序号：例如从 J12 待核验返回后递增以强制重拉最新最终状态（不改写首次 HTTP） */
  refreshVersion?: number
  triggerElementRef?: React.RefObject<HTMLElement | null>
  onClose: () => void
  onOpenInGallery: (taskId: string, imageIndex?: number) => void
  onOpenInPendingVerification: (taskId: string) => void
}

interface PreviewImageItem {
  readonly scopeKey: string
  /** 1-based 展示序号，仅用于预览标题 */
  readonly displayNumber: number
  /** 仅当服务端返回权威零基 imageIndex 时赋值；未提供时为 undefined，严禁用数组下标猜测 */
  readonly authoritativeImageIndex?: number
  readonly rel: string
  readonly originalUrl: string
  readonly fallbackLogicalPath: string | null
  readonly filename: string
  readonly width?: number | null
  readonly height?: number | null
  readonly sizeBytes?: number | null
  readonly mimeType?: string
  readonly taskId: string
}

type DrawerLoadState =
  | {
      readonly status: 'loading'
      readonly recheckAttempt: number
    }
  | {
      readonly status: 'rechecking'
      readonly recheckAttempt: number
    }
  | {
      readonly status: 'loaded_call'
      readonly detail: CallRecordDetail
    }
  | {
      readonly status: 'loaded_legacy'
      readonly detail: ImageTaskDetailResponse
      readonly sourceKind: 'legacy_task' | 'admin_diagnostic'
    }
  | {
      readonly status: 'error'
      readonly isNotFound: boolean
      readonly recheckExhausted: boolean
      readonly title: string
      readonly message: string
    }

function isCallNotFoundError(err: unknown): boolean {
  if (err instanceof ConsoleServiceError) {
    return (
      err.status === 404 ||
      err.code === 'call_not_found' ||
      err.code === 'not_found'
    )
  }
  return false
}

function waitAbortableMs(ms: number, signal: AbortSignal): Promise<void> {
  if (signal.aborted) {
    return Promise.reject(new DOMException('Aborted', 'AbortError'))
  }
  return new Promise((resolve, reject) => {
    const onAbort = () => {
      window.clearTimeout(timer)
      reject(new DOMException('Aborted', 'AbortError'))
    }
    const timer = window.setTimeout(() => {
      signal.removeEventListener('abort', onAbort)
      resolve()
    }, ms)
    signal.addEventListener('abort', onAbort, { once: true })
  })
}

function formatOffsetRange(
  startOffsetMs: number | null,
  endOffsetMs: number | null,
): string {
  if (startOffsetMs === null && endOffsetMs === null) return '偏移未知'
  const startText =
    startOffsetMs !== null ? `+${formatCallDurationMs(startOffsetMs)}` : '?'
  const endText =
    endOffsetMs !== null ? `+${formatCallDurationMs(endOffsetMs)}` : '进行中'
  return `${startText} → ${endText}`
}

function computeBarGeometry(
  span: CallTraceStageSpan,
  timelineTotalMs: number,
): { leftPct: number; widthPct: number } | null {
  if (timelineTotalMs <= 0) return null
  if (span.startOffsetMs === null && span.durationMs === null) return null
  const start = Math.max(0, span.startOffsetMs ?? 0)
  const duration =
    span.durationMs !== null
      ? Math.max(0, span.durationMs)
      : span.endOffsetMs !== null
        ? Math.max(0, span.endOffsetMs - start)
        : 0
  const leftPct = Math.min(98, Math.max(0, (start / timelineTotalMs) * 100))
  const rawWidth = (duration / timelineTotalMs) * 100
  const widthPct = Math.min(100 - leftPct, Math.max(2, rawWidth))
  return { leftPct, widthPct }
}

function buildCallImageDownloadFilename(
  taskId: string,
  index: number,
  mimeType?: string,
  rel?: string,
): string {
  const cleanRel = (rel ?? '').trim()
  if (cleanRel) {
    const tail = cleanRel.split('/').pop()?.trim()
    if (tail) return tail
  }
  const ext =
    mimeType === 'image/jpeg'
      ? 'jpg'
      : mimeType === 'image/webp'
        ? 'webp'
        : 'png'
  return `${taskId || 'task'}-idx${index}.${ext}`
}

function barFillClassForStatus(status: string, inProgress: boolean): string {
  const s = status.trim().toLowerCase()
  if (s === 'failed' || s === 'error') return 'bg-[var(--status-abnormal-bar)]'
  if (s === 'rate_limited') return 'bg-[var(--status-limited-bar)]'
  if (inProgress || s === 'in_progress' || s === 'started') {
    return 'bg-[var(--status-info-bar)]'
  }
  if (s === 'cancelled' || s === 'skipped') {
    return 'bg-[var(--status-disabled-bar)]'
  }
  return 'bg-[var(--status-normal-bar)]'
}

/**
 * C04 统一 4 分区调用详情单抽屉（取代原日志抽屉 + 任务弹窗双层弹层）：
 * 1. 请求概览：错误/待核验首屏置顶，明确分列「首次 HTTP 回包与请求耗时」与「图片最终执行状态与执行耗时」；
 * 2. 链路追踪：主五阶段真实单调偏移与耗时条，未经过步骤不补零，上游子事件渐进展开（不重复求和），截断可见；
 * 3. 请求与响应：按方向分列白名单脱敏头、客户端类别、幂等键存在性标志与安全枚举参数，截断可见；
 * 4. 生成结果：无媒体请求（`/v1/models` 或 `hasImages === false && !task && correlation === 'none'`）完整省略；
 *    冲突拒联显式告警、已关联多图复用 `PrivateMediaImage` 网格 + 内层原图灯箱（逐层 Esc）+ 计量/恢复/共享关联调用 + J11/J12；
 * 5. 兼容「历史执行账本」只读模式（来自 J01/J08 或「历史执行回查」），绝不伪造 HTTP 入口快照。
 */
export function CallDetailDrawer({
  target,
  isMobile,
  orderedCallIds,
  onSelectCallId,
  refreshVersion = 0,
  triggerElementRef,
  onClose,
  onOpenInGallery,
  onOpenInPendingVerification,
}: CallDetailDrawerProps) {
  const { dataSource } = useConsoleServices()
  const session = useAuthSession()

  const isOpen = Boolean(target) && session.authenticated
  const targetKey = !target
    ? ''
    : target.kind === 'call'
      ? `call|${target.callId}|${target.allowBoundedRecheck ? '1' : '0'}`
      : `legacy|${target.taskId}|${target.sourceKind ?? 'legacy_task'}`
  const scopeKey = isOpen ? `${session.sessionEpoch}|${targetKey}` : ''

  const [manualNonce, setManualNonce] = React.useState(0)
  const [entry, setEntry] = React.useState<{
    readonly scopeKey: string
    readonly state: DrawerLoadState
  }>({
    scopeKey: '',
    state: { status: 'loading', recheckAttempt: 0 },
  })
  const [expandedStages, setExpandedStages] = React.useState<{
    readonly scopeKey: string
    readonly map: Readonly<Record<string, boolean>>
  }>({ scopeKey: '', map: {} })
  const [previewScoped, setPreviewScoped] =
    React.useState<PreviewImageItem | null>(null)
  const [downloadingKey, setDownloadingKey] = React.useState<string | null>(
    null,
  )
  const [copiedPreviewLink, setCopiedPreviewLink] = React.useState(false)
  const [manualRefreshing, setManualRefreshing] = React.useState(false)

  const mountedRef = React.useRef(true)
  const requestSeqRef = React.useRef(0)
  const controllerRef = React.useRef<AbortController | null>(null)
  const downloadAbortRef = React.useRef<AbortController | null>(null)
  const previewCopyTimerRef = React.useRef<number | null>(null)
  const capturedFocusRef = React.useRef<HTMLElement | null>(null)
  const previewReturnFocusRef = React.useRef<HTMLElement | null>(null)
  const wasOpenRef = React.useRef(false)
  const handledOuterFocusRef = React.useRef(false)
  const isOpenRef = React.useRef(isOpen)
  const onCloseRef = React.useRef(onClose)

  React.useLayoutEffect(() => {
    isOpenRef.current = isOpen
    onCloseRef.current = onClose
  })

  const activePreview =
    previewScoped && previewScoped.scopeKey === scopeKey ? previewScoped : null
  const hasPreviewOpen = Boolean(activePreview)

  const pager = useDrawerPager({
    open: isOpen && target?.kind === 'call',
    activeId: target?.kind === 'call' ? target.callId : null,
    orderedIds: target?.kind === 'call' ? (orderedCallIds ?? []) : [],
    onSelect: (nextCallId) => onSelectCallId?.(nextCallId),
    shortcutDisabled: hasPreviewOpen || target?.kind !== 'call',
  })

  const restoreOuterFocusOnce = React.useCallback(() => {
    if (handledOuterFocusRef.current) return
    handledOuterFocusRef.current = true
    const primary = triggerElementRef?.current ?? capturedFocusRef.current
    capturedFocusRef.current = null
    restoreFocusSafely(primary, '[data-call-detail-trigger]')
  }, [triggerElementRef])

  React.useEffect(() => {
    mountedRef.current = true
    const handlePageHide = () => {
      controllerRef.current?.abort()
      controllerRef.current = null
      downloadAbortRef.current?.abort()
      downloadAbortRef.current = null
      requestSeqRef.current += 1
      if (mountedRef.current) {
        setPreviewScoped(null)
        setDownloadingKey(null)
        setManualRefreshing(false)
        setEntry({
          scopeKey: '',
          state: { status: 'loading', recheckAttempt: 0 },
        })
        if (isOpenRef.current) {
          onCloseRef.current()
        }
      }
    }
    window.addEventListener('pagehide', handlePageHide)
    return () => {
      mountedRef.current = false
      window.removeEventListener('pagehide', handlePageHide)
      controllerRef.current?.abort()
      controllerRef.current = null
      downloadAbortRef.current?.abort()
      downloadAbortRef.current = null
      if (previewCopyTimerRef.current !== null) {
        window.clearTimeout(previewCopyTimerRef.current)
        previewCopyTimerRef.current = null
      }
    }
  }, [])

  React.useEffect(() => {
    if (isOpen) {
      wasOpenRef.current = true
      handledOuterFocusRef.current = false
      return
    }
    downloadAbortRef.current?.abort()
    downloadAbortRef.current = null
    if (wasOpenRef.current) {
      wasOpenRef.current = false
      restoreOuterFocusOnce()
    }
  }, [isOpen, restoreOuterFocusOnce])

  // 加载调用详情（支持 J03 有界只读 404 重查：最多 3 次 × 500ms）或历史执行账本详情
  React.useEffect(() => {
    if (!isOpen || !target || !scopeKey) {
      controllerRef.current?.abort()
      controllerRef.current = null
      requestSeqRef.current += 1
      return
    }

    controllerRef.current?.abort()
    const controller = new AbortController()
    controllerRef.current = controller
    const seq = requestSeqRef.current + 1
    requestSeqRef.current = seq

    const run = async () => {
      if (target.kind === 'call') {
        if (typeof dataSource.getCallDetail !== 'function') {
          if (mountedRef.current && seq === requestSeqRef.current) {
            setEntry({
              scopeKey,
              state: {
                status: 'error',
                isNotFound: false,
                recheckExhausted: false,
                title: '暂不支持调用详情查询',
                message: '当前数据源未装配 /api/calls/{id} 详情接口。',
              },
            })
            setManualRefreshing(false)
          }
          return
        }

        const maxRetries = target.allowBoundedRecheck
          ? CALL_J03_RECHECK_MAX_RETRIES
          : 0

        for (let attempt = 0; attempt <= maxRetries; attempt += 1) {
          if (controller.signal.aborted || seq !== requestSeqRef.current) {
            return
          }
          try {
            const detail = await dataSource.getCallDetail(
              target.callId,
              controller.signal,
            )
            if (
              !mountedRef.current ||
              controller.signal.aborted ||
              seq !== requestSeqRef.current
            ) {
              return
            }
            if (detail.call.callId !== target.callId) {
              setEntry({
                scopeKey,
                state: {
                  status: 'error',
                  isNotFound: false,
                  recheckExhausted: false,
                  title: '调用标识不匹配，已拒绝展示',
                  message:
                    '服务端返回的调用标识与请求目标不一致，已拒绝展示以防错看其他请求。',
                },
              })
              return
            }
            setEntry({
              scopeKey,
              state: { status: 'loaded_call', detail },
            })
            return
          } catch (err) {
            if (
              !mountedRef.current ||
              controller.signal.aborted ||
              seq !== requestSeqRef.current ||
              isAbortError(err)
            ) {
              return
            }

            if (isCallNotFoundError(err) && attempt < maxRetries) {
              setEntry({
                scopeKey,
                state: { status: 'rechecking', recheckAttempt: attempt + 1 },
              })
              try {
                await waitAbortableMs(
                  CALL_J03_RECHECK_INTERVAL_MS,
                  controller.signal,
                )
              } catch {
                return
              }
              continue
            }

            const notFound = isCallNotFoundError(err)
            setEntry({
              scopeKey,
              state: {
                status: 'error',
                isNotFound: notFound,
                recheckExhausted: notFound && maxRetries > 0,
                title: notFound ? '未找到对应调用记录' : '读取调用详情失败',
                message: notFound
                  ? maxRetries > 0
                    ? `已完成 ${maxRetries} 次只读复查，仍未检索到该调用记录；可能因异步队列降级丢弃或已被清理（未重发任何业务请求）。`
                    : '未找到该调用记录，可能已被手动清理或尚未落盘。'
                  : resolveSafeCallsErrorMessage(
                      err,
                      '读取调用详情失败，请稍后重试。',
                    ),
              },
            })
            return
          }
        }
      } else {
        // 历史执行账本只读模式（来自 J01/J08 或「历史执行回查」）
        if (typeof dataSource.getImageTaskDetail !== 'function') {
          if (mountedRef.current && seq === requestSeqRef.current) {
            setEntry({
              scopeKey,
              state: {
                status: 'error',
                isNotFound: false,
                recheckExhausted: false,
                title: '暂不支持历史执行账本查询',
                message: '当前数据源未装配 /api/image-tasks/{id} 只读查询能力。',
              },
            })
            setManualRefreshing(false)
          }
          return
        }
        try {
          const detail = await dataSource.getImageTaskDetail(
            target.taskId,
            controller.signal,
          )
          if (
            !mountedRef.current ||
            controller.signal.aborted ||
            seq !== requestSeqRef.current
          ) {
            return
          }
          if (detail.item.taskId !== target.taskId) {
            setEntry({
              scopeKey,
              state: {
                status: 'error',
                isNotFound: false,
                recheckExhausted: false,
                title: '历史任务标识不匹配，已拒绝展示',
                message:
                  '服务端返回的历史执行记录任务号与请求目标不一致，已拒绝展示。',
              },
            })
            return
          }
          const resolvedSourceKind: 'legacy_task' | 'admin_diagnostic' =
            target.sourceKind === 'admin_diagnostic' ||
            detail.item.callerKind === 'admin_diagnostic'
              ? 'admin_diagnostic'
              : 'legacy_task'
          setEntry({
            scopeKey,
            state: {
              status: 'loaded_legacy',
              detail,
              sourceKind: resolvedSourceKind,
            },
          })
        } catch (err) {
          if (
            !mountedRef.current ||
            controller.signal.aborted ||
            seq !== requestSeqRef.current ||
            isAbortError(err)
          ) {
            return
          }
          const notFound = isCallNotFoundError(err)
          setEntry({
            scopeKey,
            state: {
              status: 'error',
              isNotFound: notFound,
              recheckExhausted: false,
              title: notFound ? '未找到历史执行记录' : '读取历史执行记录失败',
              message: notFound
                ? '未找到对应 task_id 的历史图片执行记录，请核对任务号是否正确。'
                : resolveSafeCallsErrorMessage(
                    err,
                    '读取历史执行记录失败，请稍后重试。',
                  ),
            },
          })
        }
      }
    }

    void run().finally(() => {
      if (controllerRef.current === controller) {
        controllerRef.current = null
      }
      if (mountedRef.current && seq === requestSeqRef.current) {
        setManualRefreshing(false)
      }
    })

    return () => {
      controller.abort()
      if (controllerRef.current === controller) {
        controllerRef.current = null
      }
      requestSeqRef.current += 1
    }
  }, [isOpen, target, scopeKey, dataSource, manualNonce, refreshVersion])

  const currentState: DrawerLoadState =
    entry.scopeKey === scopeKey
      ? entry.state
      : { status: 'loading', recheckAttempt: 0 }

  const isLoadingInitial = currentState.status === 'loading'
  const showSkeleton = useDelayedLoading(isLoadingInitial, 150)

  const handleManualRefresh = () => {
    if (!isOpen) return
    setManualRefreshing(true)
    setManualNonce((prev) => prev + 1)
  }

  const toggleStageExpanded = (stageKey: string) => {
    setExpandedStages((prev) => {
      const base = prev.scopeKey === scopeKey ? prev.map : {}
      return {
        scopeKey,
        map: {
          ...base,
          [stageKey]: !base[stageKey],
        },
      }
    })
  }

  const isStageExpanded = (stageKey: string): boolean => {
    if (expandedStages.scopeKey !== scopeKey) return false
    return Boolean(expandedStages.map[stageKey])
  }

  const handleDownloadImage = async (img: {
    key: string
    url: string
    rel: string
    filename: string
  }) => {
    if (downloadingKey) return
    const safeUrl = composePrivateMediaUrl(img.url)
    const fallbackLogical = img.rel
      ? buildPrivateMediaLogicalPathFromRel(img.rel, '/images/') || null
      : null
    if (!safeUrl && !fallbackLogical) {
      toast.error('缺少合法同源原图地址，无法下载')
      return
    }
    setDownloadingKey(img.key)
    downloadAbortRef.current?.abort()
    const controller = new AbortController()
    downloadAbortRef.current = controller
    try {
      await downloadPrivateMedia(dataSource, {
        url: safeUrl || fallbackLogical || '',
        fallbackLogicalPath: fallbackLogical,
        filename: img.filename,
        signal: controller.signal,
      })
      if (mountedRef.current && !controller.signal.aborted) {
        toast.success(`已开始下载 ${img.filename}`)
      }
    } catch (err) {
      if (
        !mountedRef.current ||
        controller.signal.aborted ||
        isAbortError(err)
      ) {
        return
      }
      toast.error(
        err instanceof Error
          ? (sanitizeSafeErrorText(err.message) ?? '下载原图失败')
          : '下载原图失败',
      )
    } finally {
      if (downloadAbortRef.current === controller) {
        downloadAbortRef.current = null
      }
      if (mountedRef.current) {
        setDownloadingKey(null)
      }
    }
  }

  const handleCopyPreviewLink = async (preview: PreviewImageItem) => {
    const link = buildCopyablePrivateMediaLink(
      preview.originalUrl,
      preview.fallbackLogicalPath,
    )
    if (!link) {
      toast.error('缺少可验证的同源私有链接')
      return
    }
    const ok = await copyTextSafely(link)
    if (!ok) {
      toast.error('复制私有链接失败')
      return
    }
    setCopiedPreviewLink(true)
    toast.success('同源私有图片链接已复制')
    if (previewCopyTimerRef.current !== null) {
      window.clearTimeout(previewCopyTimerRef.current)
    }
    previewCopyTimerRef.current = window.setTimeout(() => {
      setCopiedPreviewLink(false)
      previewCopyTimerRef.current = null
    }, 1500)
  }

  // 根据当前详情计算分组子事件与是否渲染第 4 分区（生成结果）
  const callDetail =
    currentState.status === 'loaded_call' ? currentState.detail : null
  const legacyDetail =
    currentState.status === 'loaded_legacy' ? currentState.detail : null

  const { subEventsByParent, orphanSubEvents } = React.useMemo(() => {
    const map = new Map<string, CallTraceSubEvent[]>()
    const orphans: CallTraceSubEvent[] = []
    if (!callDetail) {
      return { subEventsByParent: map, orphanSubEvents: orphans }
    }
    const renderedStages = new Set(callDetail.trace.spans.map((s) => s.stage))
    for (const ev of callDetail.trace.subEvents) {
      const parent = ev.parentStage || 'upstream_execute'
      if (renderedStages.has(parent)) {
        const list = map.get(parent)
        if (list) {
          list.push(ev)
        } else {
          map.set(parent, [ev])
        }
      } else {
        orphans.push(ev)
      }
    }
    return { subEventsByParent: map, orphanSubEvents: orphans }
  }, [callDetail])

  const timelineTotalMs = React.useMemo(() => {
    if (!callDetail) return 0
    let maxMs = Math.max(0, callDetail.call.durationMs)
    for (const span of callDetail.trace.spans) {
      if (typeof span.endOffsetMs === 'number' && span.endOffsetMs > maxMs) {
        maxMs = span.endOffsetMs
      }
    }
    return maxMs
  }, [callDetail])

  // 无媒体请求（/v1/models 或 hasImages === false && !task 且无冲突/缺失关联）完整省略第 4 分区
  const shouldRenderResultSection = React.useMemo(() => {
    if (legacyDetail) return true
    if (!callDetail) return false
    if (callDetail.call.operation.trim().toLowerCase() === 'models') {
      return false
    }
    if (
      callDetail.taskCorrelationStatus === 'conflict_rejected' ||
      callDetail.taskCorrelationStatus === 'not_found'
    ) {
      return true
    }
    return Boolean(callDetail.call.hasImages || callDetail.task)
  }, [callDetail, legacyDetail])

  const renderCallOverviewHeaderBadges = () => {
    if (callDetail) {
      const finalMeta = formatCallFinalStatusMeta(callDetail.call.finalStatus)
      const httpMeta = formatCallHttpStatusMeta(callDetail.call.httpStatus)
      return (
        <>
          <Badge variant="neutral">
            {formatCallOperationLabel(callDetail.call.operation)}
          </Badge>
          <Badge variant={httpMeta.variant}>HTTP {httpMeta.label}</Badge>
          <Badge variant={finalMeta.variant}>{finalMeta.label}</Badge>
          {callDetail.call.channelId && (
            <Badge variant="primary">
              {formatCallChannelLineDisplay(
                callDetail.call.channelId,
                callDetail.call.lineId,
              )}
            </Badge>
          )}
        </>
      )
    }
    if (legacyDetail && currentState.status === 'loaded_legacy') {
      const genMeta = generationStateMeta(legacyDetail.item.status)
      return (
        <>
          <Badge variant="limited">
            {currentState.sourceKind === 'admin_diagnostic'
              ? '管理员单图检测'
              : '历史执行账本'}
          </Badge>
          <Badge variant={genMeta.variant}>{genMeta.label}</Badge>
          <Badge variant="primary">
            {formatCallChannelLineDisplay(
              legacyDetail.item.channelId,
              legacyDetail.item.lineId,
            )}
          </Badge>
        </>
      )
    }
    return null
  }

  return (
    <>
      <Dialog
        open={isOpen}
        onOpenChange={(nextOpen) => {
          if (!nextOpen) {
            if (hasPreviewOpen) return
            onClose()
          }
        }}
      >
        <DialogContent
          side={isMobile ? 'bottom' : 'right'}
          data-testid="call-detail-drawer"
          onOpenAutoFocus={(event) => {
            const active = document.activeElement
            const contentEl = event.currentTarget
            if (
              active instanceof HTMLElement &&
              active !== document.body &&
              !(contentEl instanceof HTMLElement && contentEl.contains(active))
            ) {
              capturedFocusRef.current = active
            }
          }}
          onCloseAutoFocus={(event) => {
            event.preventDefault()
            restoreOuterFocusOnce()
          }}
          onEscapeKeyDown={(event) => {
            if (hasPreviewOpen) {
              event.preventDefault()
            }
          }}
          onPointerDownOutside={(event) => {
            if (hasPreviewOpen) {
              event.preventDefault()
            }
          }}
          onInteractOutside={(event) => {
            if (hasPreviewOpen) {
              event.preventDefault()
            }
          }}
          className={cn(
            'z-50 flex flex-col p-0',
            isMobile
              ? 'max-h-[90dvh]'
              : 'w-[min(660px,calc(100vw-24px))] max-w-none',
          )}
        >
          {/* 抽屉顶栏 */}
          <header className="flex shrink-0 flex-col gap-1.5 border-b border-[var(--border)] px-5 py-3.5 pr-12">
            <div className="flex items-center justify-between gap-2">
              <div className="flex min-w-0 flex-wrap items-center gap-1.5">
                <DialogTitle>
                  {target?.kind === 'legacy_task'
                    ? '历史执行详情'
                    : '调用链路详情'}
                </DialogTitle>
                {renderCallOverviewHeaderBadges()}
              </div>
              <div className="flex shrink-0 items-center gap-1.5">
                <RefreshIconButton
                  compact
                  fetching={manualRefreshing}
                  label="刷新当前详情"
                  onRefresh={handleManualRefresh}
                />
                {target?.kind === 'call' && <DrawerPagerNav pager={pager} />}
              </div>
            </div>

            <DialogDescription className="flex min-w-0 flex-wrap items-center gap-1.5 text-[12px] num-tabular">
              {callDetail ? (
                <>
                  <span>{formatCallTimeUtc8(callDetail.call.startedAtMs)}</span>
                  <span>·</span>
                  <span>
                    请求耗时 {formatCallDurationMs(callDetail.call.durationMs)}
                  </span>
                  <span>·</span>
                  <span className="inline-flex min-w-0 max-w-full items-center gap-1 font-mono-tech">
                    <span className="min-w-0 break-all">
                      {callDetail.call.callId}
                    </span>
                    <CopyIconButton
                      value={callDetail.call.callId}
                      label="复制 Call ID"
                      copiedText="已复制 Call ID"
                      className="size-5 shrink-0"
                    />
                  </span>
                </>
              ) : legacyDetail ? (
                <>
                  <span>
                    {formatTaskTimestampUtc8(legacyDetail.item.createdAt)}
                  </span>
                  <span>·</span>
                  <span>
                    执行耗时 {formatTaskElapsed(legacyDetail.item.elapsedMs)}
                  </span>
                  <span>·</span>
                  <span className="inline-flex min-w-0 max-w-full items-center gap-1 font-mono-tech">
                    <span className="min-w-0 break-all">
                      {legacyDetail.item.taskId}
                    </span>
                    <CopyIconButton
                      value={legacyDetail.item.taskId}
                      label="复制任务 ID"
                      copiedText="已复制任务 ID"
                      className="size-5 shrink-0"
                    />
                  </span>
                </>
              ) : target?.kind === 'call' ? (
                <span className="min-w-0 break-all font-mono-tech">
                  {target.callId}
                </span>
              ) : target?.kind === 'legacy_task' ? (
                <span className="min-w-0 break-all font-mono-tech">
                  {target.taskId}
                </span>
              ) : (
                <span>查看请求概览、链路追踪、请求与响应及生成结果</span>
              )}
            </DialogDescription>
          </header>

          {/* 抽屉正文：固定 4 分区（1px 分隔线平铺，严禁卡片套卡片） */}
          <div className="console-scroll min-h-0 flex-1 overflow-y-auto px-5 py-4">
            {currentState.status === 'rechecking' ? (
              <div
                role="status"
                data-testid="call-detail-rechecking"
                className="flex flex-col items-center justify-center gap-2.5 py-12 text-center"
              >
                <Loader2
                  className="size-5 animate-spin text-[var(--primary)]"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
                <p className="text-[13px] font-medium text-[var(--foreground)]">
                  调用记录正在异步落盘，正在只读复查（第{' '}
                  {currentState.recheckAttempt}/{CALL_J03_RECHECK_MAX_RETRIES}{' '}
                  次）…
                </p>
                <p className="text-[12px] text-[var(--muted-foreground)]">
                  仅执行有界只读查询，不会重发任何业务请求。
                </p>
              </div>
            ) : isLoadingInitial ? (
              showSkeleton ? (
                <div
                  className="divide-y divide-[var(--border)]/60 py-2"
                  aria-hidden="true"
                >
                  {Array.from({ length: 8 }).map((_, idx) => (
                    <div
                      key={`call-detail-sk-${idx}`}
                      className="flex items-center justify-between gap-4 py-2.5"
                    >
                      <div className="console-skeleton h-3.5 w-24 rounded" />
                      <div className="console-skeleton h-3.5 w-48 rounded" />
                    </div>
                  ))}
                </div>
              ) : (
                <div
                  className="min-h-[220px]"
                  aria-busy="true"
                  aria-label="正在加载调用详情"
                />
              )
            ) : currentState.status === 'error' ? (
              <div
                role={currentState.isNotFound ? 'status' : 'alert'}
                data-testid="call-detail-error"
                className="space-y-3 border-l-2 border-[var(--status-abnormal-bar)] py-1 pl-3.5"
              >
                <div className="flex items-center gap-2 text-[13.5px] font-semibold text-[var(--foreground)]">
                  <AlertTriangle
                    className="size-4 shrink-0 text-[var(--status-abnormal)]"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                  <span>{currentState.title}</span>
                </div>
                <p className="text-[12.5px] leading-relaxed text-[var(--muted-foreground)]">
                  {currentState.message}
                </p>
                <Button
                  type="button"
                  variant="secondary"
                  size="sm"
                  onClick={handleManualRefresh}
                >
                  重新查询
                </Button>
              </div>
            ) : callDetail ? (
              <div className="divide-y divide-[var(--border)]">
                {/* ==================== 分区 1：请求概览 ==================== */}
                <section
                  data-testid="call-detail-section-overview"
                  className="space-y-3.5 py-4 first:pt-0 last:pb-0"
                >
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <h3 className="text-[13px] font-semibold text-[var(--foreground)]">
                      请求概览
                    </h3>
                    <div className="flex flex-wrap items-center gap-1.5">
                      <Badge variant="neutral">
                        {formatCallSourceLabel(callDetail.meta.source)}
                      </Badge>
                      {(callDetail.meta.snapshotTruncated ||
                        callDetail.call.snapshotTruncated) && (
                        <Badge variant="limited">快照已截断</Badge>
                      )}
                      {(callDetail.meta.stagesTruncated ||
                        callDetail.call.stagesTruncated ||
                        callDetail.trace.stagesTruncated) && (
                        <Badge variant="limited">阶段已截断</Badge>
                      )}
                    </div>
                  </div>

                  {/* 失败 / 待核验 / 限流 / 部分成功首屏置顶诊断条 */}
                  {(callDetail.call.finalStatus === 'failed' ||
                    callDetail.call.finalStatus === 'pending_verification' ||
                    callDetail.call.finalStatus === 'rate_limited' ||
                    callDetail.call.finalStatus === 'partial' ||
                    callDetail.call.errorCode ||
                    callDetail.response.errorMessage) && (
                    <div
                      data-testid="call-detail-pinned-diagnosis"
                      className="space-y-2"
                    >
                      <CollapsibleErrorBar
                        resetKey={callDetail.call.callId}
                        title={
                          callDetail.call.finalStatus === 'pending_verification'
                            ? '当前请求处于待核验状态'
                            : callDetail.call.finalStatus === 'rate_limited'
                              ? '触发限流'
                              : callDetail.call.finalStatus === 'partial'
                                ? '部分成功（含失败子项）'
                                : '异常诊断摘要'
                        }
                        category={
                          [
                            callDetail.call.errorCode ||
                              callDetail.response.errorCode,
                            callDetail.call.errorStage
                              ? `阶段：${formatCallStageLabel(callDetail.call.errorStage)}`
                              : '',
                          ]
                            .filter(Boolean)
                            .join(' · ') || undefined
                        }
                        summary={
                          callDetail.response.errorMessage ||
                          callDetail.call.summary ||
                          '请求未完全成功'
                        }
                        detail={
                          [
                            callDetail.call.errorCode
                              ? `原因码：${callDetail.call.errorCode}`
                              : '',
                            callDetail.call.errorStage
                              ? `失败阶段：${formatCallStageLabel(callDetail.call.errorStage)} (${callDetail.call.errorStage})`
                              : '',
                            callDetail.response.errorType
                              ? `错误类别：${callDetail.response.errorType}`
                              : '',
                            callDetail.response.errorMessage ||
                              callDetail.call.summary,
                          ]
                            .filter(Boolean)
                            .join('\n') || undefined
                        }
                        copyValue={
                          [
                            callDetail.call.errorCode
                              ? `error_code=${callDetail.call.errorCode}`
                              : '',
                            callDetail.call.errorStage
                              ? `error_stage=${callDetail.call.errorStage}`
                              : '',
                            callDetail.response.errorMessage ||
                              callDetail.call.summary,
                          ]
                            .filter(Boolean)
                            .join('\n')
                        }
                        copyLabel="复制安全诊断摘要"
                        copiedText="已复制安全诊断摘要"
                      />

                      {(callDetail.call.finalStatus === 'pending_verification' ||
                        callDetail.task?.pendingVerification) &&
                        callDetail.taskCorrelationStatus !==
                          'conflict_rejected' &&
                        (callDetail.task?.taskId || callDetail.call.taskId) && (
                          <div className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/50 px-3 py-2 text-[12px]">
                            <span className="text-[var(--foreground)]">
                              该请求关联的生图任务结果未决，需前往单图检测「待核验」页签人工裁决。
                            </span>
                            <Button
                              type="button"
                              size="sm"
                              variant="primary"
                              onClick={() =>
                                onOpenInPendingVerification(
                                  callDetail.task?.taskId ||
                                    callDetail.call.taskId,
                                )
                              }
                            >
                              <ExternalLink
                                className="size-3.5"
                                strokeWidth={1.75}
                                aria-hidden="true"
                              />
                              <span>前往待核验裁决</span>
                            </Button>
                          </div>
                        )}
                    </div>
                  )}

                  {/* 明确分列：首次 HTTP 回包与请求耗时 vs 图片最终执行状态与执行耗时 */}
                  <div
                    data-testid="call-detail-outcome-split"
                    className="grid grid-cols-1 gap-3 border-y border-[var(--border)]/70 py-3 sm:grid-cols-2"
                  >
                    <div className="space-y-1">
                      <div className="text-[11.5px] font-medium text-[var(--muted-foreground)]">
                        首次 HTTP 回包与请求耗时
                      </div>
                      <div className="flex flex-wrap items-center gap-2">
                        <Badge
                          variant={
                            formatCallHttpStatusMeta(callDetail.call.httpStatus)
                              .variant
                          }
                        >
                          HTTP{' '}
                          {
                            formatCallHttpStatusMeta(callDetail.call.httpStatus)
                              .label
                          }
                        </Badge>
                        <span className="font-mono-tech text-[13px] font-medium text-[var(--foreground)] num-tabular">
                          {formatCallDurationMs(callDetail.call.durationMs)}
                        </span>
                      </div>
                      <p className="text-[11.5px] text-[var(--muted-foreground)]">
                        原始 HTTP 响应事实（异步恢复后绝不改写）
                      </p>
                    </div>

                    <div className="space-y-1 sm:border-l sm:border-[var(--border)]/70 sm:pl-3">
                      <div className="text-[11.5px] font-medium text-[var(--muted-foreground)]">
                        图片最终执行状态与执行耗时
                      </div>
                      <div className="flex flex-wrap items-center gap-2">
                        <Badge
                          variant={
                            formatCallFinalStatusMeta(
                              callDetail.call.finalStatus,
                            ).variant
                          }
                        >
                          {
                            formatCallFinalStatusMeta(
                              callDetail.call.finalStatus,
                            ).label
                          }
                        </Badge>
                        <span className="font-mono-tech text-[13px] font-medium text-[var(--foreground)] num-tabular">
                          {callDetail.task
                            ? formatCallDurationMs(
                                callDetail.task.executionDurationMs,
                              )
                            : callDetail.call.operation === 'models'
                              ? '无异步执行'
                              : '—'}
                        </span>
                      </div>
                      {hasHttpVsFinalOutcomeDivergence(callDetail.call) ? (
                        <p className="text-[11.5px] text-[var(--status-info)]">
                          事后异步恢复或状态流转已更新最终结果，与首次 HTTP 回包独立记录。
                        </p>
                      ) : callDetail.call.requestedCount > 0 ? (
                        <p className="text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                          请求 {callDetail.call.requestedCount} 张 · 成功{' '}
                          {callDetail.call.succeededCount} 张
                        </p>
                      ) : (
                        <p className="text-[11.5px] text-[var(--muted-foreground)]">
                          以最终状态分桶计入调用统计
                        </p>
                      )}
                    </div>
                  </div>

                  {/* 核心上下文元数据 */}
                  <dl className="grid grid-cols-1 gap-x-4 gap-y-2 text-[12px] sm:grid-cols-2">
                    <div className="flex items-center justify-between gap-2 border-b border-[var(--border)]/60 pb-1.5 sm:col-span-2">
                      <dt className="shrink-0 text-[var(--muted-foreground)]">
                        Call ID（内部唯一）
                      </dt>
                      <dd className="flex min-w-0 items-center gap-1 font-mono-tech text-[var(--foreground)]">
                        <span className="break-all">
                          {callDetail.call.callId}
                        </span>
                        <CopyIconButton
                          value={callDetail.call.callId}
                          label="复制 Call ID"
                          copiedText="已复制 Call ID"
                          className="size-5"
                        />
                      </dd>
                    </div>

                    <div className="flex items-center justify-between gap-2 border-b border-[var(--border)]/60 pb-1.5">
                      <dt className="shrink-0 text-[var(--muted-foreground)]">
                        Request ID
                      </dt>
                      <dd className="flex min-w-0 items-center gap-1 font-mono-tech text-[var(--foreground)]">
                        <span className="truncate">
                          {callDetail.call.requestId || '—'}
                        </span>
                        {callDetail.call.requestId && (
                          <CopyIconButton
                            value={callDetail.call.requestId}
                            label="复制 Request ID"
                            copiedText="已复制 Request ID"
                            className="size-5"
                          />
                        )}
                      </dd>
                    </div>

                    <div className="flex items-center justify-between gap-2 border-b border-[var(--border)]/60 pb-1.5">
                      <dt className="shrink-0 text-[var(--muted-foreground)]">
                        Trace ID
                      </dt>
                      <dd className="flex min-w-0 items-center gap-1 font-mono-tech text-[var(--foreground)]">
                        <span className="truncate">
                          {callDetail.call.traceId || '—'}
                        </span>
                        {callDetail.call.traceId && (
                          <CopyIconButton
                            value={callDetail.call.traceId}
                            label="复制 Trace ID"
                            copiedText="已复制 Trace ID"
                            className="size-5"
                          />
                        )}
                      </dd>
                    </div>

                    <div className="flex justify-between gap-2 border-b border-[var(--border)]/60 pb-1.5">
                      <dt className="shrink-0 text-[var(--muted-foreground)]">
                        应用密钥
                      </dt>
                      <dd className="break-all text-right text-[var(--foreground)]">
                        {callDetail.call.callerKind === 'anonymous'
                          ? '匿名早拒（未认证）'
                          : callDetail.call.apiKeyName ||
                            callDetail.call.apiKeyId ||
                            '—'}
                      </dd>
                    </div>

                    <div className="flex justify-between gap-2 border-b border-[var(--border)]/60 pb-1.5">
                      <dt className="shrink-0 text-[var(--muted-foreground)]">
                        路由接口
                      </dt>
                      <dd className="font-mono-tech break-all text-right text-[var(--foreground)]">
                        {callDetail.call.method} {callDetail.call.endpoint}
                      </dd>
                    </div>

                    <div className="flex justify-between gap-2 border-b border-[var(--border)]/60 pb-1.5">
                      <dt className="shrink-0 text-[var(--muted-foreground)]">
                        渠道 / 线路
                      </dt>
                      <dd className="text-right text-[var(--foreground)]">
                        {formatCallChannelLineDisplay(
                          callDetail.call.channelId,
                          callDetail.call.lineId,
                        )}
                      </dd>
                    </div>

                    <div className="flex justify-between gap-2 border-b border-[var(--border)]/60 pb-1.5">
                      <dt className="shrink-0 text-[var(--muted-foreground)]">
                        模型
                      </dt>
                      <dd className="font-mono-tech break-all text-right text-[var(--foreground)]">
                        {callDetail.call.model || '—'}
                      </dd>
                    </div>

                    <div className="flex justify-between gap-2 border-b border-[var(--border)]/60 pb-1.5">
                      <dt className="shrink-0 text-[var(--muted-foreground)]">
                        账号标识
                      </dt>
                      <dd className="font-mono-tech break-all text-right text-[var(--foreground)]">
                        {callDetail.call.accountLabel ||
                          callDetail.call.accountId ||
                          '—'}
                      </dd>
                    </div>

                    <div className="flex justify-between gap-2 border-b border-[var(--border)]/60 pb-1.5">
                      <dt className="shrink-0 text-[var(--muted-foreground)]">
                        幂等结果
                      </dt>
                      <dd className="text-right text-[var(--foreground)]">
                        {formatCallIdempotencyLabel(
                          callDetail.call.idempotencyOutcome,
                        )}
                      </dd>
                    </div>

                    <div className="flex justify-between gap-2 border-b border-[var(--border)]/60 pb-1.5">
                      <dt className="shrink-0 text-[var(--muted-foreground)]">
                        真实出站次数
                      </dt>
                      <dd className="font-mono-tech num-tabular text-right text-[var(--foreground)]">
                        {callDetail.call.outboundAttempts}
                      </dd>
                    </div>

                    {callDetail.meta.proxySource && (
                      <div className="flex justify-between gap-2 border-b border-[var(--border)]/60 pb-1.5">
                        <dt className="shrink-0 text-[var(--muted-foreground)]">
                          代理来源
                        </dt>
                        <dd className="break-all text-right text-[var(--foreground)]">
                          {callDetail.meta.proxySource}
                        </dd>
                      </div>
                    )}

                    {callDetail.call.taskId && (
                      <div className="flex items-center justify-between gap-2 border-b border-[var(--border)]/60 pb-1.5 sm:col-span-2">
                        <dt className="shrink-0 text-[var(--muted-foreground)]">
                          关联任务 ID
                        </dt>
                        <dd className="flex min-w-0 items-center gap-1 font-mono-tech text-[var(--foreground)]">
                          <span className="break-all">
                            {callDetail.call.taskId}
                          </span>
                          <CopyIconButton
                            value={callDetail.call.taskId}
                            label="复制任务 ID"
                            copiedText="已复制任务 ID"
                            className="size-5"
                          />
                        </dd>
                      </div>
                    )}
                  </dl>
                </section>

                {/* ==================== 分区 2：链路追踪 ==================== */}
                <section
                  data-testid="call-detail-section-trace"
                  className="space-y-3 py-4 first:pt-0 last:pb-0"
                >
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <h3 className="text-[13px] font-semibold text-[var(--foreground)]">
                      链路追踪
                    </h3>
                    <span className="text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                      实采 {callDetail.trace.spans.length} 个阶段（未经过步骤不补零）
                    </span>
                  </div>

                  {callDetail.trace.spans.length === 0 ? (
                    <p className="text-[12px] text-[var(--muted-foreground)]">
                      {orphanSubEvents.length > 0
                        ? '主阶段耗时轨迹未记录或已截断，下方保留已采集的上游子事件。'
                        : '该请求未记录主阶段耗时轨迹（如入口极早拒绝或历史未采集）。'}
                    </p>
                  ) : (
                    <ol className="space-y-2.5">
                      {callDetail.trace.spans.map((span, idx) => {
                        const stageKey = `${span.stage}-${idx}`
                        const spanMeta = formatSpanStatusMeta(span.status)
                        const bar = computeBarGeometry(span, timelineTotalMs)
                        const subEvents = subEventsByParent.get(span.stage) ?? []
                        const hasSubs = subEvents.length > 0
                        const expanded = isStageExpanded(stageKey)

                        return (
                          <li
                            key={stageKey}
                            data-testid={`call-trace-span-${span.stage}`}
                            className="space-y-1.5 border-b border-[var(--border)]/50 pb-2.5 last:border-b-0 last:pb-0"
                          >
                            <div className="flex flex-wrap items-center justify-between gap-2 text-[12.5px]">
                              <div className="flex min-w-0 items-center gap-1.5">
                                <span className="font-medium text-[var(--foreground)]">
                                  {formatCallStageLabel(span.stage)}
                                </span>
                                <Badge
                                  variant={spanMeta.variant}
                                  className="h-[19px] px-1.5 text-[10.5px]"
                                >
                                  {spanMeta.label}
                                </Badge>
                                {span.incomplete && (
                                  <span className="text-[11px] text-[var(--status-limited)]">
                                    不完整
                                  </span>
                                )}
                              </div>
                              <div className="flex items-center gap-2 font-mono-tech text-[11.5px] num-tabular">
                                <span className="text-[var(--muted-foreground)]">
                                  {formatOffsetRange(
                                    span.startOffsetMs,
                                    span.endOffsetMs,
                                  )}
                                </span>
                                <span className="font-medium text-[var(--foreground)]">
                                  {span.inProgress
                                    ? '执行中'
                                    : span.durationMs !== null
                                      ? formatCallDurationMs(span.durationMs)
                                      : '耗时未知'}
                                </span>
                              </div>
                            </div>

                            {/* 单调时间偏移进度条 */}
                            {bar && (
                              <div
                                aria-hidden="true"
                                className="relative h-1.5 w-full overflow-hidden rounded-full bg-[var(--elevated)]"
                              >
                                <div
                                  className={cn(
                                    'absolute top-0 h-full rounded-full',
                                    barFillClassForStatus(
                                      span.status,
                                      span.inProgress,
                                    ),
                                  )}
                                  style={{
                                    left: `${bar.leftPct}%`,
                                    width: `${bar.widthPct}%`,
                                  }}
                                />
                              </div>
                            )}

                            {span.reason && (
                              <p className="text-[11.5px] text-[var(--muted-foreground)]">
                                {span.reason}
                              </p>
                            )}

                            {/* 渐进展开四线路上游子事件 */}
                            {hasSubs && (
                              <div className="pt-1">
                                <button
                                  type="button"
                                  aria-expanded={expanded}
                                  onClick={() => toggleStageExpanded(stageKey)}
                                  className="inline-flex cursor-pointer items-center gap-1 text-[11.5px] font-medium text-[var(--primary-text)] hover:underline"
                                >
                                  {expanded ? (
                                    <ChevronDown
                                      className="size-3.5"
                                      strokeWidth={1.75}
                                      aria-hidden="true"
                                    />
                                  ) : (
                                    <ChevronRight
                                      className="size-3.5"
                                      strokeWidth={1.75}
                                      aria-hidden="true"
                                    />
                                  )}
                                  <span>
                                    {expanded ? '收起' : '展开'}上游子事件（
                                    {subEvents.length} 项）
                                  </span>
                                </button>

                                {expanded && (
                                  <div className="mt-2 space-y-1.5 border-l-2 border-[var(--border-strong)] pl-3">
                                    {subEvents.map((sub, subIdx) => {
                                      const subMeta = formatSpanStatusMeta(
                                        sub.status,
                                      )
                                      return (
                                        <div
                                          key={`${sub.subStage}-${subIdx}`}
                                          data-testid={`call-sub-event-${sub.subStage}`}
                                          className="space-y-0.5 py-1 text-[12px]"
                                        >
                                          <div className="flex flex-wrap items-center justify-between gap-2">
                                            <div className="flex items-center gap-1.5">
                                              <span className="font-medium text-[var(--foreground)]">
                                                {formatCallSubStageLabel(
                                                  sub.subStage,
                                                )}
                                              </span>
                                              <Badge
                                                variant={subMeta.variant}
                                                className="h-[18px] px-1.5 text-[10.5px]"
                                              >
                                                {subMeta.label}
                                              </Badge>
                                              {sub.count > 1 && (
                                                <span className="font-mono-tech text-[11px] text-[var(--muted-foreground)] num-tabular">
                                                  ×{sub.count} 次（已合并）
                                                </span>
                                              )}
                                            </div>
                                            <span className="font-mono-tech text-[11.5px] text-[var(--foreground)] num-tabular">
                                              {formatCallDurationMs(
                                                sub.durationMs,
                                              )}
                                            </span>
                                          </div>
                                          <div className="flex flex-wrap items-center gap-x-3 gap-y-0.5 text-[11px] text-[var(--muted-foreground)] num-tabular">
                                            <span>
                                              {formatOffsetRange(
                                                sub.startOffsetMs,
                                                sub.endOffsetMs,
                                              )}
                                            </span>
                                            {sub.count > 1 &&
                                              (sub.firstDurationMs !== null ||
                                                sub.lastDurationMs !== null) && (
                                                <span>
                                                  首次{' '}
                                                  {formatCallDurationMs(
                                                    sub.firstDurationMs,
                                                  )}{' '}
                                                  · 末次{' '}
                                                  {formatCallDurationMs(
                                                    sub.lastDurationMs,
                                                  )}
                                                </span>
                                              )}
                                            {sub.reason && (
                                              <span>{sub.reason}</span>
                                            )}
                                          </div>
                                        </div>
                                      )
                                    })}
                                    <p className="pt-0.5 text-[11px] text-[var(--subtle-foreground)]">
                                      子事件基于单调偏移记录，重叠区间不重复累加进总请求耗时。
                                    </p>
                                  </div>
                                )}
                              </div>
                            )}
                          </li>
                        )
                      })}
                    </ol>
                  )}

                  {/* 阶段截断导致父阶段缺失时，兜底展示孤立上游子事件（不丢失已采集信息） */}
                  {orphanSubEvents.length > 0 && (
                    <div
                      data-testid="call-trace-orphan-subevents"
                      className="space-y-1.5 border-t border-[var(--border)]/50 pt-2.5"
                    >
                      <div className="flex flex-wrap items-center justify-between gap-2 text-[12.5px]">
                        <span className="font-medium text-[var(--foreground)]">
                          其他上游子事件
                        </span>
                        <span className="text-[11px] text-[var(--muted-foreground)]">
                          所属主阶段未在当前截断窗口内
                        </span>
                      </div>
                      <button
                        type="button"
                        aria-expanded={isStageExpanded('__orphan_sub_events__')}
                        onClick={() =>
                          toggleStageExpanded('__orphan_sub_events__')
                        }
                        className="inline-flex cursor-pointer items-center gap-1 text-[11.5px] font-medium text-[var(--primary-text)] hover:underline"
                      >
                        {isStageExpanded('__orphan_sub_events__') ? (
                          <ChevronDown
                            className="size-3.5"
                            strokeWidth={1.75}
                            aria-hidden="true"
                          />
                        ) : (
                          <ChevronRight
                            className="size-3.5"
                            strokeWidth={1.75}
                            aria-hidden="true"
                          />
                        )}
                        <span>
                          {isStageExpanded('__orphan_sub_events__')
                            ? '收起'
                            : '展开'}
                          其他上游子事件（{orphanSubEvents.length} 项）
                        </span>
                      </button>

                      {isStageExpanded('__orphan_sub_events__') && (
                        <div className="mt-2 space-y-1.5 border-l-2 border-[var(--border-strong)] pl-3">
                          {orphanSubEvents.map((sub, subIdx) => {
                            const subMeta = formatSpanStatusMeta(sub.status)
                            return (
                              <div
                                key={`orphan-${sub.parentStage}-${sub.subStage}-${subIdx}`}
                                data-testid={`call-orphan-sub-event-${sub.subStage}`}
                                className="space-y-0.5 py-1 text-[12px]"
                              >
                                <div className="flex flex-wrap items-center justify-between gap-2">
                                  <div className="flex flex-wrap items-center gap-1.5">
                                    <span className="font-medium text-[var(--foreground)]">
                                      {formatCallSubStageLabel(sub.subStage)}
                                    </span>
                                    <Badge
                                      variant={subMeta.variant}
                                      className="h-[18px] px-1.5 text-[10.5px]"
                                    >
                                      {subMeta.label}
                                    </Badge>
                                    {sub.parentStage && (
                                      <span className="text-[11px] text-[var(--muted-foreground)]">
                                        所属：{formatCallStageLabel(sub.parentStage)}
                                      </span>
                                    )}
                                    {sub.count > 1 && (
                                      <span className="font-mono-tech text-[11px] text-[var(--muted-foreground)] num-tabular">
                                        ×{sub.count} 次（已合并）
                                      </span>
                                    )}
                                  </div>
                                  <span className="font-mono-tech text-[11.5px] text-[var(--foreground)] num-tabular">
                                    {formatCallDurationMs(sub.durationMs)}
                                  </span>
                                </div>
                                <div className="flex flex-wrap items-center gap-x-3 gap-y-0.5 text-[11px] text-[var(--muted-foreground)] num-tabular">
                                  <span>
                                    {formatOffsetRange(
                                      sub.startOffsetMs,
                                      sub.endOffsetMs,
                                    )}
                                  </span>
                                  {sub.count > 1 &&
                                    (sub.firstDurationMs !== null ||
                                      sub.lastDurationMs !== null) && (
                                      <span>
                                        首次{' '}
                                        {formatCallDurationMs(
                                          sub.firstDurationMs,
                                        )}{' '}
                                        · 末次{' '}
                                        {formatCallDurationMs(
                                          sub.lastDurationMs,
                                        )}
                                      </span>
                                    )}
                                  {sub.reason && <span>{sub.reason}</span>}
                                </div>
                              </div>
                            )
                          })}
                          <p className="pt-0.5 text-[11px] text-[var(--subtle-foreground)]">
                            子事件基于单调偏移记录，重叠区间不重复累加进总请求耗时。
                          </p>
                        </div>
                      )}
                    </div>
                  )}

                  {(callDetail.trace.stagesTruncated ||
                    callDetail.call.stagesTruncated ||
                    callDetail.meta.stagesTruncated) && (
                    <p
                      role="note"
                      data-testid="call-detail-stages-truncated"
                      className="flex items-center gap-1.5 text-[11.5px] text-[var(--status-limited)]"
                    >
                      <AlertTriangle
                        className="size-3.5 shrink-0"
                        strokeWidth={1.75}
                        aria-hidden="true"
                      />
                      <span>
                        阶段或子事件数量已达采集上限，部分过程已截断。
                      </span>
                    </p>
                  )}
                </section>

                {/* ==================== 分区 3：请求与响应 ==================== */}
                <section
                  data-testid="call-detail-section-http"
                  className="space-y-3 py-4 first:pt-0 last:pb-0"
                >
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <h3 className="text-[13px] font-semibold text-[var(--foreground)]">
                      请求与响应
                    </h3>
                    {(callDetail.meta.snapshotTruncated ||
                      callDetail.call.snapshotTruncated) && (
                      <Badge
                        variant="limited"
                        data-testid="call-detail-snapshot-truncated"
                      >
                        诊断快照已截断
                      </Badge>
                    )}
                  </div>

                  {/* 请求方向 */}
                  <div className="space-y-2">
                    <div className="text-[12px] font-medium text-[var(--foreground)]">
                      请求（Request · 仅脱敏诊断白名单）
                    </div>
                    <dl className="grid grid-cols-1 gap-x-4 gap-y-1.5 text-[12px] sm:grid-cols-2">
                      <div className="flex justify-between gap-2 border-b border-[var(--border)]/50 pb-1">
                        <dt className="text-[var(--muted-foreground)]">
                          客户端类别
                        </dt>
                        <dd className="font-mono-tech text-right text-[var(--foreground)]">
                          {callDetail.request.clientCategory || 'unknown'}
                        </dd>
                      </div>
                      <div className="flex justify-between gap-2 border-b border-[var(--border)]/50 pb-1">
                        <dt className="text-[var(--muted-foreground)]">
                          Idempotency-Key
                        </dt>
                        <dd className="text-right text-[var(--foreground)]">
                          {callDetail.request.idempotencyKeyPresent
                            ? '已携带（原文不落盘）'
                            : '未携带'}
                        </dd>
                      </div>
                      {callDetail.request.params.size && (
                        <div className="flex justify-between gap-2 border-b border-[var(--border)]/50 pb-1">
                          <dt className="text-[var(--muted-foreground)]">
                            尺寸（size）
                          </dt>
                          <dd className="font-mono-tech text-right text-[var(--foreground)]">
                            {callDetail.request.params.size}
                          </dd>
                        </div>
                      )}
                      {callDetail.request.params.n !== undefined && (
                        <div className="flex justify-between gap-2 border-b border-[var(--border)]/50 pb-1">
                          <dt className="text-[var(--muted-foreground)]">
                            张数（n）
                          </dt>
                          <dd className="font-mono-tech num-tabular text-right text-[var(--foreground)]">
                            {callDetail.request.params.n}
                          </dd>
                        </div>
                      )}
                      {callDetail.request.params.quality && (
                        <div className="flex justify-between gap-2 border-b border-[var(--border)]/50 pb-1">
                          <dt className="text-[var(--muted-foreground)]">
                            画质（quality）
                          </dt>
                          <dd className="font-mono-tech text-right text-[var(--foreground)]">
                            {callDetail.request.params.quality}
                          </dd>
                        </div>
                      )}
                      {callDetail.request.params.responseFormat && (
                        <div className="flex justify-between gap-2 border-b border-[var(--border)]/50 pb-1">
                          <dt className="text-[var(--muted-foreground)]">
                            响应格式
                          </dt>
                          <dd className="font-mono-tech text-right text-[var(--foreground)]">
                            {callDetail.request.params.responseFormat}
                          </dd>
                        </div>
                      )}
                      {callDetail.request.params.inputImageCount !==
                        undefined && (
                        <div className="flex justify-between gap-2 border-b border-[var(--border)]/50 pb-1">
                          <dt className="text-[var(--muted-foreground)]">
                            参考图数量
                          </dt>
                          <dd className="font-mono-tech num-tabular text-right text-[var(--foreground)]">
                            {callDetail.request.params.inputImageCount}
                          </dd>
                        </div>
                      )}
                      {callDetail.request.params.hasMask !== undefined && (
                        <div className="flex justify-between gap-2 border-b border-[var(--border)]/50 pb-1">
                          <dt className="text-[var(--muted-foreground)]">
                            携带蒙版
                          </dt>
                          <dd className="text-right text-[var(--foreground)]">
                            {callDetail.request.params.hasMask ? '是' : '否'}
                          </dd>
                        </div>
                      )}
                    </dl>

                    {Object.keys(callDetail.request.headers).length > 0 ? (
                      <div className="rounded-lg border border-[var(--border)] bg-[var(--canvas)] px-3 py-2">
                        <dl className="space-y-1 font-mono-tech text-[11.5px]">
                          {Object.entries(callDetail.request.headers).map(
                            ([k, v]) => (
                              <div
                                key={`req-h-${k}`}
                                className="flex justify-between gap-3"
                              >
                                <dt className="shrink-0 text-[var(--muted-foreground)]">
                                  {k}
                                </dt>
                                <dd className="break-all text-right text-[var(--foreground)]">
                                  {v}
                                </dd>
                              </div>
                            ),
                          )}
                        </dl>
                      </div>
                    ) : (
                      <p className="text-[11.5px] text-[var(--muted-foreground)]">
                        无白名单请求头记录
                      </p>
                    )}
                  </div>

                  {/* 响应方向 */}
                  <div className="space-y-2 pt-1">
                    <div className="text-[12px] font-medium text-[var(--foreground)]">
                      响应（Response）
                    </div>
                    <dl className="grid grid-cols-1 gap-x-4 gap-y-1.5 text-[12px] sm:grid-cols-2">
                      <div className="flex justify-between gap-2 border-b border-[var(--border)]/50 pb-1">
                        <dt className="text-[var(--muted-foreground)]">
                          HTTP 状态码
                        </dt>
                        <dd className="font-mono-tech num-tabular text-right text-[var(--foreground)]">
                          {callDetail.response.httpStatus}
                        </dd>
                      </div>
                      {callDetail.response.errorCode && (
                        <div className="flex justify-between gap-2 border-b border-[var(--border)]/50 pb-1">
                          <dt className="text-[var(--muted-foreground)]">
                            响应错误码
                          </dt>
                          <dd className="font-mono-tech text-right text-[var(--foreground)]">
                            {callDetail.response.errorCode}
                          </dd>
                        </div>
                      )}
                      {callDetail.response.errorType && (
                        <div className="flex justify-between gap-2 border-b border-[var(--border)]/50 pb-1">
                          <dt className="text-[var(--muted-foreground)]">
                            响应错误类别
                          </dt>
                          <dd className="font-mono-tech text-right text-[var(--foreground)]">
                            {callDetail.response.errorType}
                          </dd>
                        </div>
                      )}
                      {callDetail.response.errorMessage && (
                        <div className="flex justify-between gap-2 border-b border-[var(--border)]/50 pb-1 sm:col-span-2">
                          <dt className="shrink-0 text-[var(--muted-foreground)]">
                            脱敏错误说明
                          </dt>
                          <dd className="break-words text-right text-[var(--foreground)]">
                            {callDetail.response.errorMessage}
                          </dd>
                        </div>
                      )}
                    </dl>

                    {Object.keys(callDetail.response.headers).length > 0 ? (
                      <div className="rounded-lg border border-[var(--border)] bg-[var(--canvas)] px-3 py-2">
                        <dl className="space-y-1 font-mono-tech text-[11.5px]">
                          {Object.entries(callDetail.response.headers).map(
                            ([k, v]) => (
                              <div
                                key={`res-h-${k}`}
                                className="flex justify-between gap-3"
                              >
                                <dt className="shrink-0 text-[var(--muted-foreground)]">
                                  {k}
                                </dt>
                                <dd className="break-all text-right text-[var(--foreground)]">
                                  {v}
                                </dd>
                              </div>
                            ),
                          )}
                        </dl>
                      </div>
                    ) : (
                      <p className="text-[11.5px] text-[var(--muted-foreground)]">
                        无白名单响应头记录
                      </p>
                    )}
                  </div>
                </section>

                {/* ==================== 分区 4：生成结果（无媒体请求完整省略） ==================== */}
                {shouldRenderResultSection && (
                  <section
                    data-testid="call-detail-section-result"
                    className="space-y-3 py-4 first:pt-0 last:pb-0"
                  >
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <h3 className="text-[13px] font-semibold text-[var(--foreground)]">
                        生成结果
                      </h3>
                      {callDetail.task && (
                        <div className="flex flex-wrap items-center gap-1.5">
                          <Badge
                            variant={
                              formatCallSettlementLabel(
                                callDetail.task.settlementStatus,
                              ).variant
                            }
                          >
                            计量：
                            {
                              formatCallSettlementLabel(
                                callDetail.task.settlementStatus,
                              ).label
                            }
                          </Badge>
                          <span className="text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                            {callDetail.task.succeededCount} /{' '}
                            {callDetail.task.requestedCount} 张
                          </span>
                        </div>
                      )}
                    </div>

                    {callDetail.taskCorrelationStatus ===
                    'conflict_rejected' ? (
                      <div
                        role="alert"
                        data-testid="call-detail-correlation-conflict"
                        className="flex items-start gap-2 rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/60 px-3 py-2.5 text-[12.5px] text-[var(--foreground)]"
                      >
                        <ShieldAlert
                          className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
                          strokeWidth={1.75}
                          aria-hidden="true"
                        />
                        <span>
                          检测到任务关联冲突，已拒绝展示疑似结果（渠道、归属或结构化任务标识核验不一致，绝不展示错误图片）。
                        </span>
                      </div>
                    ) : callDetail.taskCorrelationStatus === 'not_found' ? (
                      <div
                        role="note"
                        className="flex items-start gap-2 text-[12px] text-[var(--muted-foreground)]"
                      >
                        <Info
                          className="mt-0.5 size-4 shrink-0"
                          strokeWidth={1.75}
                          aria-hidden="true"
                        />
                        <span>
                          该调用记录关联的任务账本未找到或已清理，未猜测其他任务产物。
                        </span>
                      </div>
                    ) : callDetail.task ? (
                      <>
                        {/* 多请求共享同一执行任务关联提示（绝不猜测唯一发起者） */}
                        {callDetail.relatedCallIds.length > 0 && (
                          <div
                            role="note"
                            data-testid="call-detail-related-calls"
                            className="space-y-1.5 rounded-lg border border-[var(--status-info-border)] bg-[var(--status-info-bg)]/45 px-3 py-2 text-[12px]"
                          >
                            <p className="font-medium text-[var(--foreground)]">
                              已验证的关联调用（多笔请求共享同一执行任务，不猜测唯一发起者）
                            </p>
                            <div className="flex flex-wrap gap-1.5">
                              {callDetail.relatedCallIds.map((relId) => (
                                <button
                                  key={relId}
                                  type="button"
                                  disabled={
                                    relId === callDetail.call.callId ||
                                    !onSelectCallId
                                  }
                                  onClick={() => onSelectCallId?.(relId)}
                                  className="inline-flex min-w-0 max-w-full cursor-pointer items-center break-all text-left rounded border border-[var(--border)] bg-[var(--card)] px-2 py-0.5 font-mono-tech text-[11px] text-[var(--foreground)] hover:border-[var(--primary)] hover:text-[var(--primary-text)] disabled:cursor-default disabled:opacity-60"
                                >
                                  {relId}
                                  {relId === callDetail.call.callId
                                    ? '（当前）'
                                    : ''}
                                </button>
                              ))}
                            </div>
                          </div>
                        )}

                        {/* 多图产物网格 */}
                        {callDetail.task.images.length > 0 ? (
                          <div className="grid grid-cols-2 gap-2.5 sm:grid-cols-3">
                            {callDetail.task.images.map(
                              (img: CallLinkedTaskImage, idx: number) => {
                                const thumbSrc =
                                  composePrivateMediaUrl(img.thumbnailUrl) ||
                                  (img.rel
                                    ? composePrivateMediaUrl(
                                        buildPrivateMediaLogicalPathFromRel(
                                          img.rel,
                                          '/image-thumbnails/',
                                        ),
                                      )
                                    : '')
                                const origSrc =
                                  composePrivateMediaUrl(img.url) ||
                                  (img.rel
                                    ? composePrivateMediaUrl(
                                        buildPrivateMediaLogicalPathFromRel(
                                          img.rel,
                                          '/images/',
                                        ),
                                      )
                                    : '')
                                const imgKey = `${img.rel || img.url}-${idx}`
                                const filename = buildCallImageDownloadFilename(
                                  callDetail.task!.taskId,
                                  idx,
                                  img.mimeType,
                                  img.rel,
                                )

                                return (
                                  <div
                                    key={imgKey}
                                    className="flex flex-col overflow-hidden rounded-lg border border-[var(--border)] bg-[var(--canvas)]"
                                  >
                                    <button
                                      type="button"
                                      disabled={!origSrc && !thumbSrc}
                                      aria-label={`预览产物图 #${idx + 1}`}
                                      onClick={(event) => {
                                        previewReturnFocusRef.current =
                                          event.currentTarget
                                        setPreviewScoped({
                                          scopeKey,
                                          displayNumber: idx + 1,
                                          rel: img.rel,
                                          originalUrl: origSrc,
                                          fallbackLogicalPath: img.rel
                                            ? buildPrivateMediaLogicalPathFromRel(
                                                img.rel,
                                                '/images/',
                                              ) || null
                                            : null,
                                          filename,
                                          width: img.width,
                                          height: img.height,
                                          sizeBytes: img.sizeBytes,
                                          mimeType: img.mimeType,
                                          taskId: callDetail.task!.taskId,
                                        })
                                      }}
                                      className="relative aspect-square w-full cursor-pointer overflow-hidden bg-[var(--elevated)] focus-visible:ring-2 focus-visible:ring-[var(--focus-ring)] focus-visible:outline-none disabled:cursor-not-allowed"
                                    >
                                      <PrivateMediaImage
                                        src={thumbSrc}
                                        kind="thumbnail"
                                        lazy={false}
                                        disabled={!thumbSrc}
                                        disabledLabel="无合法缩略图"
                                        alt={`生成产物 #${idx + 1}`}
                                        className="h-full w-full border-0"
                                        imgClassName="object-cover"
                                      />
                                      <span className="absolute top-1.5 left-1.5 rounded bg-[#14171d]/75 px-1.5 py-0.5 font-mono-tech text-[10.5px] text-white">
                                        #{idx + 1}
                                      </span>
                                    </button>
                                    <div className="flex items-center justify-between gap-1 border-t border-[var(--border)]/60 px-2 py-1.5 text-[11px]">
                                      <span className="truncate text-[var(--muted-foreground)] num-tabular">
                                        {img.width && img.height
                                          ? `${img.width}×${img.height}`
                                          : img.replicaStatus || '产物'}
                                      </span>
                                      <div className="flex shrink-0 items-center gap-0.5">
                                        <button
                                          type="button"
                                          aria-label={`在图库查看第 ${idx + 1} 张`}
                                          title="在图片管理中聚焦该任务全部产物"
                                          onClick={() =>
                                            // CallLinkedTaskImage 不携带权威 imageIndex，严禁用数组下标猜测，仅传 taskId 聚焦全部产物
                                            onOpenInGallery(
                                              callDetail.task!.taskId,
                                            )
                                          }
                                          className="inline-flex size-6 cursor-pointer items-center justify-center rounded text-[var(--muted-foreground)] hover:bg-[var(--hover)] hover:text-[var(--foreground)]"
                                        >
                                          <FolderSearch
                                            className="size-3.5"
                                            strokeWidth={1.75}
                                            aria-hidden="true"
                                          />
                                        </button>
                                        <button
                                          type="button"
                                          disabled={
                                            !origSrc ||
                                            downloadingKey === imgKey
                                          }
                                          aria-label={`下载第 ${idx + 1} 张原图`}
                                          title="下载原图"
                                          onClick={() =>
                                            void handleDownloadImage({
                                              key: imgKey,
                                              url: origSrc,
                                              rel: img.rel,
                                              filename,
                                            })
                                          }
                                          className="inline-flex size-6 cursor-pointer items-center justify-center rounded text-[var(--muted-foreground)] hover:bg-[var(--hover)] hover:text-[var(--foreground)] disabled:opacity-40"
                                        >
                                          {downloadingKey === imgKey ? (
                                            <Loader2
                                              className="size-3.5 animate-spin"
                                              strokeWidth={1.75}
                                              aria-hidden="true"
                                            />
                                          ) : (
                                            <Download
                                              className="size-3.5"
                                              strokeWidth={1.75}
                                              aria-hidden="true"
                                            />
                                          )}
                                        </button>
                                      </div>
                                    </div>
                                  </div>
                                )
                              },
                            )}
                          </div>
                        ) : (
                          <p className="text-[12px] text-[var(--muted-foreground)]">
                            当前任务尚未产出可展示的持久化图片产物。
                          </p>
                        )}

                        {/* 恢复记录列表 */}
                        {(callDetail.task.recoverySource ||
                          callDetail.task.recoveryEvents.length > 0) && (
                          <div className="space-y-1.5 pt-1">
                            <div className="text-[12px] font-medium text-[var(--foreground)]">
                              恢复记录
                              {callDetail.task.recoverySource
                                ? `（来源：${callDetail.task.recoverySource}）`
                                : ''}
                            </div>
                            {callDetail.task.recoveryEvents.length > 0 && (
                              <ol className="divide-y divide-[var(--border)]/60 border-l-2 border-[var(--border-strong)] pl-3 text-[11.5px]">
                                {callDetail.task.recoveryEvents.map(
                                  (ev, idx) => (
                                    <li key={`rec-${idx}`} className="py-1.5">
                                      <div className="flex flex-wrap items-center justify-between gap-2">
                                        <span className="font-medium text-[var(--foreground)]">
                                          {ev.source} · {ev.outcome}
                                        </span>
                                        <span className="font-mono-tech text-[11px] text-[var(--muted-foreground)] num-tabular">
                                          {formatUtc8DateTime(ev.ts, {
                                            includeSeconds: true,
                                          })}
                                        </span>
                                      </div>
                                      {ev.detail && (
                                        <p className="mt-0.5 text-[var(--muted-foreground)]">
                                          {ev.detail}
                                        </p>
                                      )}
                                    </li>
                                  ),
                                )}
                              </ol>
                            )}
                          </div>
                        )}

                        {/* J11 / J12 跨页操作 */}
                        <div className="flex flex-wrap items-center gap-2 pt-1">
                          <Button
                            type="button"
                            variant="outline"
                            size="sm"
                            onClick={() =>
                              onOpenInGallery(callDetail.task!.taskId)
                            }
                          >
                            <FolderSearch
                              className="size-3.5"
                              strokeWidth={1.75}
                              aria-hidden="true"
                            />
                            <span>在图片管理中查看全部产物</span>
                          </Button>

                          {callDetail.task.pendingVerification && (
                            <Button
                              type="button"
                              variant="primary"
                              size="sm"
                              onClick={() =>
                                onOpenInPendingVerification(
                                  callDetail.task!.taskId,
                                )
                              }
                            >
                              <ExternalLink
                                className="size-3.5"
                                strokeWidth={1.75}
                                aria-hidden="true"
                              />
                              <span>前往待核验裁决</span>
                            </Button>
                          )}
                        </div>
                      </>
                    ) : null}
                  </section>
                )}
              </div>
            ) : legacyDetail && currentState.status === 'loaded_legacy' ? (
              /* ==================== 历史执行账本只读模式（同抽屉 4 分区） ==================== */
              <div className="divide-y divide-[var(--border)]">
                {/* 明确标注来源，绝不伪造 HTTP 入口快照 */}
                <div
                  role="note"
                  data-testid="call-detail-legacy-banner"
                  className="mb-3 flex items-start gap-2 rounded-lg border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/50 px-3 py-2 text-[12px] text-[var(--foreground)]"
                >
                  <Info
                    className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                  <span>
                    {currentState.sourceKind === 'admin_diagnostic'
                      ? '管理员单图检测执行记录（非外部客户端 API 请求，不计入外部调用日志统计）。'
                      : '历史执行账本（无原始 HTTP 入口快照）：该记录来自旧图片任务执行账本，未采集请求级 HTTP 头与分阶段链路，绝不伪造历史调用行。'}
                  </span>
                </div>

                {/* 分区 1：请求概览（历史账本只读） */}
                <section
                  data-testid="call-detail-section-overview"
                  className="space-y-3 py-4 first:pt-0 last:pb-0"
                >
                  <h3 className="text-[13px] font-semibold text-[var(--foreground)]">
                    请求概览（历史执行账本）
                  </h3>
                  <dl className="grid grid-cols-1 gap-x-4 gap-y-2 text-[12px] sm:grid-cols-2">
                    <div className="flex justify-between gap-2 border-b border-[var(--border)]/60 pb-1.5 sm:col-span-2">
                      <dt className="shrink-0 text-[var(--muted-foreground)]">
                        任务 ID
                      </dt>
                      <dd className="flex min-w-0 items-center gap-1 font-mono-tech text-[var(--foreground)]">
                        <span className="min-w-0 break-all">
                          {legacyDetail.item.taskId}
                        </span>
                        <CopyIconButton
                          value={legacyDetail.item.taskId}
                          label="复制任务 ID"
                          copiedText="已复制任务 ID"
                          className="size-5 shrink-0"
                        />
                      </dd>
                    </div>
                    <div className="flex justify-between gap-2 border-b border-[var(--border)]/60 pb-1.5">
                      <dt className="text-[var(--muted-foreground)]">
                        操作 / 模型
                      </dt>
                      <dd className="font-mono-tech text-right text-[var(--foreground)]">
                        {formatTaskOperationLabel(legacyDetail.item.operation)}{' '}
                        · {legacyDetail.item.model || '—'}
                      </dd>
                    </div>
                    <div className="flex justify-between gap-2 border-b border-[var(--border)]/60 pb-1.5">
                      <dt className="text-[var(--muted-foreground)]">
                        渠道 / 线路
                      </dt>
                      <dd className="text-right text-[var(--foreground)]">
                        {formatCallChannelLineDisplay(
                          legacyDetail.item.channelId,
                          legacyDetail.item.lineId,
                        )}
                      </dd>
                    </div>
                    <div className="flex justify-between gap-2 border-b border-[var(--border)]/60 pb-1.5">
                      <dt className="text-[var(--muted-foreground)]">调用方</dt>
                      <dd className="text-right text-[var(--foreground)]">
                        {formatTaskCallerKindLabel(legacyDetail.item.callerKind)}
                        {legacyDetail.item.callerLabel
                          ? ` · ${legacyDetail.item.callerLabel}`
                          : ''}
                      </dd>
                    </div>
                    <div className="flex justify-between gap-2 border-b border-[var(--border)]/60 pb-1.5">
                      <dt className="text-[var(--muted-foreground)]">
                        执行耗时
                      </dt>
                      <dd className="font-mono-tech num-tabular text-right text-[var(--foreground)]">
                        {formatTaskElapsed(legacyDetail.item.elapsedMs)}
                      </dd>
                    </div>
                  </dl>
                </section>

                {/* 分区 2：链路追踪（历史未采集） */}
                <section
                  data-testid="call-detail-section-trace"
                  className="space-y-1.5 py-4"
                >
                  <h3 className="text-[13px] font-semibold text-[var(--foreground)]">
                    链路追踪
                  </h3>
                  <p className="text-[12px] text-[var(--muted-foreground)]">
                    历史记录未采集（仅保留权威执行账本，不倒灌伪造分阶段时间线）。
                  </p>
                </section>

                {/* 分区 3：请求与响应（历史未采集） */}
                <section
                  data-testid="call-detail-section-http"
                  className="space-y-1.5 py-4"
                >
                  <h3 className="text-[13px] font-semibold text-[var(--foreground)]">
                    请求与响应
                  </h3>
                  <p className="text-[12px] text-[var(--muted-foreground)]">
                    历史记录未采集（无原始 HTTP 入口头与响应快照）。
                  </p>
                </section>

                {/* 分区 4：生成结果（完整展示历史产物、独立计量与 J11/J12） */}
                <section
                  data-testid="call-detail-section-result"
                  className="space-y-3 py-4 last:pb-0"
                >
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <h3 className="text-[13px] font-semibold text-[var(--foreground)]">
                      生成结果
                    </h3>
                    <div className="flex items-center gap-1.5">
                      <Badge
                        variant={
                          settlementStateMeta(legacyDetail.settlement.state)
                            .variant
                        }
                      >
                        计量：
                        {
                          settlementStateMeta(legacyDetail.settlement.state)
                            .label
                        }
                      </Badge>
                      <span className="text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                        {legacyDetail.item.succeededCount} /{' '}
                        {legacyDetail.item.requestedCount} 张
                      </span>
                    </div>
                  </div>

                  {legacyDetail.artifacts.length > 0 ? (
                    <div className="grid grid-cols-2 gap-2.5 sm:grid-cols-3">
                      {legacyDetail.artifacts.map((art) => {
                        const thumbSrc =
                          composePrivateMediaUrl(art.thumbnailUrl) ||
                          (art.rel
                            ? composePrivateMediaUrl(
                                buildPrivateMediaLogicalPathFromRel(
                                  art.rel,
                                  '/image-thumbnails/',
                                ),
                              )
                            : '')
                        const origSrc =
                          composePrivateMediaUrl(art.url) ||
                          (art.rel
                            ? composePrivateMediaUrl(
                                buildPrivateMediaLogicalPathFromRel(
                                  art.rel,
                                  '/images/',
                                ),
                              )
                            : '')
                        const filename = buildArtifactDownloadFilename(
                          art,
                          legacyDetail.item.taskId,
                        )
                        const artKey = `legacy-${art.imageIndex}-${art.rel}`
                        return (
                          <div
                            key={artKey}
                            className="flex flex-col overflow-hidden rounded-lg border border-[var(--border)] bg-[var(--canvas)]"
                          >
                            <button
                              type="button"
                              disabled={!origSrc && !thumbSrc}
                              aria-label={`预览历史产物图 #${art.imageIndex + 1}`}
                              onClick={(event) => {
                                previewReturnFocusRef.current =
                                  event.currentTarget
                                setPreviewScoped({
                                  scopeKey,
                                  displayNumber: art.imageIndex + 1,
                                  authoritativeImageIndex: art.imageIndex,
                                  rel: art.rel,
                                  originalUrl: origSrc,
                                  fallbackLogicalPath: art.rel
                                    ? buildPrivateMediaLogicalPathFromRel(
                                        art.rel,
                                        '/images/',
                                      ) || null
                                    : null,
                                  filename,
                                  width: art.width,
                                  height: art.height,
                                  sizeBytes: art.size,
                                  mimeType: art.mimeType,
                                  taskId: legacyDetail.item.taskId,
                                })
                              }}
                              className="relative aspect-square w-full cursor-pointer overflow-hidden bg-[var(--elevated)] focus-visible:ring-2 focus-visible:ring-[var(--focus-ring)] focus-visible:outline-none"
                            >
                              <PrivateMediaImage
                                src={thumbSrc}
                                kind="thumbnail"
                                lazy={false}
                                disabled={!thumbSrc}
                                disabledLabel="无合法缩略图"
                                alt={`历史产物 #${art.imageIndex + 1}`}
                                className="h-full w-full border-0"
                                imgClassName="object-cover"
                              />
                              <span className="absolute top-1.5 left-1.5 rounded bg-[#14171d]/75 px-1.5 py-0.5 font-mono-tech text-[10.5px] text-white">
                                #{art.imageIndex + 1}
                              </span>
                            </button>
                            <div className="flex items-center justify-between gap-1 border-t border-[var(--border)]/60 px-2 py-1.5 text-[11px]">
                              <span className="truncate text-[var(--muted-foreground)] num-tabular">
                                {art.width && art.height
                                  ? `${art.width}×${art.height}`
                                  : formatFileSize(art.size)}
                              </span>
                              <button
                                type="button"
                                aria-label={`在图库查看历史产物第 ${art.imageIndex + 1} 张`}
                                onClick={() =>
                                  onOpenInGallery(
                                    legacyDetail.item.taskId,
                                    art.imageIndex,
                                  )
                                }
                                className="inline-flex size-6 cursor-pointer items-center justify-center rounded text-[var(--muted-foreground)] hover:bg-[var(--hover)] hover:text-[var(--foreground)]"
                              >
                                <FolderSearch
                                  className="size-3.5"
                                  strokeWidth={1.75}
                                  aria-hidden="true"
                                />
                              </button>
                            </div>
                          </div>
                        )
                      })}
                    </div>
                  ) : (
                    <p className="text-[12px] text-[var(--muted-foreground)]">
                      该历史任务未保留持久化图片产物。
                    </p>
                  )}

                  <div className="flex flex-wrap items-center gap-2 pt-1">
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      onClick={() => onOpenInGallery(legacyDetail.item.taskId)}
                    >
                      <FolderSearch
                        className="size-3.5"
                        strokeWidth={1.75}
                        aria-hidden="true"
                      />
                      <span>在图片管理中查看全部产物</span>
                    </Button>

                    {legacyDetail.item.status === 'pending_verification' && (
                      <Button
                        type="button"
                        variant="primary"
                        size="sm"
                        onClick={() =>
                          onOpenInPendingVerification(legacyDetail.item.taskId)
                        }
                      >
                        <ExternalLink
                          className="size-3.5"
                          strokeWidth={1.75}
                          aria-hidden="true"
                        />
                        <span>前往待核验裁决</span>
                      </Button>
                    )}
                  </div>
                </section>
              </div>
            ) : null}
          </div>
        </DialogContent>
      </Dialog>

      {/* 内层受控原图预览灯箱（逐层 Esc：先关本灯箱，再关外层单抽屉） */}
      <Dialog
        open={hasPreviewOpen}
        onOpenChange={(nextOpen) => {
          if (!nextOpen) {
            setPreviewScoped(null)
            const returnEl = previewReturnFocusRef.current
            previewReturnFocusRef.current = null
            if (returnEl && returnEl.isConnected) {
              returnEl.focus({ preventScroll: true })
            }
          }
        }}
      >
        <DialogContent
          side="center"
          data-testid="call-detail-image-lightbox"
          className="z-[60] flex max-h-[90dvh] w-[min(860px,calc(100vw-24px))] flex-col overflow-hidden p-0"
        >
          {activePreview && (
            <>
              <header className="flex shrink-0 items-center justify-between gap-2 border-b border-[var(--border)] px-4 py-3 pr-12">
                <div className="min-w-0">
                  <DialogTitle className="truncate text-[14.5px]">
                    产物原图预览 #{activePreview.displayNumber}
                  </DialogTitle>
                  <DialogDescription className="truncate font-mono-tech text-[11.5px]">
                    {activePreview.rel || activePreview.filename}
                    {activePreview.width && activePreview.height
                      ? ` · ${activePreview.width}×${activePreview.height}`
                      : ''}
                    {activePreview.sizeBytes
                      ? ` · ${formatFileSize(activePreview.sizeBytes)}`
                      : ''}
                  </DialogDescription>
                </div>
              </header>

              <div className="flex min-h-[260px] flex-1 items-center justify-center bg-[#14171d] p-4">
                <PrivateMediaImage
                  src={activePreview.originalUrl}
                  fallbackLogicalPath={activePreview.fallbackLogicalPath}
                  kind="original"
                  lazy={false}
                  disabled={
                    !activePreview.originalUrl &&
                    !activePreview.fallbackLogicalPath
                  }
                  disabledLabel="无合法同源原图地址"
                  errorLabel="原图加载失败，未回退缩略图"
                  alt={activePreview.filename}
                  className="h-full max-h-[64dvh] w-full border-0 bg-transparent text-[#e6e8ec]"
                  imgClassName="max-h-[64dvh] object-contain"
                />
              </div>

              <footer className="flex shrink-0 flex-wrap items-center justify-between gap-2 border-t border-[var(--border)] bg-[var(--popover)] px-4 py-3">
                <div className="flex flex-wrap items-center gap-2">
                  <Button
                    type="button"
                    size="sm"
                    variant="primary"
                    disabled={
                      (!activePreview.originalUrl &&
                        !activePreview.fallbackLogicalPath) ||
                      downloadingKey === `preview-${activePreview.displayNumber}`
                    }
                    onClick={() =>
                      void handleDownloadImage({
                        key: `preview-${activePreview.displayNumber}`,
                        url: activePreview.originalUrl,
                        rel: activePreview.rel,
                        filename: activePreview.filename,
                      })
                    }
                  >
                    <Download
                      className="size-3.5"
                      strokeWidth={1.75}
                      aria-hidden="true"
                    />
                    <span>下载原图</span>
                  </Button>

                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    onClick={() => void handleCopyPreviewLink(activePreview)}
                  >
                    {copiedPreviewLink ? (
                      <Check
                        className="size-3.5 text-[var(--status-normal)]"
                        strokeWidth={1.75}
                        aria-hidden="true"
                      />
                    ) : (
                      <Copy
                        className="size-3.5"
                        strokeWidth={1.75}
                        aria-hidden="true"
                      />
                    )}
                    <span>
                      {copiedPreviewLink ? '已复制链接' : '复制私有链接'}
                    </span>
                  </Button>
                </div>

                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  onClick={() => {
                    const tId = activePreview.taskId
                    const authIdx = activePreview.authoritativeImageIndex
                    setPreviewScoped(null)
                    if (authIdx !== undefined) {
                      onOpenInGallery(tId, authIdx)
                    } else {
                      onOpenInGallery(tId)
                    }
                  }}
                >
                  <Eye
                    className="size-3.5"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                  <span>
                    {activePreview.authoritativeImageIndex !== undefined
                      ? '在图片管理中查看该张'
                      : '在图片管理中查看任务产物'}
                  </span>
                </Button>
              </footer>
            </>
          )}
        </DialogContent>
      </Dialog>
    </>
  )
}
