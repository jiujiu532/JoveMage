import {
  ConsoleServiceError,
  type FetchPrivateMediaOptions,
  type PrivateMediaBlobResult,
  type PrivateMediaPriorityKind,
} from '@/contracts/console'
import { onForcedNavigationBypass } from '@/hooks/useUnsavedGuard'
import { composePrivateMediaUrl } from '@/lib/mediaPaths'
import { readBrowserRuntimePathEnv } from '@/lib/runtimePaths'
import {
  createAbortError,
  DEFAULT_READ_TIMEOUT_MS,
  isAbortError,
} from './http'
import { parseApiErrorEnvelope } from './schemas'

/** 受控同源私有媒体响应允许的光栅图 MIME 白名单（显式拒绝 image/svg+xml、text/html、application/json 等可执行或非图载荷） */
export const ALLOWED_PRIVATE_MEDIA_MIME_TYPES = [
  'image/png',
  'image/jpeg',
  'image/webp',
  'image/gif',
  'image/bmp',
  'image/avif',
] as const

export type AllowedPrivateMediaMimeType =
  (typeof ALLOWED_PRIVATE_MEDIA_MIME_TYPES)[number]

const ALLOWED_RASTER_MIME_SET: ReadonlySet<string> = new Set(
  ALLOWED_PRIVATE_MEDIA_MIME_TYPES,
)

export const DEFAULT_THUMBNAIL_CONCURRENCY = 6
export const DEFAULT_ORIGINAL_CONCURRENCY = 4

/** 全局活跃 Object URL 跟踪集合，供登出、401、会话切代与 pagehide 统一回收释放 */
const activeObjectUrls = new Set<string>()

let pageHideBound = false

function ensurePageHideCleanupBound(): void {
  if (pageHideBound) return
  pageHideBound = true
  if (
    typeof window !== 'undefined' &&
    typeof window.addEventListener === 'function'
  ) {
    window.addEventListener('pagehide', () => {
      revokeAllActivePrivateMediaUrls()
    })
  }
}

/**
 * 校验并归一化 HTTP `Content-Type` 为受支持光栅图主类型；
 * 显式拒绝 `image/svg+xml`、`text/html`、`application/json`、缺失类型或未知载荷。
 */
export function isAllowedRasterMimeType(
  rawHeader: string | null | undefined,
): rawHeader is AllowedPrivateMediaMimeType {
  return normalizeRasterMimeType(rawHeader) !== null
}

function normalizeRasterMimeType(
  rawHeader: string | null | undefined,
): AllowedPrivateMediaMimeType | null {
  if (typeof rawHeader !== 'string') return null
  const primary = (rawHeader.split(';')[0] ?? '').trim().toLowerCase()
  if (!primary || !ALLOWED_RASTER_MIME_SET.has(primary)) {
    return null
  }
  return primary as AllowedPrivateMediaMimeType
}

/**
 * 立即释放当前标签页通过受控私图通道创建的全部残留 Blob Object URL。
 * 供管理员退出登录、401 失效、会话切代与 `pagehide` 统一调用，确保跨会话零残留。
 */
export function revokeAllActivePrivateMediaUrls(): void {
  if (activeObjectUrls.size === 0) return
  const snapshot = Array.from(activeObjectUrls)
  activeObjectUrls.clear()
  for (const url of snapshot) {
    try {
      URL.revokeObjectURL(url)
    } catch {
      // 忽略单条 URL 释放异常，保证其余残留均被清理
    }
  }
}

/** 返回当前尚未释放的活跃私图 Object URL 数量（供单测与生命周期诊断核验）。 */
export function getActivePrivateMediaUrlCount(): number {
  return activeObjectUrls.size
}

// 订阅全局强制导航旁路（401、主动登出、改密重登）自动释放私图 Blob URL
onForcedNavigationBypass(() => {
  revokeAllActivePrivateMediaUrls()
})

interface QueuedSlotWaiter {
  resolve: () => void
  reject: (err: unknown) => void
  signal?: AbortSignal
  onAbort?: () => void
}

/**
 * 可取消有界并发通道：
 * - 队列等待期间收到 `AbortSignal` 立即出队并抛出 `AbortError`（绝不触达 `fetch`）；
 * - 释放槽位时按 FIFO 唤醒下一个未取消等待者。
 */
class BoundedConcurrencyLane {
  private activeCount = 0
  private readonly waiters: QueuedSlotWaiter[] = []
  private readonly maxConcurrency: number

  constructor(maxConcurrency: number) {
    this.maxConcurrency = Math.max(1, Math.trunc(maxConcurrency))
  }

