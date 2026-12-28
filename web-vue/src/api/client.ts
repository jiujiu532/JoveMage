import axios, { type AxiosError, type AxiosInstance, type InternalAxiosRequestConfig } from 'axios'
import { resolveRuntimeApiBase } from '../lib/runtimePaths.ts'

/**
 * 单管理员会话客户端（Cookie + X-CSRF-Token）。
 *
 * 安全与幂等边界（R8 / R9 / design.md §2.4 / §6）：
 * 1. 严禁在 localStorage 保存登录密钥或任何 Bearer 令牌；浏览器仅通过同源 HttpOnly Cookie 维持会话。
 * 2. 内存保存服务端签发的 csrf_token，对所有写请求（POST / PUT / PATCH / DELETE）自动附加 X-CSRF-Token。
 * 3. 通用请求层严禁对创建密钥、轮换密钥、单图检测、备份恢复等任何写请求执行自动重试或重放。
 * 4. 401 失效严格按会话代次（sessionEpoch）单次合流：过时请求的迟到 401 绝不清除新会话或触发重登跳转。
 */

const CSRF_HEADER_NAME = 'X-CSRF-Token'
const MUTATING_METHODS = new Set(['POST', 'PUT', 'PATCH', 'DELETE'])

interface SessionTrackedRequestConfig extends InternalAxiosRequestConfig {
  __sessionEpoch?: number
}

let csrfToken = ''
let sessionEpoch = 0
let unauthorizedPromise: Promise<void> | null = null
let unauthorizedSourceEpoch: number | null = null

export function getCsrfToken(): string {
  return csrfToken
}

export function setCsrfToken(token: string | null | undefined): void {
  csrfToken = String(token || '').trim()
}

export function clearCsrfToken(): void {
  csrfToken = ''
}

export function getSessionEpoch(): number {
  return sessionEpoch
}

export function bumpSessionEpoch(): number {
  sessionEpoch += 1
  return sessionEpoch
}

type UnauthorizedHandler = () => void | Promise<void>

let unauthorizedHandler: UnauthorizedHandler | null = null

export function setUnauthorizedHandler(handler: UnauthorizedHandler | null) {
  unauthorizedHandler = handler
}

export interface ApiClientError extends Error {
  status?: number
  code?: string
  errorType?: string
  elapsedMs?: number
  retryAfterSecs?: number
  data?: unknown
}

function readClientRuntimeEnv(): { envApiUrl?: string; mountBase?: string } {
  const env = (
    typeof import.meta !== 'undefined'
    && (import.meta as { env?: Record<string, string | undefined> }).env
  ) || {}
  return {
    envApiUrl: env.VITE_API_URL,
    mountBase: env.BASE_URL,
  }
}

export const apiClient: AxiosInstance = axios.create({
  baseURL: resolveRuntimeApiBase(readClientRuntimeEnv()),
  timeout: 60000,
  withCredentials: true,
})

function extractRequestPath(rawUrl: string): string {
  const withoutHash = rawUrl.split('#', 1)[0] || ''
  return withoutHash.split('?', 1)[0] || ''
}

function handleUnauthorizedForEpoch(requestEpoch: number | undefined): Promise<void> | null {
  // 同代次并发 401 复用进行中的单次跳转 Promise，绝不重复触发 unauthorizedHandler
  if (unauthorizedPromise && requestEpoch !== undefined && requestEpoch === unauthorizedSourceEpoch) {
    return unauthorizedPromise
  }

  // 过时请求的迟到 401（例如登出、改密或重新登录后才到达的旧请求）直接忽略，严禁破坏当前会话
  if (requestEpoch !== undefined && requestEpoch !== sessionEpoch) {
    return null
  }

  const triggeredEpoch = sessionEpoch
  bumpSessionEpoch()
  clearCsrfToken()

  if (!unauthorizedHandler) {
    return null
  }

  if (!unauthorizedPromise) {
    unauthorizedSourceEpoch = triggeredEpoch
    const pending = Promise.resolve()
      .then(() => unauthorizedHandler?.())
      .catch(() => {})
      .finally(() => {
        if (unauthorizedPromise === pending) {
          unauthorizedPromise = null
          unauthorizedSourceEpoch = null
        }
      })
    unauthorizedPromise = pending
  }

  return unauthorizedPromise
}

function normalizeGenericServerError(message: string, status?: number) {
  const raw = String(message || '').trim()
  if (
    status
    && status >= 500
    && (
      !raw
      || /^internal server error$/i.test(raw)
      || /^request failed with status code 5\d\d$/i.test(raw)
    )
  ) {
    return `服务器内部错误（HTTP ${status}），请查看后端日志`
  }
  return raw || 'Request failed'
}

