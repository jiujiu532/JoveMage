import * as React from 'react'
import { ImageOff, Loader2, ShieldAlert } from 'lucide-react'
import type {
  ConsoleDataSource,
  PrivateMediaBlobResult,
  PrivateMediaPriorityKind,
} from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import {
  composePrivateMediaUrl,
  isSafeInlineImageDataUrl,
} from '@/lib/mediaPaths'
import { cn } from '@/lib/utils'

export type PrivateMediaLoadState =
  | 'idle'
  | 'loading'
  | 'loaded'
  | 'error'
  | 'disabled'

export interface PrivateMediaImageProps {
  /** 主私有媒体地址或受控内联光栅图 data:image/*;base64,... */
  src?: string | null
  /** 主 URL 含未编码特殊字符时的受控逻辑路径回落 */
  fallbackLogicalPath?: string | null
  /** 通道优先级：thumbnail 走有界缩略图队列，original 走高优通道 */
  kind?: PrivateMediaPriorityKind
  /** 列表缩略图默认按可见视口懒触发，防止高流量单屏外无界拉取 */
  lazy?: boolean
  /** 不可读或节点已停用时直接渲染占位态，零网络请求 */
  disabled?: boolean
  disabledLabel?: string
  errorLabel?: string
  alt: string
  className?: string
  imgClassName?: string
  onLoadStateChange?: (state: PrivateMediaLoadState) => void
}

/**
 * 构造可安全复制的同源私有媒体绝对链接（绝不返回外部链接、未校验路径或凭据参数）。
 */
// eslint-disable-next-line react-refresh/only-export-components
export function buildCopyablePrivateMediaLink(
  rawUrl?: string | null,
  fallbackLogicalPath?: string | null,
): string {
  const composed = composePrivateMediaUrl(rawUrl, { fallbackLogicalPath })
  if (!composed) return ''
  if (typeof window !== 'undefined' && window.location?.origin) {
    return `${window.location.origin}${composed}`
  }
  return composed
}

function sanitizeDownloadFilename(name: string): string {
  const raw = String(name || '')
  let cleaned = ''
  for (let i = 0; i < raw.length; i += 1) {
    const ch = raw[i]!
    const code = raw.charCodeAt(i)
    if (
      code <= 0x1f ||
      code === 0x7f ||
      ch === '\\' ||
      ch === '/' ||
      ch === ':' ||
      ch === '*' ||
      ch === '?' ||
      ch === '"' ||
      ch === '<' ||
      ch === '>' ||
      ch === '|'
    ) {
      cleaned += '_'
    } else {
      cleaned += ch
    }
  }
  return cleaned.trim() || 'jovemage-image.png'
}

/**
 * 通过同源受控二进制通道下载私有原图，完成后立即释放临时 Blob URL。
 * 绝不回退缩略图，绝不直连远端存储或附带应用 Key。
 */
// eslint-disable-next-line react-refresh/only-export-components
export async function downloadPrivateMedia(
  dataSource: ConsoleDataSource,
  options: {
    url?: string | null
    fallbackLogicalPath?: string | null
    filename: string
    signal?: AbortSignal
  },
): Promise<void> {
  if (!dataSource.fetchPrivateMediaBlob) {
    throw new Error('当前数据源不支持受控私有媒体下载')
  }
  const target =
    (options.url ?? '').trim() || (options.fallbackLogicalPath ?? '').trim()
  if (!target) {
    throw new Error('缺少可验证的私有媒体路径，无法下载原图')
  }
  const result = await dataSource.fetchPrivateMediaBlob(target, {
    kind: 'original',
    fallbackLogicalPath: options.fallbackLogicalPath,
    signal: options.signal,
  })
  try {
    const anchor = document.createElement('a')
    anchor.href = result.objectUrl
    anchor.download = sanitizeDownloadFilename(options.filename)
    anchor.rel = 'noopener noreferrer'
    anchor.style.display = 'none'
    document.body.appendChild(anchor)
    anchor.click()
    anchor.remove()
  } finally {
    // 延后一个事件循环释放，避免部分浏览器尚未接管下载流即销毁 Object URL
    window.setTimeout(() => {
      result.revoke()
    }, 1000)
  }
}

interface AsyncMediaRecord {
  readonly requestKey: string
  readonly status: 'loaded' | 'error'
  readonly objectUrl: string | null
}

/**
 * 受控私有媒体图片组件（供日志详情预览、任务产物预览、图库缩略图/灯箱、诊断结果复用）：
 * - 严格经 `dataSource.fetchPrivateMediaBlob` 同源校验 MIME 并禁止不受控重定向；
 * - 列表缩略图按视口可见性懒触发，结合底层并发上限控制请求规模；
 * - 卸载、换图、会话换代或 `pagehide` 立即中止并释放 Blob URL，绝不以缩略图冒充原图。
 */
