import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  AlertTriangle,
  Check,
  ChevronLeft,
  ChevronRight,
  Copy,
  Download,
  ExternalLink,
  FileText,
  Loader2,
  RotateCcw,
  Tag,
} from 'lucide-react'
import { toast } from 'sonner'
import type { GalleryImageItem } from '@/contracts/console'
import { isAbortError } from '@/api/http'
import { useConsoleServices } from '@/contracts/context'
import { formatUtc8DateTime } from '@/lib/formatters'
import { buildPrivateMediaLogicalPathFromRel } from '@/lib/mediaPaths'
import { formatReplicaDuration, sanitizeSyncError } from '@/lib/mediaReplica'
import { cn } from '@/lib/utils'
import {
  CollapsibleErrorBar,
  CopyIconButton,
} from '@/components/console/CollapsibleErrorBar'
import {
  PrivateMediaImage,
  buildCopyablePrivateMediaLink,
  downloadPrivateMedia,
} from '@/components/console/PrivateMediaImage'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from '@/components/ui/dialog'
import {
  formatGalleryBytes,
  formatGalleryChannelName,
  isEditableKeyboardTarget,
  replicaToneToBadgeVariant,
  resolveSafeOriginalMediaUrl,
  restoreModalReturnFocus,
  type LightboxMediaItem,
} from './galleryHelpers'

export interface GalleryLightboxModalProps {
  open: boolean
  item: LightboxMediaItem | null
  /** 当前展示序号（1-based），用于多图切换提示 */
  positionLabel?: string
  hasPrev?: boolean
  hasNext?: boolean
  /** 若存在上层子弹窗（如标签编辑弹窗），屏蔽底层左右键切图与误关闭 */
  childModalOpen?: boolean
  maintenanceMode?: boolean
  /** 同范围刷新失败时锁定依赖旧页快照的标签编辑与单图补传重试 */
  refreshLocked?: boolean
  isRetrying?: boolean
  onOpenChange: (open: boolean) => void
  onPrev?: () => void
  onNext?: () => void
  onEditTags?: (item: GalleryImageItem) => void
  onRetrySync?: (rel: string) => void
  onOpenTaskInPending?: (taskId: string) => void
  /** C04 J08：从灯箱查看图片对应的调用记录/历史执行来源 */
  onViewSource?: (source: {
    callId?: string
    legacyTaskId?: string
    sourceKind?: 'call' | 'legacy_task' | 'admin_diagnostic'
  }) => void
  /** C05 J09：从灯箱跳转至存储管理同步队列精确定位同图同节点 */
  onInspectStorageSync?: (target: {
    rel: string
    nodeId?: string
    taskId?: string
  }) => void
}

async function copyTextSafe(text: string): Promise<boolean> {
  if (!text) return false
  if (
    typeof navigator !== 'undefined' &&
    navigator.clipboard &&
    typeof navigator.clipboard.writeText === 'function'
  ) {
    try {
      await navigator.clipboard.writeText(text)
      return true
    } catch {
      // 回落到临时文本域复制
    }
  }
  if (typeof document === 'undefined') return false
  const textarea = document.createElement('textarea')
  textarea.value = text
  textarea.setAttribute('readonly', '')
  textarea.style.position = 'fixed'
  textarea.style.opacity = '0'
  document.body.appendChild(textarea)
  textarea.select()
  try {
    return document.execCommand('copy')
  } catch {
    return false
  } finally {
    textarea.remove()
  }
}

/**
 * 图库受控原图灯箱预览弹窗：
 * - 强制经 `PrivateMediaImage(kind="original", lazy=false)` 读取同源原图，失败时绝不以缩略图冒充原件；
 * - 关闭、切图或会话切换自动销毁 Blob URL；
 * - 仅允许对真实非空 `rel` 且命中当前页完整图库对象的图片打开单图标签编辑；
 * - 支持非表单输入态下键盘左右方向键切图，Esc 仅关闭顶层弹窗并回焦触发源。
 */