function extractErrorMeta(data: unknown): {
  code?: string
  errorType?: string
  elapsedMs?: number
  retryAfterSecs?: number
} {
  if (!data || typeof data !== 'object') return {}
  const payload = data as Record<string, any>
  const detail = payload.detail && typeof payload.detail === 'object' ? payload.detail : null
  const errObj = payload.error && typeof payload.error === 'object' ? payload.error : null
  const source = detail || errObj || payload

  const code = typeof source.code === 'string' ? source.code : undefined
  const errorType = typeof source.type === 'string' ? source.type : undefined
  const elapsedMs = Number.isFinite(Number(source.elapsed_ms)) ? Number(source.elapsed_ms) : undefined
  const retryAfterSecs = Number.isFinite(Number(source.retry_after_secs)) && Number(source.retry_after_secs) > 0
    ? Number(source.retry_after_secs)
    : undefined

  return { code, errorType, elapsedMs, retryAfterSecs }
}

function extractErrorMessage(data: unknown, fallback: string, status?: number) {
  if (typeof data === 'string') return normalizeGenericServerError(data, status)
  if (!data || typeof data !== 'object') return normalizeGenericServerError(fallback, status)

  const payload = data as Record<string, any>
  const detail = payload.detail
  if (typeof detail === 'string') return normalizeGenericServerError(detail, status)
  if (detail && typeof detail === 'object') {
    if (typeof detail.error === 'string') return normalizeGenericServerError(detail.error, status)
    if (typeof detail.message === 'string') return normalizeGenericServerError(detail.message, status)
  }
  if (payload.error && typeof payload.error === 'object' && typeof payload.error.message === 'string') {
    return normalizeGenericServerError(payload.error.message, status)
  }
  if (typeof payload.error === 'string') return normalizeGenericServerError(payload.error, status)
  if (typeof payload.message === 'string') return normalizeGenericServerError(payload.message, status)
  return normalizeGenericServerError(fallback, status)
}

apiClient.interceptors.request.use(
  (config) => {
    const tracked = config as SessionTrackedRequestConfig
    // 仅记录在客户端内存元数据中，绝不透传至服务端请求头或查询参数
    if (tracked.__sessionEpoch === undefined) {
      tracked.__sessionEpoch = sessionEpoch
    }
    const method = String(config.method || 'GET').toUpperCase()
    if (MUTATING_METHODS.has(method) && csrfToken) {
      config.headers.set(CSRF_HEADER_NAME, csrfToken)
    }
    return config
  },
  (error) => Promise.reject(error),
)

apiClient.interceptors.response.use(
  (response) => response.data,
  async (error: AxiosError) => {
    const status = error.response?.status
    const trackedConfig = error.config as SessionTrackedRequestConfig | undefined
    const requestPath = extractRequestPath(String(trackedConfig?.url || ''))
    const meta = extractErrorMeta(error.response?.data)
    const isAuthProbe = requestPath.endsWith('/auth/status') || requestPath.endsWith('/auth/setup')
    const isLoginRequest = requestPath.endsWith('/auth/login')
    const isLogoutRequest = requestPath.endsWith('/auth/logout')
    const isPasswordVerifyFailure = requestPath.endsWith('/api/auth/password') && meta.code === 'invalid_credentials'

    if (status === 401 && !isLoginRequest && !isLogoutRequest && !isAuthProbe && !isPasswordVerifyFailure) {
      const pendingUnauthorized = handleUnauthorizedForEpoch(trackedConfig?.__sessionEpoch)
      if (pendingUnauthorized) {
        await pendingUnauthorized
      }
    }

    const headerRetryAfter = Number(error.response?.headers?.['retry-after'])
    const retryAfterSecs = meta.retryAfterSecs
      ?? (Number.isFinite(headerRetryAfter) && headerRetryAfter > 0 ? Math.ceil(headerRetryAfter) : undefined)

    const errorMessage = extractErrorMessage(error.response?.data, error.message, status)
    const wrapped = new Error(errorMessage || 'Request failed') as ApiClientError
    wrapped.status = status
    wrapped.code = meta.code
    wrapped.errorType = meta.errorType
    wrapped.elapsedMs = meta.elapsedMs
    wrapped.retryAfterSecs = retryAfterSecs
    wrapped.data = error.response?.data
    return Promise.reject(wrapped)
  },
)

export default apiClient
