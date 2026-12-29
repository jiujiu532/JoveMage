/**
 * 部署挂载基址、同源 API 基址解析与后端保留命名空间判定（纯函数模块，供路由、API 与测试共用）。
 *
 * 安全不变量（F1 design.md §2 / §3）：
 * 1. `BASE_URL` 仅规范化与拼接一次，杜绝 `/jovemage/jovemage/...` 双前缀；
 * 2. 管理端接口严格同源：兼容相对路径或与当前页面完全同源的 `VITE_API_URL`，明确拒绝跨源管理地址；
 * 3. 保留后端命名空间（/v1、/api、/auth、/health、/public、/version、/images、/image-thumbnails）严禁作为前端路由目标。
 */

export const RESERVED_BACKEND_PREFIXES = [
  '/v1',
  '/api',
  '/auth',
  '/health',
  '/public',
  '/version',
  '/images',
  '/image-thumbnails',
] as const

const ENCODED_TRAVERSAL_OR_SEP_RE = /%(?:2f|5c|2e|0[0-9a-f]|1[0-9a-f]|7f)/i
const URL_SCHEME_RE = /^[a-z][a-z0-9+.-]*:/i

function hasControlChar(value: string): boolean {
  for (let i = 0; i < value.length; i += 1) {
    const code = value.charCodeAt(i)
    if (code <= 0x1f || code === 0x7f) {
      return true
    }
  }
  return false
}

/**
 * 规范化应用挂载基址（对应 Vite `BASE_URL`），始终返回以 `/` 开头且以 `/` 结尾的路径。
 * 非法或含协议、反斜杠、点段、控制字符的基址安全回落到 `/`。
 */
export function normalizeMountBase(rawBase?: string | null): string {
  const trimmed = String(rawBase ?? '/').trim()
  if (!trimmed || trimmed === '/' || trimmed === '.' || trimmed === './') {
    return '/'
  }
  if (
    hasControlChar(trimmed) ||
    trimmed.includes('\\') ||
    trimmed.includes('?') ||
    trimmed.includes('#') ||
    trimmed.startsWith('//') ||
    URL_SCHEME_RE.test(trimmed)
  ) {
    return '/'
  }
  const withLeading = trimmed.startsWith('/') ? trimmed : `/${trimmed}`
  const collapsed = withLeading.replace(/\/{2,}/g, '/')
  const segments = collapsed.split('/').filter(Boolean)
  if (
    segments.some(
      (seg) =>
        seg === '.' || seg === '..' || ENCODED_TRAVERSAL_OR_SEP_RE.test(seg),
    )
  ) {
    return '/'
  }
  if (segments.length === 0) return '/'
  return `/${segments.join('/')}/`
}

/**
 * 返回不带尾部斜杠的挂载前缀：根路径 `/` 返回 `''`，`/jovemage/` 返回 `'/jovemage'`。
 */
export function mountBasePrefix(rawBase?: string | null): string {
  const normalized = normalizeMountBase(rawBase)
  return normalized === '/' ? '' : normalized.slice(0, -1)
}

/**
 * 从浏览器 pathname 按严格路径边界剥离挂载基址，返回以 `/` 开头的应用相对路径。
 */
export function stripMountBase(
  pathname: string,
  rawBase?: string | null,
): { matched: boolean; appPath: string } {
  const raw = String(pathname || '/')
  const prefix = mountBasePrefix(rawBase)
  if (!prefix) {
    return { matched: true, appPath: raw.startsWith('/') ? raw : `/${raw}` }
  }
  if (raw === prefix || raw === `${prefix}/`) {
    return { matched: true, appPath: '/' }
  }
  if (raw.startsWith(`${prefix}/`)) {
    return { matched: true, appPath: raw.slice(prefix.length) }
  }
  return { matched: false, appPath: raw.startsWith('/') ? raw : `/${raw}` }
}

/**
 * 将应用相对路径（可含 `?query` 与 `#hash`）拼接到挂载基址，不产生双斜杠或重复前缀。
 */
export function joinMountBase(appPath: string, rawBase?: string | null): string {
  const prefix = mountBasePrefix(rawBase)
  const raw = String(appPath || '/')
  const normalized = raw.startsWith('/') ? raw : `/${raw}`
  if (!prefix) return normalized
  return `${prefix}${normalized}`
}

/**
 * 判定路径是否命中后端保留命名空间（大小写不敏感）。
 */
export function isReservedBackendPath(pathname: string): boolean {
  const raw = String(pathname || '').trim().toLowerCase()
  if (!raw.startsWith('/')) return false
  return RESERVED_BACKEND_PREFIXES.some(
    (prefix) => raw === prefix || raw.startsWith(`${prefix}/`),
  )
}

export class CrossOriginAdminApiError extends Error {
  constructor(message = '管理端 API 地址必须与当前页面同源，已拒绝跨源配置') {
    super(message)
    this.name = 'CrossOriginAdminApiError'
  }
}

function normalizeRelativeApiPrefix(raw: string): string {
  if (
    hasControlChar(raw) ||
    raw.includes('\\') ||
    raw.includes('?') ||
    raw.includes('#') ||
    raw.includes('//')
  ) {
    throw new CrossOriginAdminApiError('管理端 API 基址格式无效')
  }
  const withLeading = raw.startsWith('/') ? raw : `/${raw}`
  const segments = withLeading.split('/').filter(Boolean)
  if (
    segments.some(
      (seg) =>
        seg === '.' || seg === '..' || ENCODED_TRAVERSAL_OR_SEP_RE.test(seg),
    )
  ) {
    throw new CrossOriginAdminApiError('管理端 API 基址包含非法路径段')
  }
  return segments.length === 0 ? '' : `/${segments.join('/')}`
}

