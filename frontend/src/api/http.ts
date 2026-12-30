import { ConsoleServiceError, type ConsoleErrorInfo } from '@/contracts/console'
import {
  buildAdminApiUrl,
  readBrowserRuntimePathEnv,
  resolveSameOriginApiBase,
} from '@/lib/runtimePaths'
import { parseApiErrorEnvelope } from './schemas'

export const DEFAULT_READ_TIMEOUT_MS = 30_000
export const DEFAULT_WRITE_TIMEOUT_MS = 45_000

export type HttpMethod = 'GET' | 'HEAD' | 'POST' | 'PUT' | 'PATCH' | 'DELETE'

const WRITE_METHODS = new Set<HttpMethod>(['POST', 'PUT', 'PATCH', 'DELETE'])

/**
 * 不走通用受保护 401 失效钩子的路径集合：
 * - /auth/setup、/auth/status、/auth/login、/auth/logout 各自处理自身状态；
 * - /api/auth/password 在 code === 'invalid_credentials' 时表示当前密码错误而非会话失效。
 */
const UNAUTHORIZED_HOOK_EXEMPT_PATHS = new Set<string>([
  '/auth/setup',
  '/auth/status',
  '/auth/login',
  '/auth/logout',
])

export function createAbortError(message = '请求已取消'): DOMException {
  return new DOMException(message, 'AbortError')
}

export function isAbortError(err: unknown): boolean {
  if (!err || typeof err !== 'object') return false
  if (err instanceof DOMException && err.name === 'AbortError') return true
  const maybeError = err as { name?: unknown }
  return maybeError.name === 'AbortError'
}

export function toConsoleErrorInfo(err: unknown): ConsoleErrorInfo {
  if (err instanceof ConsoleServiceError) {
    return {
      kind: err.kind,
      status: err.status,
      code: err.code ?? null,
      message: err.message,
      retryAfterSeconds: err.retryAfterSeconds ?? null,
      outcomeUnknown: err.outcomeUnknown,
      conflictGeneration: err.conflictGeneration ?? null,
    }
  }
  return {
    kind: 'unknown',
    code: null,
    message: '请求未能完成，请稍后重试。',
    retryAfterSeconds: null,
    outcomeUnknown: false,
    conflictGeneration: null,
  }
}

export interface AdminHttpClientOptions {
  /** 显式同源 API 前缀（如 '' 或 '/jovemage'）；优先于 envApiUrl / mountBase */
  apiBase?: string | null
  envApiUrl?: string | null
  mountBase?: string | null
  currentOrigin?: string | null
  fetchImpl?: typeof fetch
  readTimeoutMs?: number
  writeTimeoutMs?: number
  getSessionEpoch?: () => number
  onUnauthorized?: (requestEpoch: number) => void
}

export interface AdminRequestOptions {
  method?: HttpMethod
  query?: Record<string, string | number | boolean | null | undefined>
  body?: unknown
  /** 仅写请求附加 X-CSRF-Token，绝不写入存储或日志 */
  csrfToken?: string
  signal?: AbortSignal
  timeoutMs?: number
  sessionEpoch?: number
  skipUnauthorizedHook?: boolean
}

export interface AdminHttpResponse<T = unknown> {
  status: number
  data: T
  headers: Headers
}

export interface AdminHttpClient {
  readonly apiBase: string
  request: <T = unknown>(
    path: string,
    options?: AdminRequestOptions,
  ) => Promise<AdminHttpResponse<T>>
  get: <T = unknown>(
    path: string,
    options?: Omit<AdminRequestOptions, 'method' | 'body' | 'csrfToken'>,
  ) => Promise<AdminHttpResponse<T>>
  post: <T = unknown>(
    path: string,
    options?: Omit<AdminRequestOptions, 'method'>,
  ) => Promise<AdminHttpResponse<T>>
}

function normalizeRoutePath(path: string): string {
  const trimmed = path.trim()
  if (trimmed.length <= 1) return trimmed || '/'
  return trimmed.replace(/\/+$/, '')
}