export function PrivateMediaImage({
  src,
  fallbackLogicalPath,
  kind = 'thumbnail',
  lazy = kind === 'thumbnail',
  disabled = false,
  disabledLabel = '当前不可读',
  errorLabel = '图片加载失败',
  alt,
  className,
  imgClassName,
  onLoadStateChange,
}: PrivateMediaImageProps) {
  const { dataSource } = useConsoleServices()
  const session = useAuthSession()
  const containerRef = React.useRef<HTMLDivElement | null>(null)
  const [observedInView, setObservedInView] = React.useState(false)
  const [asyncRecord, setAsyncRecord] = React.useState<AsyncMediaRecord | null>(
    null,
  )
  const [brokenUrl, setBrokenUrl] = React.useState<string | null>(null)

  const supportsObserver = typeof IntersectionObserver !== 'undefined'
  const effectiveInView =
    !lazy || disabled || !supportsObserver || observedInView

  React.useEffect(() => {
    if (!lazy || disabled || !supportsObserver || observedInView) {
      return
    }
    const el = containerRef.current
    if (!el) return
    const observer = new IntersectionObserver(
      (entries) => {
        if (entries.some((entry) => entry.isIntersecting)) {
          setObservedInView(true)
          observer.disconnect()
        }
      },
      { rootMargin: '160px' },
    )
    observer.observe(el)
    return () => observer.disconnect()
  }, [lazy, disabled, supportsObserver, observedInView])

  const trimmedSrc = (src ?? '').trim()
  const trimmedFallback = (fallbackLogicalPath ?? '').trim()
  const isInline = trimmedSrc.length > 0 && isSafeInlineImageDataUrl(trimmedSrc)
  const targetUrl = trimmedSrc || trimmedFallback
  const canFetchRemote =
    !disabled &&
    !isInline &&
    effectiveInView &&
    targetUrl.length > 0 &&
    typeof dataSource.fetchPrivateMediaBlob === 'function'

  const requestKey = canFetchRemote
    ? `${session.sessionEpoch}|${kind}|${trimmedSrc}|${trimmedFallback}`
    : ''

  React.useEffect(() => {
    if (!canFetchRemote || !requestKey || !dataSource.fetchPrivateMediaBlob) {
      return
    }
    let activeResult: PrivateMediaBlobResult | null = null
    let cancelled = false
    const controller = new AbortController()

    const releaseCurrent = () => {
      if (activeResult) {
        activeResult.revoke()
        activeResult = null
      }
    }

    const handlePageHide = () => {
      cancelled = true
      controller.abort()
      releaseCurrent()
      setAsyncRecord(null)
    }

    if (typeof window !== 'undefined') {
      window.addEventListener('pagehide', handlePageHide)
    }

    void dataSource
      .fetchPrivateMediaBlob(targetUrl, {
        kind,
        fallbackLogicalPath: trimmedFallback || null,
        signal: controller.signal,
      })
      .then((res) => {
        if (cancelled || controller.signal.aborted) {
          res.revoke()
          return
        }
        activeResult = res
        setAsyncRecord({
          requestKey,
          status: 'loaded',
          objectUrl: res.objectUrl,
        })
      })
      .catch(() => {
        if (cancelled || controller.signal.aborted) {
          return
        }
        setAsyncRecord({
          requestKey,
          status: 'error',
          objectUrl: null,
        })
      })

    return () => {
      cancelled = true
      controller.abort()
      if (typeof window !== 'undefined') {
        window.removeEventListener('pagehide', handlePageHide)
      }
      releaseCurrent()
    }
  }, [
    canFetchRemote,
    dataSource,
    kind,
    requestKey,
    targetUrl,
    trimmedFallback,
  ])

  const matchedAsync =
    requestKey && asyncRecord?.requestKey === requestKey ? asyncRecord : null

  const candidateSrc = disabled
    ? null
    : isInline
      ? trimmedSrc
      : matchedAsync?.status === 'loaded'
        ? matchedAsync.objectUrl
        : null

  const isImgBroken = Boolean(candidateSrc && brokenUrl === candidateSrc)
  const effectiveSrc = isImgBroken ? null : candidateSrc

  let loadState: PrivateMediaLoadState
  if (disabled) {
    loadState = 'disabled'
  } else if (isImgBroken) {
    loadState = 'error'
  } else if (isInline) {
    loadState = 'loaded'
  } else if (!effectiveInView) {
    loadState = 'idle'
  } else if (!targetUrl || typeof dataSource.fetchPrivateMediaBlob !== 'function') {
    loadState = 'error'
  } else if (matchedAsync?.status === 'loaded' && effectiveSrc) {
    loadState = 'loaded'
  } else if (matchedAsync?.status === 'error') {
    loadState = 'error'
  } else {
    loadState = 'loading'
  }

  React.useEffect(() => {
    onLoadStateChange?.(loadState)
  }, [loadState, onLoadStateChange])

  return (
    <div
      ref={containerRef}
      data-media-state={loadState}
      className={cn(
        'relative flex items-center justify-center overflow-hidden bg-[var(--elevated)]/60 text-[var(--muted-foreground)]',
        className,
      )}
    >
      {loadState === 'disabled' ? (
        <div className="flex flex-col items-center justify-center gap-1.5 px-3 py-4 text-center text-[12px]">
          <ShieldAlert className="size-5 shrink-0 opacity-75" aria-hidden="true" />
          <span>{disabledLabel}</span>
        </div>
      ) : loadState === 'error' ? (
        <div className="flex flex-col items-center justify-center gap-1.5 px-3 py-4 text-center text-[12px]">
          <ImageOff className="size-5 shrink-0 opacity-75" aria-hidden="true" />
          <span>{errorLabel}</span>
        </div>
      ) : effectiveSrc ? (
        <img
          src={effectiveSrc}
          alt={alt}
          draggable={false}
          className={cn('h-full w-full object-contain', imgClassName)}
          onError={() => {
            setBrokenUrl(effectiveSrc)
          }}
        />
      ) : (
        <div
          className="flex flex-col items-center justify-center gap-1.5 px-3 py-4 text-[12px]"
          aria-label="正在加载受控私有图片"
        >
          <Loader2
            className="size-4 animate-spin opacity-70"
            aria-hidden="true"
          />
        </div>
      )}
    </div>
  )
}