  acquire(signal?: AbortSignal): Promise<() => void> {
    if (signal?.aborted) {
      return Promise.reject(createAbortError())
    }

    if (this.activeCount < this.maxConcurrency) {
      this.activeCount += 1
      return Promise.resolve(this.createRelease())
    }

    return new Promise<() => void>((resolve, reject) => {
      const waiter: QueuedSlotWaiter = {
        resolve: () => {
          this.activeCount += 1
          resolve(this.createRelease())
        },
        reject,
        signal,
      }

      if (signal) {
        const onAbort = () => {
          const idx = this.waiters.indexOf(waiter)
          if (idx >= 0) {
            this.waiters.splice(idx, 1)
          }
          reject(createAbortError())
        }
        waiter.onAbort = onAbort
        signal.addEventListener('abort', onAbort, { once: true })
      }

      this.waiters.push(waiter)
    })
  }

  private createRelease(): () => void {
    let released = false
    return () => {
      if (released) return
      released = true
      this.activeCount = Math.max(0, this.activeCount - 1)
      this.drainNext()
    }
  }

  private drainNext(): void {
    while (
      this.activeCount < this.maxConcurrency &&
      this.waiters.length > 0
    ) {
      const next = this.waiters.shift()!
      if (next.signal && next.onAbort) {
        next.signal.removeEventListener('abort', next.onAbort)
      }
      if (next.signal?.aborted) {
        next.reject(createAbortError())
        continue
      }
      next.resolve()
    }
  }
}

export interface PrivateMediaClientOptions {
  /** 同源 API/媒体前缀（如 '' 或 '/jovemage'）；优先于 envApiUrl / mountBase */
  apiBase?: string | null
  envApiUrl?: string | null
  mountBase?: string | null
  currentOrigin?: string | null
  fetchImpl?: typeof fetch
  readTimeoutMs?: number
  maxThumbnailConcurrency?: number
  maxOriginalConcurrency?: number
  getSessionEpoch?: () => number
  isAuthenticated?: () => boolean
  onUnauthorized?: (requestEpoch: number) => void
}

export interface PrivateMediaClient {
  fetchPrivateMediaBlob: (
    rawUrl: string,
    options?: FetchPrivateMediaOptions,
  ) => Promise<PrivateMediaBlobResult>
}

function inferPriorityKind(
  resolvedUrl: string,
  explicit?: PrivateMediaPriorityKind,
): PrivateMediaPriorityKind {
  if (explicit === 'thumbnail' || explicit === 'original') {
    return explicit
  }
  return resolvedUrl.includes('/image-thumbnails/') ? 'thumbnail' : 'original'
}

async function tryParseSafeJsonErrorBody(response: Response): Promise<unknown> {
  const ct = (response.headers.get('Content-Type') ?? '').toLowerCase()
  if (!ct.includes('application/json') && !ct.includes('+json')) {
    return undefined
  }
  try {
    const text = await response.text()
    if (!text.trim()) return undefined
    return JSON.parse(text) as unknown
  } catch {
    return undefined
  }
}

/**
 * 创建受控同源私有媒体二进制读取客户端：
 * - 发请求前强制经 `composePrivateMediaUrl` 归一化与同源/扩展名/凭据查询校验（非法零请求）；
 * - 固定 `credentials: 'same-origin'`、`cache: 'no-store'`、`redirect: 'manual'`，严禁跟随重定向；
 * - 2xx 强制校验光栅图 MIME 白名单，显式拒绝 `image/svg+xml`、`text/html`、`application/json` 等；
 * - 内置 `thumbnail`（默认并发 6）与 `original`（默认并发 4）双独立可取消有界通道，避免原图被缩略图队列饿死；
 * - 响应与 Blob 读取后复核 `sessionEpoch` 与 `AbortSignal`，杜绝跨会话泄露或过期 Object URL 泄漏。
 */