function shouldTriggerUnauthorizedHook(
  path: string,
  errorCode: string | null,
  skipUnauthorizedHook?: boolean,
): boolean {
  if (skipUnauthorizedHook) return false
  const normalized = normalizeRoutePath(path)
  if (UNAUTHORIZED_HOOK_EXEMPT_PATHS.has(normalized)) {
    return false
  }
  if (normalized === '/api/auth/password' && errorCode === 'invalid_credentials') {
    return false
  }
  return true
}

function resolveClientApiBase(options?: AdminHttpClientOptions): string {
  const browserEnv = readBrowserRuntimePathEnv()
  const mountBase = options?.mountBase ?? browserEnv.mountBase
  const currentOrigin = options?.currentOrigin ?? browserEnv.currentOrigin

  if (options?.apiBase !== undefined) {
    const rawBase = String(options.apiBase ?? '').trim()
    if (!rawBase || rawBase === '/') {
      return ''
    }
    return resolveSameOriginApiBase({
      envApiUrl: rawBase,
      mountBase,
      currentOrigin,
    })
  }

  const envApiUrl =
    options?.envApiUrl !== undefined ? options.envApiUrl : browserEnv.envApiUrl
  return resolveSameOriginApiBase({
    envApiUrl,
    mountBase,
    currentOrigin,
  })
}

/**
 * 构造同源管理端 HTTP 客户端：
 * - 强校验同源 API 基址，拒绝跨源 VITE_API_URL；
 * - 固定 credentials: 'same-origin'、cache: 'no-store'、Accept: 'application/json'；
 * - 严禁手动设置 Origin 头或 Authorization: Bearer 头；
 * - 错误对象绝不携带请求体密码、连接串、原始响应正文或完整请求 URL。
 */