/**
 * 解析并强校验同源管理端 API 基址：
 * - 未配置 `VITE_API_URL`：自动跟随 `BASE_URL` 挂载前缀（`/` -> `''`，`/jovemage/` -> `'/jovemage'`）；
 * - 相对路径 `VITE_API_URL`（如 `/jovemage` 或 `/`）：校验无点段/反斜杠/双斜杠后返回规范前缀；
 * - 绝对 `http(s)://` `VITE_API_URL`：仅允许与 `currentOrigin` 严格同源（scheme + host + port 一致），
 *   返回其同源相对路径前缀；跨源、非 http(s) 协议或携带 userinfo 一律抛出 `CrossOriginAdminApiError`。
 */
export function resolveSameOriginApiBase(options?: {
  envApiUrl?: string | null
  mountBase?: string | null
  currentOrigin?: string | null
}): string {
  const envApi = String(options?.envApiUrl ?? '').trim()
  if (!envApi) {
    return mountBasePrefix(options?.mountBase)
  }

  if (hasControlChar(envApi) || envApi.includes('\\') || envApi.startsWith('//')) {
    throw new CrossOriginAdminApiError('管理端 API 基址格式无效')
  }

  if (URL_SCHEME_RE.test(envApi)) {
    // 在 new URL() 折叠点段与多余斜杠前先拦截路径中的 .. / . / //
    const schemeEnd = envApi.indexOf('://')
    if (schemeEnd > 0) {
      const afterAuthorityIdx = envApi.indexOf('/', schemeEnd + 3)
      if (afterAuthorityIdx >= 0) {
        const rawPathPart = envApi.slice(afterAuthorityIdx)
        if (
          rawPathPart.includes('//') ||
          rawPathPart
            .split('/')
            .some(
              (seg) =>
                seg === '.' ||
                seg === '..' ||
                ENCODED_TRAVERSAL_OR_SEP_RE.test(seg),
            )
        ) {
          throw new CrossOriginAdminApiError('管理端 API 基址包含非法路径段')
        }
      }
    }
    let parsed: URL
    try {
      parsed = new URL(envApi)
    } catch {
      throw new CrossOriginAdminApiError('管理端 API 地址无法解析')
    }
    if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') {
      throw new CrossOriginAdminApiError('管理端 API 地址仅支持 http/https 协议')
    }
    if (parsed.username || parsed.password || parsed.search || parsed.hash) {
      throw new CrossOriginAdminApiError('管理端 API 基址禁止携带凭据、查询参数或片段')
    }
    const pageOrigin = String(
      options?.currentOrigin ??
        (typeof window !== 'undefined' ? window.location.origin : ''),
    ).trim()
    if (!pageOrigin || parsed.origin !== pageOrigin) {
      throw new CrossOriginAdminApiError(
        '管理端 API 地址必须与当前控制台页面同源，已拒绝跨源配置',
      )
    }
    return normalizeRelativeApiPrefix(parsed.pathname)
  }

  return normalizeRelativeApiPrefix(envApi)
}

/**
 * 统一构造同源管理端 API 请求 URL，保证挂载基址只拼接一次且不产生双斜杠。
 */
export function buildAdminApiUrl(
  apiPath: string,
  options?: {
    apiBase?: string | null
    envApiUrl?: string | null
    mountBase?: string | null
    currentOrigin?: string | null
    query?: Record<string, string | number | boolean | null | undefined>
  },
): string {
  const base =
    options?.apiBase !== undefined
      ? normalizeRelativeApiPrefix(String(options.apiBase ?? ''))
      : resolveSameOriginApiBase(options)

  const rawPath = String(apiPath || '').trim()
  if (!rawPath.startsWith('/') || rawPath.startsWith('//') || rawPath.includes('\\')) {
    throw new CrossOriginAdminApiError('API 路径必须为以单斜杠开头的规范路径')
  }
  const normalizedPath =
    rawPath.length > 1 ? rawPath.replace(/\/+$/, '') : rawPath

  let fullPath = base ? `${base}${normalizedPath}` : normalizedPath
  if (base && (normalizedPath === base || normalizedPath.startsWith(`${base}/`))) {
    fullPath = normalizedPath
  }

  if (!options?.query) {
    return fullPath
  }
  const params = new URLSearchParams()
  for (const [key, value] of Object.entries(options.query)) {
    if (value === undefined || value === null || value === '') continue
    params.set(key, String(value))
  }
  const qs = params.toString()
  return qs ? `${fullPath}?${qs}` : fullPath
}

export function readBrowserRuntimePathEnv(): {
  mountBase: string
  envApiUrl: string
  currentOrigin: string
} {
  const env =
    (typeof import.meta !== 'undefined' &&
      (import.meta as { env?: Record<string, string | undefined> }).env) ||
    {}
  return {
    mountBase: normalizeMountBase(env.BASE_URL || '/'),
    envApiUrl: String(env.VITE_API_URL || '').trim(),
    currentOrigin: typeof window !== 'undefined' ? window.location.origin : '',
  }
}
