/**
 * 部署挂载路径、API 同源基址与私有媒体逻辑路径校验（纯函数模块，供路由、API 与测试共用）。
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

const CONTROL_CHAR_RE = /[\u0000-\u001F\u007F]/
const ENCODED_TRAVERSAL_OR_SEP_RE = /%(?:2f|5c|2e|0[0-9a-f]|1[0-9a-f]|7f)/i
const URL_SCHEME_RE = /^[a-z][a-z0-9+.-]*:/i
const PRIVATE_MEDIA_EXT_RE = /\.(?:png|jpe?g|webp|gif|bmp|avif)$/i

/**
 * 规范化应用挂载基址（对应 Vite BASE_URL），始终返回以 `/` 开头且以 `/` 结尾的路径。
 * 非法或含协议/反斜杠/点段的基址安全回落到 `/`。
 */
export function normalizeMountBase(rawBase?: string | null): string {
  const trimmed = String(rawBase ?? '/').trim()
  if (!trimmed || trimmed === '/' || trimmed === '.' || trimmed === './') {
    return '/'
  }
  if (
    CONTROL_CHAR_RE.test(trimmed)
    || trimmed.includes('\\')
    || trimmed.includes('?')
    || trimmed.includes('#')
    || trimmed.startsWith('//')
    || URL_SCHEME_RE.test(trimmed)
  ) {
    return '/'
  }
  const withLeading = trimmed.startsWith('/') ? trimmed : `/${trimmed}`
  const collapsed = withLeading.replace(/\/{2,}/g, '/')
  const segments = collapsed.split('/').filter(Boolean)
  if (segments.some((seg) => seg === '.' || seg === '..' || ENCODED_TRAVERSAL_OR_SEP_RE.test(seg))) {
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
 * 从浏览器 pathname 中按严格路径边界剥离挂载基址，得到以 `/` 开头的应用相对路径。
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
 * 将应用相对路径（可含 `?query` 与 `#hash`）拼接到挂载基址，不产生双斜杠。
 */
export function joinMountBase(appPath: string, rawBase?: string | null): string {
  const prefix = mountBasePrefix(rawBase)
  const raw = String(appPath || '/')
  const normalized = raw.startsWith('/') ? raw : `/${raw}`
  if (!prefix) return normalized
  if (normalized === '/' || normalized.startsWith('/?') || normalized.startsWith('/#')) {
    return `${prefix}${normalized}`
  }
  return `${prefix}${normalized}`
}

/**
 * 判定路径是否命中后端保留命名空间。
 */
export function isReservedBackendPath(pathname: string): boolean {
  const raw = String(pathname || '').trim().toLowerCase()
  if (!raw.startsWith('/')) return false
  return RESERVED_BACKEND_PREFIXES.some(
    (prefix) => raw === prefix || raw.startsWith(`${prefix}/`),
  )
}

/**
 * 计算管理端 API 基址：
 * - 若显式配置 `VITE_API_URL`（非空），按显式配置使用并去尾斜杠；
 * - 否则自动跟随应用挂载前缀（根路径为 `''`，`/jovemage/` 为 `'/jovemage'`），避免重复拼接。
 */
export function resolveRuntimeApiBase(options?: {
  envApiUrl?: string | null
  mountBase?: string | null
}): string {
  const envApi = String(options?.envApiUrl ?? '').trim()
  if (envApi) {
    return envApi.replace(/\/+$/, '')
  }
  return mountBasePrefix(options?.mountBase)
}

/**
 * 严格校验应用逻辑私有媒体路径（仅允许 `/images/...` 与 `/image-thumbnails/...`）。
 */
export function isPrivateMediaLogicalPath(pathname: string): boolean {
  if (!pathname || CONTROL_CHAR_RE.test(pathname)) return false
  if (pathname.startsWith('//') || pathname.includes('\\')) return false
  if (ENCODED_TRAVERSAL_OR_SEP_RE.test(pathname)) return false
  if (!pathname.startsWith('/images/') && !pathname.startsWith('/image-thumbnails/')) {
    return false
  }
  const rest = pathname.startsWith('/images/')
    ? pathname.slice('/images/'.length)
    : pathname.slice('/image-thumbnails/'.length)
  if (!rest) return false
  const segments = pathname.split('/').slice(1)
  if (segments.some((seg) => !seg || seg === '.' || seg === '..')) {
    return false
  }
  const lastSegment = segments[segments.length - 1]
  // 校验末段受支持图片扩展名，避免含未编码 `#`/`?` 的文件名被截断成无扩展名路径后错误放行
  if (!PRIVATE_MEDIA_EXT_RE.test(lastSegment)) {
    return false
  }
  return true
}

function splitPathAndSearch(raw: string): { pathname: string; search: string } | null {
  if (CONTROL_CHAR_RE.test(raw)) return null
  const hashIdx = raw.indexOf('#')
  const withoutHash = hashIdx >= 0 ? raw.slice(0, hashIdx) : raw
  const queryIdx = withoutHash.indexOf('?')
  if (queryIdx < 0) {
    return { pathname: withoutHash, search: '' }
  }
  return {
    pathname: withoutHash.slice(0, queryIdx),
    search: withoutHash.slice(queryIdx),
  }
}

function extractTrustedOrigins(options?: {
  trustedOrigin?: string | null
  envApiUrl?: string | null
}): Set<string> {
  const origins = new Set<string>()
  const candidates = [options?.trustedOrigin, options?.envApiUrl]
  for (const item of candidates) {
    const clean = String(item ?? '').trim()
    if (!clean) continue
    try {
      const parsed = new URL(clean)
      if (parsed.protocol === 'http:' || parsed.protocol === 'https:') {
        origins.add(parsed.origin)
      }
    } catch {
      // 相对路径不含 origin，忽略
    }
  }
  return origins
}

/**
 * 从输入地址中提取受控逻辑私图路径（`/images/...` 或 `/image-thumbnails/...`，可保留原查询串，去除 fragment）。
 * 严禁将任意外部源链接视为私有媒体路径。
 */
export function extractPrivateMediaLogicalPath(
  rawUrl: string | null | undefined,
  options?: {
    mountBase?: string | null
    trustedOrigin?: string | null
    envApiUrl?: string | null
  },
): string {
  const raw = String(rawUrl ?? '').trim()
  if (!raw || CONTROL_CHAR_RE.test(raw)) return ''
  if (raw.startsWith('//') || raw.startsWith('file-service://')) return ''

  // 相对逻辑路径：images/... 或 image-thumbnails/...
  if (raw.startsWith('images/') || raw.startsWith('image-thumbnails/')) {
    const parts = splitPathAndSearch(`/${raw}`)
    if (!parts || !isPrivateMediaLogicalPath(parts.pathname)) return ''
    return `${parts.pathname}${parts.search}`
  }

  // 站内绝对路径：/images/...、/image-thumbnails/...，或带挂载前缀 / 相对 VITE_API_URL 前缀
  if (raw.startsWith('/')) {
    const parts = splitPathAndSearch(raw)
    if (!parts) return ''
    if (isPrivateMediaLogicalPath(parts.pathname)) {
      return `${parts.pathname}${parts.search}`
    }
    const stripped = stripMountBase(parts.pathname, options?.mountBase)
    if (stripped.matched && isPrivateMediaLogicalPath(stripped.appPath)) {
      return `${stripped.appPath}${parts.search}`
    }
    const envApi = String(options?.envApiUrl ?? '').trim()
    if (envApi.startsWith('/') && !envApi.startsWith('//')) {
      const strippedApi = stripMountBase(parts.pathname, envApi)
      if (strippedApi.matched && isPrivateMediaLogicalPath(strippedApi.appPath)) {
        return `${strippedApi.appPath}${parts.search}`
      }
    }
    return ''
  }

  // 绝对 http(s) URL：仅当 origin 属于受信任同源（当前页或显式 VITE_API_URL）时允许提取逻辑私图路径
  if (/^https?:\/\//i.test(raw)) {
    let parsed: URL
    try {
      parsed = new URL(raw)
    } catch {
      return ''
    }
    const trustedOrigins = extractTrustedOrigins(options)
    if (!trustedOrigins.has(parsed.origin)) {
      return ''
    }
    const candidates: string[] = [parsed.pathname]
    const strippedMount = stripMountBase(parsed.pathname, options?.mountBase)
    if (strippedMount.matched) {
      candidates.push(strippedMount.appPath)
    }
    const envApi = String(options?.envApiUrl ?? '').trim()
    if (envApi && /^https?:\/\//i.test(envApi)) {
      try {
        const apiUrl = new URL(envApi)
        if (apiUrl.origin === parsed.origin && apiUrl.pathname && apiUrl.pathname !== '/') {
          const strippedApi = stripMountBase(parsed.pathname, apiUrl.pathname)
          if (strippedApi.matched) {
            candidates.push(strippedApi.appPath)
          }
        }
      } catch {
        // 忽略无效 VITE_API_URL
      }
    } else if (envApi.startsWith('/') && !envApi.startsWith('//')) {
      const strippedApi = stripMountBase(parsed.pathname, envApi)
      if (strippedApi.matched) {
        candidates.push(strippedApi.appPath)
      }
    }
    for (const candidatePath of candidates) {
      if (isPrivateMediaLogicalPath(candidatePath)) {
        return `${candidatePath}${parsed.search}`
      }
    }
    return ''
  }

  return ''
}

/**
 * 组合可信同源私有媒体访问地址：先校验逻辑私图路径，再拼接运行时 API / 挂载基址。
 * 绝不向 URL 附加任何凭据，绝不将任意外部链接伪装为私有媒体。
 */
export function composePrivateMediaUrl(
  rawUrl: string | null | undefined,
  options?: {
    mountBase?: string | null
    envApiUrl?: string | null
    trustedOrigin?: string | null
    fallbackLogicalPath?: string | null
  },
): string {
  let logical = extractPrivateMediaLogicalPath(rawUrl, options)
  if (!logical && options?.fallbackLogicalPath) {
    logical = extractPrivateMediaLogicalPath(options.fallbackLogicalPath, options)
  }
  if (!logical) return ''

  const apiBase = resolveRuntimeApiBase({
    envApiUrl: options?.envApiUrl,
    mountBase: options?.mountBase,
  })
  if (!apiBase) return logical
  return `${apiBase}${logical}`
}

/**
 * 浏览器运行时默认选项读取（仅在浏览器环境下读取 import.meta.env 与 window.location.origin）。
 */
export function readBrowserPathRuntime(): {
  mountBase: string
  envApiUrl: string
  trustedOrigin: string
} {
  const env = (typeof import.meta !== 'undefined' && (import.meta as { env?: Record<string, string | undefined> }).env) || {}
  return {
    mountBase: normalizeMountBase(env.BASE_URL || '/'),
    envApiUrl: String(env.VITE_API_URL || '').trim(),
    trustedOrigin: typeof window !== 'undefined' ? window.location.origin : '',
  }
}