export function createAdminHttpClient(
  options?: AdminHttpClientOptions,
): AdminHttpClient {
  const apiBase = resolveClientApiBase(options)
  const readTimeoutMs = options?.readTimeoutMs ?? DEFAULT_READ_TIMEOUT_MS
  const writeTimeoutMs = options?.writeTimeoutMs ?? DEFAULT_WRITE_TIMEOUT_MS

  async function request<T = unknown>(
    path: string,
    reqOptions?: AdminRequestOptions,
  ): Promise<AdminHttpResponse<T>> {
    const method: HttpMethod = reqOptions?.method ?? 'GET'
    const isWrite = WRITE_METHODS.has(method)
    const callerSignal = reqOptions?.signal

    if (callerSignal?.aborted) {
      throw createAbortError()
    }

    const requestEpoch =
      reqOptions?.sessionEpoch ?? options?.getSessionEpoch?.() ?? 0
    const url = buildAdminApiUrl(path, {
      apiBase,
      query: reqOptions?.query,
    })

    // 严格白名单请求头：绝不手动设置 Origin，绝不设置 Authorization
    const headers = new Headers()
    headers.set('Accept', 'application/json')

    let serializedBody: string | undefined
    if (reqOptions?.body !== undefined) {
      headers.set('Content-Type', 'application/json')
      serializedBody = JSON.stringify(reqOptions.body)
    }

    if (isWrite && reqOptions?.csrfToken) {
      const trimmedCsrf = reqOptions.csrfToken.trim()
      if (trimmedCsrf.length > 0) {
        headers.set('X-CSRF-Token', trimmedCsrf)
      }
    }

    const effectiveTimeoutMs =
      reqOptions?.timeoutMs ?? (isWrite ? writeTimeoutMs : readTimeoutMs)
    const fetchFn = options?.fetchImpl ?? globalThis.fetch

    const controller = new AbortController()
    let callerAborted = false
    let timedOut = false

    const onCallerAbort = () => {
      callerAborted = true
      controller.abort()
    }

    if (callerSignal) {
      callerSignal.addEventListener('abort', onCallerAbort, { once: true })
    }

    const timeoutHandle =
      effectiveTimeoutMs > 0
        ? globalThis.setTimeout(() => {
            timedOut = true
            controller.abort()
          }, effectiveTimeoutMs)
        : null

    let response: Response
    let rawText: string

    try {
      response = await fetchFn(url, {
        method,
        headers,
        body: serializedBody,
        credentials: 'same-origin',
        cache: 'no-store',
        signal: controller.signal,
      })
      rawText = await response.text()
    } catch {
      if (callerAborted || callerSignal?.aborted) {
        throw createAbortError()
      }
      if (timedOut) {
        throw new ConsoleServiceError({
          kind: 'network_unknown',
          code: 'request_timeout',
          message: '请求超时，无法确认服务端是否已处理，请重新核查状态后再操作。',
          outcomeUnknown: true,
        })
      }
      throw new ConsoleServiceError({
        kind: 'network_unknown',
        code: 'network_error',
        message: '网络连接中断，无法确认服务端是否已处理，请先重新核查状态。',
        outcomeUnknown: true,
      })
    } finally {
      if (timeoutHandle !== null) {
        globalThis.clearTimeout(timeoutHandle)
      }
      if (callerSignal) {
        callerSignal.removeEventListener('abort', onCallerAbort)
      }
    }

    if (callerAborted || callerSignal?.aborted) {
      throw createAbortError()
    }

    let parsedBody: unknown = undefined
    let jsonParseFailed = false

    if (rawText.trim().length > 0) {
      try {
        parsedBody = JSON.parse(rawText) as unknown
      } catch {
        jsonParseFailed = true
      }
    }

    if (!response.ok) {
      const safeErr = parseApiErrorEnvelope(
        response.status,
        jsonParseFailed ? undefined : parsedBody,
        response.headers.get('Retry-After'),
      )

      if (
        response.status === 401 &&
        options?.onUnauthorized &&
        shouldTriggerUnauthorizedHook(
          path,
          safeErr.code,
          reqOptions?.skipUnauthorizedHook,
        )
      ) {
        options.onUnauthorized(requestEpoch)
      }

      // 写请求遭遇 502/504 网关异常、非 JSON 5xx、空体 5xx 或无明确业务错误码的 5xx 时，
      // 无法判定服务端是否已落盘，必须标为结果未知；
      // 显式 JSON 4xx/500/503 业务拒绝（如 maintenance_mode / setup_required / api_keys_write_failed / proxy_write_failed / reference_check_failed）保持 outcomeUnknown=false。
      const isEmptyBody = rawText.trim().length === 0
      const writeOutcomeUnknown =
        isWrite &&
        (response.status === 502 ||
          response.status === 504 ||
          (response.status >= 500 &&
            (jsonParseFailed || isEmptyBody || safeErr.code === null)))

      throw new ConsoleServiceError({
        kind: safeErr.kind,
        status: safeErr.status,
        code: safeErr.code,
        message:
          writeOutcomeUnknown && safeErr.code === null
            ? '网关或服务端响应异常，无法确认本次写操作是否已生效，请先刷新核查状态，切勿直接重发。'
            : safeErr.message,
        retryAfterSeconds: safeErr.retryAfterSeconds,
        outcomeUnknown: writeOutcomeUnknown,
        conflictGeneration: safeErr.conflictGeneration,
      })
    }

    if (jsonParseFailed) {
      if (isWrite) {
        throw new ConsoleServiceError({
          kind: 'network_unknown',
          status: response.status,
          code: 'invalid_write_response',
          message:
            '服务端返回了非预期的响应格式，无法确认本次写操作是否已生效，请先刷新核查当前状态，切勿直接重发。',
          outcomeUnknown: true,
        })
      }
      throw new ConsoleServiceError({
        kind: 'server_error',
        status: response.status,
        code: 'invalid_response',
        message: '服务端返回了非预期的响应格式，请稍后重试。',
        outcomeUnknown: false,
      })
    }

    return {
      status: response.status,
      data: parsedBody as T,
      headers: response.headers,
    }
  }

  return {
    apiBase,
    request,
    get: <T = unknown>(
      path: string,
      reqOptions?: Omit<AdminRequestOptions, 'method' | 'body' | 'csrfToken'>,
    ) => request<T>(path, { ...reqOptions, method: 'GET' }),
    post: <T = unknown>(
      path: string,
      reqOptions?: Omit<AdminRequestOptions, 'method'>,
    ) => request<T>(path, { ...reqOptions, method: 'POST' }),
  }
}