export function GalleryLightboxModal({
  open,
  item,
  positionLabel,
  hasPrev = false,
  hasNext = false,
  childModalOpen = false,
  maintenanceMode = false,
  refreshLocked = false,
  isRetrying = false,
  onOpenChange,
  onPrev,
  onNext,
  onEditTags,
  onRetrySync,
  onOpenTaskInPending,
  onViewSource,
  onInspectStorageSync,
}: GalleryLightboxModalProps) {
  const { dataSource } = useConsoleServices()
  const [copiedUrl, setCopiedUrl] = useState('')
  const [isDownloading, setIsDownloading] = useState(false)
  const [downloadError, setDownloadError] = useState('')
  const mountedRef = useRef(true)
  const copyTimerRef = useRef<number | null>(null)
  const downloadAbortRef = useRef<AbortController | null>(null)
  const returnFocusRef = useRef<HTMLElement | null>(null)
  const wasOpenRef = useRef(false)
  const handledCloseFocusRef = useRef(false)

  const effectiveOpen = open && item !== null

  const safeOriginalUrl = useMemo(() => {
    if (!item) return ''
    return resolveSafeOriginalMediaUrl(item.url, item.rel)
  }, [item])

  const originalFallbackLogicalPath = useMemo(() => {
    if (!item || !item.hasRealRel || !safeOriginalUrl) return null
    return buildPrivateMediaLogicalPathFromRel(item.rel, '/images/') || null
  }, [item, safeOriginalUrl])

  const copyableLink = useMemo(() => {
    if (!safeOriginalUrl) return ''
    return buildCopyablePrivateMediaLink(
      safeOriginalUrl,
      originalFallbackLogicalPath,
    )
  }, [safeOriginalUrl, originalFallbackLogicalPath])

  const isCopied = Boolean(copyableLink && copiedUrl === copyableLink)

  const clearTimersAndAborts = useCallback(() => {
    if (copyTimerRef.current !== null) {
      window.clearTimeout(copyTimerRef.current)
      copyTimerRef.current = null
    }
    downloadAbortRef.current?.abort()
    downloadAbortRef.current = null
  }, [])

  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
      clearTimersAndAborts()
    }
  }, [clearTimersAndAborts])

  useEffect(() => {
    if (effectiveOpen) {
      wasOpenRef.current = true
      handledCloseFocusRef.current = false
      return
    }
    clearTimersAndAborts()
    if (wasOpenRef.current) {
      wasOpenRef.current = false
      if (!handledCloseFocusRef.current) {
        handledCloseFocusRef.current = true
        const target = returnFocusRef.current
        returnFocusRef.current = null
        restoreModalReturnFocus(target)
      }
    }
  }, [effectiveOpen, clearTimersAndAborts])

  // 键盘左右方向键切图（严禁在输入框/子弹窗开启期间劫持键盘）
  useEffect(() => {
    if (!effectiveOpen || childModalOpen) return
    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.defaultPrevented || event.metaKey || event.ctrlKey || event.altKey) {
        return
      }
      if (isEditableKeyboardTarget(event.target)) return
      if (event.key === 'ArrowLeft' && hasPrev && onPrev) {
        event.preventDefault()
        setDownloadError('')
        onPrev()
      } else if (event.key === 'ArrowRight' && hasNext && onNext) {
        event.preventDefault()
        setDownloadError('')
        onNext()
      }
    }
    window.addEventListener('keydown', handleKeyDown)
    return () => window.removeEventListener('keydown', handleKeyDown)
  }, [effectiveOpen, childModalOpen, hasPrev, hasNext, onPrev, onNext])

  const handleCopyLink = useCallback(async () => {
    if (!copyableLink) {
      toast.error('缺少可验证的同源私有链接，无法复制')
      return
    }
    const ok = await copyTextSafe(copyableLink)
    if (!ok) {
      toast.error('复制私有链接失败，请检查浏览器剪贴板权限')
      return
    }
    setCopiedUrl(copyableLink)
    toast.success('同源私有图片链接已复制')
    if (copyTimerRef.current !== null) {
      window.clearTimeout(copyTimerRef.current)
    }
    copyTimerRef.current = window.setTimeout(() => {
      setCopiedUrl('')
      copyTimerRef.current = null
    }, 1800)
  }, [copyableLink])

  const handleDownload = useCallback(async () => {
    if (!item || isDownloading) return
    if (item.replica.isUnavailable || item.replica.isNodeDisabled) {
      toast.error('当前图片无可读副本，无法下载原图')
      return
    }
    if (!safeOriginalUrl) {
      setDownloadError('缺少合法同源原图地址，已拒绝下载（绝不回退缩略图）')
      toast.error('缺少合法同源原图地址，无法下载原图')
      return
    }

    setIsDownloading(true)
    setDownloadError('')
    downloadAbortRef.current?.abort()
    const controller = new AbortController()
    downloadAbortRef.current = controller

    try {
      await downloadPrivateMedia(dataSource, {
        url: safeOriginalUrl,
        fallbackLogicalPath: originalFallbackLogicalPath,
        filename: item.filename || item.name || 'jovemage-image.png',
        signal: controller.signal,
      })
      if (!mountedRef.current || controller.signal.aborted) return
      toast.success(`已开始下载原图 ${item.filename || item.name}`)
    } catch (err) {
      if (
        isAbortError(err) ||
        !mountedRef.current ||
        controller.signal.aborted
      ) {
        return
      }
      const msg =
        sanitizeSyncError(err instanceof Error ? err.message : '') ||
        '读取同源原图失败，无法下载（未回退缩略图）'
      setDownloadError(msg)
      toast.error(msg)
    } finally {
      if (downloadAbortRef.current === controller) {
        downloadAbortRef.current = null
      }
      if (mountedRef.current) {
        setIsDownloading(false)
      }
    }
  }, [
    dataSource,
    isDownloading,
    item,
    originalFallbackLogicalPath,
    safeOriginalUrl,
  ])

  const canRetrySync = typeof dataSource.retryStorageSync === 'function'

  const canEditTags = Boolean(item?.fullGalleryItem && item.hasRealRel && onEditTags)

  const mediaDisabled = Boolean(
    !item ||
      item.replica.isUnavailable ||
      item.replica.isNodeDisabled ||
      !safeOriginalUrl,
  )

  const mediaDisabledLabel = !item
    ? '当前不可读'
    : item.replica.isNodeDisabled
      ? '绑定的 WebDAV 节点已停用，原图暂不可读'
      : item.replica.isUnavailable
        ? '当前无可读原图副本'
        : '缺少合法同源原图地址，已拒绝加载'

  const handleDialogOpenChange = useCallback(
    (nextOpen: boolean) => {
      if (!nextOpen && childModalOpen) return
      onOpenChange(nextOpen)
    },
    [childModalOpen, onOpenChange],
  )

  return (
    <Dialog open={effectiveOpen} onOpenChange={handleDialogOpenChange}>
      <DialogContent
        side="center"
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
          if (childModalOpen) event.preventDefault()
        }}
        onPointerDownOutside={(event) => {
          if (childModalOpen) event.preventDefault()
        }}
        onInteractOutside={(event) => {
          if (childModalOpen) event.preventDefault()
        }}
        className="flex max-h-[92dvh] w-[min(1040px,calc(100vw-20px))] flex-col overflow-hidden p-0"
      >
        {item && (
          <>
            {/* 顶栏标题与切换控制 */}
            <header className="flex shrink-0 flex-wrap items-center justify-between gap-2 border-b border-[var(--border)] px-4 py-3 pr-12">
              <div className="min-w-0 flex-1 space-y-0.5">
                <div className="flex flex-wrap items-center gap-2">
                  <DialogTitle className="truncate text-[15px]">
                    {item.name}
                  </DialogTitle>
                  {positionLabel && (
                    <span className="text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                      {positionLabel}
                    </span>
                  )}
                  <Badge
                    variant={replicaToneToBadgeVariant(item.replica.tone)}
                    title={item.replica.tooltip}
                  >
                    {item.replica.label}
                  </Badge>
                </div>
                <DialogDescription
                  className={cn(
                    'truncate text-[11.5px]',
                    item.rel && 'font-mono-tech',
                  )}
                >
                  {item.rel || '仅任务产物只读视图'}
                </DialogDescription>
              </div>

              {(hasPrev || hasNext) && (
                <div className="flex items-center gap-1.5">
                  <Button
                    variant="outline"
                    size="icon-sm"
                    aria-label="上一张图片"
                    title="上一张（←）"
                    disabled={!hasPrev}
                    onClick={() => {
                      setDownloadError('')
                      onPrev?.()
                    }}
                  >
                    <ChevronLeft
                      className="size-4"
                      strokeWidth={1.75}
                      aria-hidden="true"
                    />
                  </Button>
                  <Button
                    variant="outline"
                    size="icon-sm"
                    aria-label="下一张图片"
                    title="下一张（→）"
                    disabled={!hasNext}
                    onClick={() => {
                      setDownloadError('')
                      onNext?.()
                    }}
                  >
                    <ChevronRight
                      className="size-4"
                      strokeWidth={1.75}
                      aria-hidden="true"
                    />
                  </Button>
                </div>
              )}
            </header>

            {/* 主体：左侧零色偏中性深暗房画布 (#14171d，去冗余内边框) + 右侧 divide-y 平铺分层信息栏 */}
            <div className="console-scroll grid min-h-0 flex-1 grid-cols-1 overflow-y-auto lg:grid-cols-[minmax(0,1fr)_308px] lg:overflow-hidden">
              <div
                data-slot="lightbox-darkroom"
                className="relative flex min-h-[280px] items-center justify-center bg-[#14171d] p-4 sm:min-h-[420px] sm:p-6 lg:min-h-0 lg:overflow-auto"
              >
                <PrivateMediaImage
                  key={`${item.rel || item.url}::${item.artifactImageIndex ?? 'page'}`}
                  src={safeOriginalUrl}
                  fallbackLogicalPath={originalFallbackLogicalPath}
                  kind="original"
                  lazy={false}
                  disabled={mediaDisabled}
                  disabledLabel={mediaDisabledLabel}
                  errorLabel="原图加载失败，未以缩略图替代原件"
                  alt={item.name}
                  className="h-full max-h-[72dvh] w-full border-0 bg-transparent text-[#e6e8ec]"
                  imgClassName="max-h-[72dvh] object-contain"
                />
              </div>

              <aside className="console-scroll flex min-w-0 flex-col justify-between border-t border-[var(--border)] bg-[var(--popover)] px-4 py-3.5 lg:overflow-y-auto lg:border-t-0 lg:border-l">
                <div className="divide-y divide-[var(--border)]">
                  {/* 快捷操作区 */}
                  <div className="space-y-2 pb-3.5">
                    <div className="flex flex-wrap gap-2">
                      <Button
                        variant="primary"
                        size="sm"
                        disabled={mediaDisabled || isDownloading}
                        aria-busy={isDownloading}
                        onClick={() => void handleDownload()}
                        className="flex-1"
                      >
                        {isDownloading ? (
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
                        <span>{isDownloading ? '下载中…' : '下载原图'}</span>
                      </Button>

                      <Button
                        variant="outline"
                        size="sm"
                        disabled={!copyableLink}
                        onClick={() => void handleCopyLink()}
                        className="flex-1"
                      >
                        {isCopied ? (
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
                        <span>{isCopied ? '已复制链接' : '复制私有链接'}</span>
                      </Button>
                    </div>

                    {onViewSource && (item.callId || item.taskId) && (
                      <Button
                        variant="outline"
                        size="sm"
                        data-testid="gallery-lightbox-view-source"
                        onClick={() =>
                          onViewSource({
                            ...(item.callId ? { callId: item.callId } : {}),
                            ...(item.taskId
                              ? { legacyTaskId: item.taskId }
                              : {}),
                            ...(item.sourceKind
                              ? { sourceKind: item.sourceKind }
                              : {}),
                          })
                        }
                        className="w-full"
                      >
                        <FileText
                          className="size-3.5"
                          strokeWidth={1.75}
                          aria-hidden="true"
                        />
                        <span>查看来源</span>
                      </Button>
                    )}

                    {canEditTags && item.fullGalleryItem ? (
                      <Button
                        variant="outline"
                        size="sm"
                        disabled={refreshLocked}
                        title={
                          refreshLocked
                            ? '当前页刷新失败，快照已陈旧，已锁定标签编辑，请刷新图库恢复'
                            : undefined
                        }
                        onClick={() => {
                          if (!refreshLocked) {
                            onEditTags?.(item.fullGalleryItem!)
                          }
                        }}
                        className="w-full"
                      >
                        <Tag
                          className="size-3.5"
                          strokeWidth={1.75}
                          aria-hidden="true"
                        />
                        <span>编辑标签</span>
                      </Button>
                    ) : (
                      <p className="text-[11.5px] leading-relaxed text-[var(--muted-foreground)]">
                        {item.hasRealRel
                          ? '当前产物未命中本页图库记录，仅支持只读预览与下载。'
                          : '该产物缺少图库索引路径，不支持单图标签编辑或补传重试。'}
                      </p>
                    )}

                    {item.replica.canRetry && (
                      <Button
                        variant="outline"
                        size="sm"
                        disabled={
                          !item.hasRealRel ||
                          !canRetrySync ||
                          isRetrying ||
                          maintenanceMode ||
                          refreshLocked
                        }
                        title={
                          !item.hasRealRel
                            ? '缺少图库索引路径，禁止发起补传重试'
                            : !canRetrySync
                              ? '当前数据源不支持重试补传'
                              : refreshLocked
                                ? '当前页刷新失败，快照已陈旧，已锁定补传重试，请刷新图库恢复'
                                : undefined
                        }
                        onClick={() => {
                          if (item.hasRealRel && !refreshLocked && onRetrySync) {
                            onRetrySync(item.rel)
                          }
                        }}
                        className="w-full"
                      >
                        {isRetrying ? (
                          <Loader2
                            className="size-3.5 animate-spin"
                            strokeWidth={1.75}
                            aria-hidden="true"
                          />
                        ) : (
                          <RotateCcw
                            className="size-3.5"
                            strokeWidth={1.75}
                            aria-hidden="true"
                          />
                        )}
                        <span>{isRetrying ? '提交补传中…' : '单图重试补传'}</span>
                      </Button>
                    )}

                    {onInspectStorageSync &&
                      item.hasRealRel &&
                      (item.replica.state === 'sync_failed' ||
                        item.replica.state === 'node_disabled' ||
                        item.replica.state === 'pending_sync' ||
                        item.replica.isUnavailable) && (
                        <Button
                          variant="outline"
                          size="sm"
                          data-testid="gallery-lightbox-inspect-sync"
                          onClick={() =>
                            onInspectStorageSync({
                              rel: item.rel,
                              ...(item.webdavNodeId
                                ? { nodeId: item.webdavNodeId }
                                : {}),
                              ...(item.taskId ? { taskId: item.taskId } : {}),
                            })
                          }
                          className="w-full"
                        >
                          <ExternalLink
                            className="size-3.5"
                            strokeWidth={1.75}
                            aria-hidden="true"
                          />
                          <span>查看同步队列</span>
                        </Button>
                      )}

                    {downloadError && (
                      <div
                        role="alert"
                        className="flex items-start gap-2 rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/60 px-2.5 py-2 text-[12px] text-[var(--foreground)]"
                      >
                        <AlertTriangle
                          className="mt-0.5 size-3.5 shrink-0 text-[var(--status-abnormal)]"
                          strokeWidth={1.75}
                          aria-hidden="true"
                        />
                        <span>{downloadError}</span>
                      </div>
                    )}
                  </div>

                  {/* 副本与存储状态（平铺无嵌套盒） */}
                  <div className="space-y-2 py-3.5 text-[12px]">
                    <p className="font-medium text-[var(--foreground)]">
                      副本与存储状态
                    </p>
                    <p className="leading-relaxed text-[var(--muted-foreground)]">
                      {item.replica.tooltip}
                    </p>
                    {item.replica.sanitizedError && (
                      <CollapsibleErrorBar
                        title="最近同步错误"
                        summary={item.replica.sanitizedError}
                        detail={item.replica.sanitizedError}
                        copyValue={item.replica.sanitizedError}
                        copyLabel="复制同步错误信息"
                        copiedText="已复制同步错误信息"
                        resetKey={`${item.rel}-${item.artifactImageIndex ?? 'page'}`}
                      />
                    )}
                  </div>

                  {/* 元信息明细（平铺 divide-y 无嵌套盒） */}
                  <dl className="divide-y divide-[var(--border)]/60 py-1.5 text-[12px]">
                    {item.channelId && (
                      <div className="flex items-center justify-between gap-2 py-2">
                        <dt className="text-[var(--muted-foreground)]">渠道</dt>
                        <dd className="font-medium text-[var(--foreground)]">
                          {formatGalleryChannelName(item.channelId)}
                          {item.lineId ? ` / ${item.lineId}` : ''}
                        </dd>
                      </div>
                    )}
                    {item.model && (
                      <div className="flex items-center justify-between gap-2 py-2">
                        <dt className="text-[var(--muted-foreground)]">模型</dt>
                        <dd className="font-mono-tech truncate text-right text-[var(--foreground)]">
                          {item.model}
                        </dd>
                      </div>
                    )}
                    {item.width && item.height && (
                      <div className="flex items-center justify-between gap-2 py-2">
                        <dt className="text-[var(--muted-foreground)]">分辨率</dt>
                        <dd className="num-tabular text-[var(--foreground)]">
                          {item.width} × {item.height}
                        </dd>
                      </div>
                    )}
                    {item.size !== null && (
                      <div className="flex items-center justify-between gap-2 py-2">
                        <dt className="text-[var(--muted-foreground)]">大小</dt>
                        <dd className="num-tabular text-[var(--foreground)]">
                          {formatGalleryBytes(item.size)}
                        </dd>
                      </div>
                    )}
                    {(item.createdAt || item.date) && (
                      <div className="flex items-center justify-between gap-2 py-2">
                        <dt className="text-[var(--muted-foreground)]">时间</dt>
                        <dd className="font-mono-tech num-tabular text-[var(--foreground)]">
                          {item.createdAt
                            ? formatUtc8DateTime(item.createdAt)
                            : item.date}
                        </dd>
                      </div>
                    )}
                    {item.webdavNodeId && (
                      <div className="flex items-center justify-between gap-2 py-2">
                        <dt className="text-[var(--muted-foreground)]">
                          远端节点
                        </dt>
                        <dd className="font-mono-tech truncate text-[var(--foreground)]">
                          {item.webdavNodeId}
                        </dd>
                      </div>
                    )}
                    {item.expiresInSeconds !== null && (
                      <div className="flex items-center justify-between gap-2 py-2">
                        <dt className="text-[var(--muted-foreground)]">
                          本地剩余保留
                        </dt>
                        <dd className="num-tabular text-[var(--foreground)]">
                          {formatReplicaDuration(item.expiresInSeconds)}
                        </dd>
                      </div>
                    )}
                    {item.remoteExpiresInSeconds !== null && (
                      <div className="flex items-center justify-between gap-2 py-2">
                        <dt className="text-[var(--muted-foreground)]">
                          远端剩余保留
                        </dt>
                        <dd className="num-tabular text-[var(--foreground)]">
                          {formatReplicaDuration(item.remoteExpiresInSeconds)}
                        </dd>
                      </div>
                    )}
                    {item.taskId && (
                      <div className="flex items-center justify-between gap-2 py-2">
                        <dt className="text-[var(--muted-foreground)]">任务 ID</dt>
                        <dd className="flex min-w-0 items-center gap-0.5">
                          <code className="font-mono-tech truncate text-[11px] text-[var(--foreground)]">
                            {item.taskId}
                          </code>
                          <CopyIconButton
                            value={item.taskId}
                            label="复制任务 ID"
                            copiedText="已复制任务 ID"
                            className="size-5"
                          />
                          {onOpenTaskInPending && (
                            <button
                              type="button"
                              aria-label="在待核验工作区查看该任务"
                              title="前往待核验工作区"
                              onClick={() => onOpenTaskInPending(item.taskId)}
                              className="inline-flex size-5 shrink-0 items-center justify-center rounded text-[var(--muted-foreground)] hover:bg-[var(--hover)] hover:text-[var(--foreground)] cursor-pointer"
                            >
                              <ExternalLink
                                className="size-3"
                                strokeWidth={1.75}
                                aria-hidden="true"
                              />
                            </button>
                          )}
                        </dd>
                      </div>
                    )}
                  </dl>

                  {/* 标签展示 */}
                  {item.fullGalleryItem && (
                    <div className="space-y-1.5 py-3.5">
                      <p className="text-[12px] font-medium text-[var(--foreground)]">
                        图片标签（{item.tags.length}）
                      </p>
                      {item.tags.length > 0 ? (
                        <div className="flex flex-wrap gap-1.5">
                          {item.tags.map((tag) => (
                            <Badge key={tag} variant="neutral">
                              {tag}
                            </Badge>
                          ))}
                        </div>
                      ) : (
                        <p className="text-[11.5px] text-[var(--muted-foreground)]">
                          暂无标签
                        </p>
                      )}
                    </div>
                  )}
                </div>

                <p className="pt-3 text-[11px] text-[var(--subtle-foreground)]">
                  按 Esc 关闭预览，左右方向键切换前后图片。
                </p>
              </aside>
            </div>
          </>
        )}
      </DialogContent>
    </Dialog>
  )
}