export function createPrivateMediaClient(
  options?: PrivateMediaClientOptions,
): PrivateMediaClient {
  ensurePageHideCleanupBound()

  const thumbnailLane = new BoundedConcurrencyLane(
    options?.maxThumbnailConcurrency ?? DEFAULT_THUMBNAIL_CONCURRENCY,
  )
  const originalLane = new BoundedConcurrencyLane(
    options?.maxOriginalConcurrency ?? DEFAULT_ORIGINAL_CONCURRENCY,
  )
  const timeoutMs = options?.readTimeoutMs ?? DEFAULT_READ_TIMEOUT_MS

  function resolvePathRuntime(fallbackLogicalPath?: string | null) {
    const env = readBrowserRuntimePathEnv()
    const currentOrigin =
      options?.currentOrigin !== undefined
        ? options.currentOrigin
        : env.currentOrigin

    if (options?.apiBase !== undefined) {
      const normalizedBase = String(options.apiBase ?? '').trim()
      return {
        mountBase:
          normalizedBase && normalizedBase !== '/' ? normalizedBase : '/',
        envApiUrl: '',
        currentOrigin,
        fallbackLogicalPath,
      }
    }

    return {
      mountBase:
        options?.mountBase !== undefined ? options.mountBase : env.mountBase,
      envApiUrl:
        options?.envApiUrl !== undefined ? options.envApiUrl : env.envApiUrl,
      currentOrigin,
      fallbackLogicalPath,
    }
  }

  async function fetchPrivateMediaBlob(
    rawUrl: string,
    reqOptions?: FetchPrivateMediaOptions,
  ): Promise<PrivateMediaBlobResult> {
    const callerSignal = reqOptions?.signal
    if (callerSignal?.aborted) {
      throw createAbortError()
    }

    // 1. 发请求前强制校验同源受控私图路径（非法/越源/含凭据/非光栅扩展名一律零请求拒绝）
    const safeUrl = composePrivateMediaUrl(
      rawUrl,
      resolvePathRuntime(reqOptions?.fallbackLogicalPath),
    )
    if (!safeUrl) {
      throw new ConsoleServiceError({
        kind: 'validation',
        code: 'invalid_media_url',
        message: '私有图片地址无效或不符合同源安全约束，已拒绝加载。',
        outcomeUnknown: false,
      })
    }

    // 2. 认证与代次前置核对（未认证零请求）
    if (options?.isAuthenticated && !options.isAuthenticated()) {
      throw new ConsoleServiceError({
        kind: 'unauthorized',
        status: 401,
        code: 'unauthorized',
        message: '未登录或管理员会话已失效，请重新登录',
        outcomeUnknown: false,
      })
    }

    const requestEpoch = options?.getSessionEpoch?.() ?? 0
    const isStaleSession = () => {
      if (
        options?.getSessionEpoch &&
        options.getSessionEpoch() !== requestEpoch
      ) {
        return true
      }
      if (options?.isAuthenticated && !options.isAuthenticated()) {
        return true
      }
      return false
    }

    const lane =
      inferPriorityKind(safeUrl, reqOptions?.kind) === 'original'
        ? originalLane
        : thumbnailLane

    const releaseSlot = await lane.acquire(callerSignal)

    const controller = new AbortController()
    let callerAborted = false
    let timedOut = false

    const onCallerAbort = () => {
      callerAborted = true
      controller.abort()
    }

    if (callerSignal) {
      if (callerSignal.aborted) {
        releaseSlot()
        throw createAbortError()
      }
      callerSignal.addEventListener('abort', onCallerAbort, { once: true })
    }

    const timeoutHandle =
      timeoutMs > 0
        ? globalThis.setTimeout(() => {
            timedOut = true
            controller.abort()
          }, timeoutMs)
        : null

    try {
      if (isStaleSession()) {
        throw createAbortError('会话已切换，已取消私有图片请求')
      }

      const fetchFn = options?.fetchImpl ?? globalThis.fetch
      const headers = new Headers()
      headers.set(
        'Accept',
        'image/avif,image/webp,image/png,image/jpeg,image/gif,image/bmp,*/*;q=0.1',
      )

      let response: Response
      try {
        response = await fetchFn(safeUrl, {
          method: 'GET',
          headers,
          credentials: 'same-origin',
          cache: 'no-store',
          redirect: 'manual',
          signal: controller.signal,
        })
      } catch (err) {
        if (callerAborted || callerSignal?.aborted || isAbortError(err)) {
          if (timedOut) {
            throw new ConsoleServiceError({
              kind: 'network_unknown',
              code: 'request_timeout',
              message: '私有图片读取超时，请稍后重试。',
              outcomeUnknown: false,
            })
          }
          throw createAbortError()
        }
        if (isStaleSession()) {
          throw createAbortError('会话已切换，已丢弃过期图片请求')
        }
        throw new ConsoleServiceError({
          kind: 'unavailable',
          code: 'media_network_error',
          message: '私有图片读取失败，请检查网络连接后重试。',
          outcomeUnknown: false,
        })
      }

      if (callerAborted || callerSignal?.aborted || isStaleSession()) {
        throw createAbortError('会话已切换或请求已取消')
      }

      // 3. 严格拒绝一切重定向（opaqueredirect / redirected / 3xx），绝不跟随不受控跳转
      if (
        response.type === 'opaqueredirect' ||
        response.redirected === true ||
        (response.status >= 300 && response.status < 400)
      ) {
        throw new ConsoleServiceError({
          kind: 'validation',
          status: response.status || 302,
          code: 'media_redirect_forbidden',
          message: '私有图片接口返回了不受控重定向，已拒绝跟随。',
          outcomeUnknown: false,
        })
      }

      // 4. 非 2xx 状态码处理（401 合流失效钩子；404 / 503 / 其他返回脱敏语义错误）
      if (response.status === 401) {
        options?.onUnauthorized?.(requestEpoch)
        throw new ConsoleServiceError({
          kind: 'unauthorized',
          status: 401,
          code: 'unauthorized',
          message: '未登录或管理员会话已失效，请重新登录',
          outcomeUnknown: false,
        })
      }

      if (!response.ok) {
        const parsedJson = await tryParseSafeJsonErrorBody(response)
        if (callerAborted || callerSignal?.aborted || isStaleSession()) {
          throw createAbortError('会话已切换或请求已取消')
        }
        const safeErr = parseApiErrorEnvelope(
          response.status,
          parsedJson,
          response.headers.get('Retry-After'),
          { path: '/api/images' },
        )
        if (response.status === 404) {
          throw new ConsoleServiceError({
            kind: 'validation',
            status: 404,
            code: safeErr.code ?? 'image_not_found',
            message: '图片文件不存在或无权访问。',
            outcomeUnknown: false,
          })
        }
        if (response.status === 503) {
          throw new ConsoleServiceError({
            kind: safeErr.code === 'maintenance_mode' ? 'maintenance' : 'unavailable',
            status: 503,
            code: safeErr.code ?? 'image_unavailable',
            message:
              safeErr.code !== null
                ? safeErr.message
                : '图片原文件当前不可用（本地缺失或远端存储暂不可达）。',
            outcomeUnknown: false,
          })
        }
        throw new ConsoleServiceError({
          kind: safeErr.kind,
          status: safeErr.status,
          code: safeErr.code,
          errorType: safeErr.errorType,
          elapsedMs: safeErr.elapsedMs,
          message: safeErr.message,
          retryAfterSeconds: safeErr.retryAfterSeconds,
          outcomeUnknown: false,
        })
      }

      // 5. 2xx 必须通过光栅图 MIME 白名单校验（严禁 image/svg+xml、text/html、application/json 或空类型）
      const contentType = normalizeRasterMimeType(
        response.headers.get('Content-Type'),
      )
      if (!contentType) {
        throw new ConsoleServiceError({
          kind: 'server_error',
          status: response.status,
          code: 'unsupported_media_type',
          message: '服务端返回的图片内容类型不受支持，已拒绝渲染。',
          outcomeUnknown: false,
        })
      }

      // 6. 读取二进制载荷并再次核对代次与取消状态，确认有效后才分配 Object URL
      let rawBlob: Blob
      try {
        rawBlob = await response.blob()
      } catch (err) {
        if (callerAborted || callerSignal?.aborted || isAbortError(err)) {
          if (timedOut) {
            throw new ConsoleServiceError({
              kind: 'network_unknown',
              code: 'request_timeout',
              message: '私有图片读取超时，请稍后重试。',
              outcomeUnknown: false,
            })
          }
          throw createAbortError()
        }
        throw new ConsoleServiceError({
          kind: 'unavailable',
          code: 'media_read_failed',
          message: '读取私有图片二进制流失败，请稍后重试。',
          outcomeUnknown: false,
        })
      }

      if (callerAborted || callerSignal?.aborted || isStaleSession()) {
        throw createAbortError('会话已切换，已丢弃过期图片数据')
      }

      if (rawBlob.size === 0) {
        throw new ConsoleServiceError({
          kind: 'server_error',
          status: response.status,
          code: 'empty_media_body',
          message: '服务端返回了空的图片载荷，已拒绝渲染。',
          outcomeUnknown: false,
        })
      }

      const blob =
        rawBlob.type === contentType
          ? rawBlob
          : new Blob([rawBlob], { type: contentType })
      const objectUrl = URL.createObjectURL(blob)
      activeObjectUrls.add(objectUrl)

      let revoked = false
      const revoke = () => {
        if (revoked) return
        revoked = true
        activeObjectUrls.delete(objectUrl)
        try {
          URL.revokeObjectURL(objectUrl)
        } catch {
          // 忽略释放异常
        }
      }

      return {
        blob,
        objectUrl,
        contentType,
        size: blob.size,
        revoke,
      }
    } finally {
      if (timeoutHandle !== null) {
        globalThis.clearTimeout(timeoutHandle)
      }
      if (callerSignal) {
        callerSignal.removeEventListener('abort', onCallerAbort)
      }
      releaseSlot()
    }
  }

  return {
    fetchPrivateMediaBlob,
  }
}
