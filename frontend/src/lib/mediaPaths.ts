import {
  mountBasePrefix,
  readBrowserRuntimePathEnv,
  resolveSameOriginApiBase,
  stripMountBase,
} from './runtimePaths'

/**
 * 同源私有媒体路径解析、校验与安全拼装纯函数模块（F4 `design.md §4`）。
 *
 * 安全不变量：
 * 1. 先在 `new URL()` 之前检查原始地址（拦截控制字符、反斜杠、双斜杠、userinfo、点段穿越、
 *    编码分隔符与二次编码歧义），再解析同源、至多剥离一次允许前缀、按段验证转义后拼回同源运行基址；
 * 2. 仅允许 `/images/...` 与 `/image-thumbnails/...` 且末段为受支持光栅图扩展名，明确拒绝 `.svg`/`.html`/无扩展名；
 * 3. 禁止外站/跨源、协议相对 `//`、`file-service://`、凭据查询参数及二次编码歧义；
 * 4. 缩略图沿用原始相对路径名，绝不重复追加 `.png`（后端 handler 内部自行映射）。
 */

export type PrivateMediaPrefix = '/images/' | '/image-thumbnails/'

export interface PrivateMediaPathOptions {
  mountBase?: string | null
  envApiUrl?: string | null
  currentOrigin?: string | null
  /** 兼容历史字段名；当 `currentOrigin` 未显式传入时回退使用 */
  trustedOrigin?: string | null
}

export interface ComposePrivateMediaUrlOptions extends PrivateMediaPathOptions {
  fallbackLogicalPath?: string | null
}

const PRIVATE_MEDIA_EXT_RE = /^.+\.(?:png|jpe?g|webp|gif|bmp|avif)$/i
const ENCODED_FORBIDDEN_RE = /%(?:2f|5c|2e|0[0-9a-f]|1[0-9a-f]|7f)/i
const INVALID_PERCENT_RE = /%(?![0-9a-fA-F]{2})/
const DOUBLE_ENCODED_PERCENT_RE = /%25/i
const URL_SCHEME_RE = /^[a-z][a-z0-9+.-]*:/i
const HTTP_SCHEME_RE = /^https?:\/\//i
const SAFE_INLINE_IMAGE_DATA_URL_RE =
  /^data:image\/(?:png|jpeg|jpg|webp|gif|bmp|avif);base64,[A-Za-z0-9+/]+={0,2}$/i
const MARKDOWN_IMAGE_RE =
  /!\[[^\]]*\]\(\s*([^\s)"']+)(?:\s+(?:"[^"]*"|'[^']*'))?\s*\)/g

/** 私图查询串禁止携带的敏感凭据与令牌参数名（统一小写比对） */
const SENSITIVE_QUERY_KEYS: ReadonlySet<string> = new Set([
  'key',
  'api_key',
  'token',
  'access_token',
  'refresh_token',
  'session_token',
  'resolution_token',
  'csrf',
  'csrf_token',
  'cookie',
  'authorization',
  'password',
  'secret',
  'auth',
])

/** 解码后将 `-`/`.` 折为 `_` 的敏感键名词根，拦截 api-key / x-csrf-token / apikey 等变体 */
const SENSITIVE_QUERY_KEY_ROOTS: readonly string[] = [
  'token',
  'key',
  'secret',
  'pass',
  'auth',
  'cookie',
  'csrf',
  'bearer',
  'cred',
  'session',
]

/** 查询值凭据形态检测正则（拦截 sk-/jm_/rtok_/Bearer/Basic/JWT/Cookie/代理口令 URL 等） */
const QUERY_VALUE_CREDENTIAL_PREFIX_RE =
  /(?<![A-Za-z0-9_-])(?:sk-[A-Za-z0-9_-]{6,}|jm_[A-Za-z0-9_-]{4,}|rtok_[A-Za-z0-9_-]{4,}|sess[_-][A-Za-z0-9_-]{6,}|rt_[A-Za-z0-9_-]{6,}|at_[A-Za-z0-9_-]{6,})/i
const QUERY_VALUE_AUTH_SCHEME_RE = /(?:^|[\s,;:])(?:bearer|basic)\s+\S/i
const QUERY_VALUE_AUTH_HEADER_RE = /(?:^|[\s,;])(?:authorization|cookie)\s*:/i
const QUERY_VALUE_JWT_RE =
  /(?<![A-Za-z0-9_-])eyJ[A-Za-z0-9_-]{4,}\.[A-Za-z0-9_-]{4,}(?:\.[A-Za-z0-9_-]*)?/
const QUERY_VALUE_COOKIE_KV_RE =
  /(?<![A-Za-z0-9_.-])(?:__Secure-[A-Za-z0-9_.-]+|__Host-[A-Za-z0-9_.-]+|cf_clearance|session_token|access_token|refresh_token|resolution_token|jovemage_session|csrf_token|sessionid|jsessionid|phpsessid)=[^\s,;]+/i
const QUERY_VALUE_USERINFO_URL_RE = /:\/\/[^/\s@]+:[^/\s@]+@/

function isSensitiveQueryKey(rawKey: string): boolean {
  const normalized = rawKey.trim().toLowerCase().replace(/[-.]/g, '_')
  if (!normalized) return false
  if (SENSITIVE_QUERY_KEYS.has(normalized)) return true
  for (const root of SENSITIVE_QUERY_KEY_ROOTS) {
    if (normalized.includes(root)) {
      return true
    }
  }
  return false
}

function looksLikeSensitiveQueryValue(rawValue: string): boolean {
  const trimmed = rawValue.trim()
  if (!trimmed) return false
  if (QUERY_VALUE_CREDENTIAL_PREFIX_RE.test(trimmed)) return true
  if (QUERY_VALUE_AUTH_SCHEME_RE.test(trimmed)) return true
  if (QUERY_VALUE_AUTH_HEADER_RE.test(trimmed)) return true
  if (QUERY_VALUE_JWT_RE.test(trimmed)) return true
  if (trimmed.includes('=') && trimmed.includes(';')) return true
  if (QUERY_VALUE_COOKIE_KV_RE.test(trimmed)) return true
  if (QUERY_VALUE_USERINFO_URL_RE.test(trimmed)) return true
  return false
}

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
 * 校验单个编码路径段：
 * - 禁止空段、`.`、`..`、控制字符、`/`、`\`；
 * - 禁止不完整/非法 `%` 转义与敏感编码（`%2f`/`%5c`/`%2e`/`%00-%1f`/`%7f`）；
 * - 禁止二次编码歧义（`%25` 或二次解码出现敏感字符/非法转义）；
 * - 单次解码合法 UTF-8 后仍不得包含 `/`、`\`、控制字符或退化为 `.`/`..`。
 */
function validateEncodedPathSegment(segment: string): {
  valid: boolean
  decoded: string
} {
  if (!segment || segment === '.' || segment === '..') {
    return { valid: false, decoded: '' }
  }
  if (
    hasControlChar(segment) ||
    segment.includes('/') ||
    segment.includes('\\')
  ) {
    return { valid: false, decoded: '' }
  }
  if (
    INVALID_PERCENT_RE.test(segment) ||
    ENCODED_FORBIDDEN_RE.test(segment) ||
    DOUBLE_ENCODED_PERCENT_RE.test(segment)
  ) {
    return { valid: false, decoded: '' }
  }

  let decoded: string
  try {
    decoded = decodeURIComponent(segment)
  } catch {
    return { valid: false, decoded: '' }
  }

  if (
    !decoded ||
    decoded === '.' ||
    decoded === '..' ||
    hasControlChar(decoded) ||
    decoded.includes('/') ||
    decoded.includes('\\') ||
    decoded.includes('%')
  ) {
    return { valid: false, decoded: '' }
  }

  return { valid: true, decoded }
}

/**
 * 校验完整站内路径（剥离前缀前）是否存在双斜杠、反斜杠、点段或非法转义。
 */
function hasSafeRawPathStructure(pathname: string): boolean {
  if (!pathname || !pathname.startsWith('/')) return false
  if (
    hasControlChar(pathname) ||
    pathname.includes('\\') ||
    pathname.includes('//')
  ) {
    return false
  }
  const segments = pathname.split('/').slice(1)
  if (segments.length === 0) return false
  return segments.every((seg) => validateEncodedPathSegment(seg).valid)
}

/**
 * 校验私图 URL 查询参数：禁止控制字符，拦截含敏感词根的查询键（归一化 `-`/`.`）
 * 及任何携带凭据/令牌/Cookie/含口令代理 URL 形态的查询值（原始与单次解码后均核验）。
 */
function isSafePrivateMediaSearch(search: string): boolean {
  if (!search) return true
  if (!search.startsWith('?')) return false
  if (hasControlChar(search) || search.includes('\\')) return false

  const rawQuery = search.slice(1)
  if (!rawQuery) return true

  // 1. 原始键值检查（键名词根归一化 + 键值凭据形态，防止畸形或二次编码绕过）
  for (const part of rawQuery.split('&')) {
    if (!part) continue
    const eqIdx = part.indexOf('=')
    const rawKey = (eqIdx >= 0 ? part.slice(0, eqIdx) : part).trim()
    const rawValue = eqIdx >= 0 ? part.slice(eqIdx + 1) : ''

    if (rawKey) {
      if (isSensitiveQueryKey(rawKey) || looksLikeSensitiveQueryValue(rawKey)) {
        return false
      }
      if (
        INVALID_PERCENT_RE.test(rawKey) ||
        DOUBLE_ENCODED_PERCENT_RE.test(rawKey)
      ) {
        return false
      }
      try {
        const decodedKey = decodeURIComponent(rawKey.replace(/\+/g, ' ')).trim()
        if (
          isSensitiveQueryKey(decodedKey) ||
          looksLikeSensitiveQueryValue(decodedKey)
        ) {
          return false
        }
      } catch {
        return false
      }
    }

    if (rawValue) {
      if (looksLikeSensitiveQueryValue(rawValue)) {
        return false
      }
      if (
        INVALID_PERCENT_RE.test(rawValue) ||
        DOUBLE_ENCODED_PERCENT_RE.test(rawValue)
      ) {
        return false
      }
      try {
        const decodedValue = decodeURIComponent(rawValue.replace(/\+/g, ' '))
        if (looksLikeSensitiveQueryValue(decodedValue)) {
          return false
        }
      } catch {
        return false
      }
    }
  }

  // 2. 标准 URLSearchParams 二次复核键名与键值
  const params = new URLSearchParams(rawQuery)
  for (const [key, value] of params.entries()) {
    if (
      isSensitiveQueryKey(key) ||
      looksLikeSensitiveQueryValue(key) ||
      looksLikeSensitiveQueryValue(value)
    ) {
      return false
    }
  }

  return true
}

function splitRawPathAndSearch(
  raw: string,
): { pathname: string; search: string } | null {
  if (hasControlChar(raw) || raw.includes('\\')) return null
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

function resolveRuntimeOptions(options?: PrivateMediaPathOptions): {
  mountBase: string
  envApiUrl: string
  currentOrigin: string
} {
  const env = readBrowserRuntimePathEnv()
  const mountBase =
    options?.mountBase !== undefined
      ? String(options.mountBase ?? '/')
      : env.mountBase
  const envApiUrl =
    options?.envApiUrl !== undefined
      ? String(options.envApiUrl ?? '').trim()
      : env.envApiUrl
  const currentOrigin =
    options?.currentOrigin !== undefined
      ? String(options.currentOrigin ?? '').trim()
      : options?.trustedOrigin !== undefined
        ? String(options.trustedOrigin ?? '').trim()
        : env.currentOrigin
  return { mountBase, envApiUrl, currentOrigin }
}

function resolveOptionalSameOriginPrefix(options: {
  mountBase: string
  envApiUrl: string
  currentOrigin: string
}): string | null {
  try {
    return resolveSameOriginApiBase({
      envApiUrl: options.envApiUrl,
      mountBase: options.mountBase,
      currentOrigin: options.currentOrigin,
    })
  } catch {
    return null
  }
}

function parseStrictOrigin(rawOrigin: string): string {
  const trimmed = rawOrigin.trim()
  if (!trimmed || !HTTP_SCHEME_RE.test(trimmed)) return ''
  try {
    const parsed = new URL(trimmed)
    if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') return ''
    return parsed.origin
  } catch {
    return ''
  }
}

function matchLogicalPathStrippingAllowedPrefixOnce(
  pathname: string,
  runtime: { mountBase: string; envApiUrl: string; currentOrigin: string },
): string {
  if (!hasSafeRawPathStructure(pathname)) return ''

  if (isPrivateMediaLogicalPath(pathname)) {
    return pathname
  }

  const mountPrefix = mountBasePrefix(runtime.mountBase)
  if (mountPrefix) {
    const strippedMount = stripMountBase(pathname, runtime.mountBase)
    if (strippedMount.matched && isPrivateMediaLogicalPath(strippedMount.appPath)) {
      return strippedMount.appPath
    }
  }

  const sameOriginApiPrefix = resolveOptionalSameOriginPrefix(runtime)
  if (sameOriginApiPrefix && sameOriginApiPrefix !== mountPrefix) {
    const strippedApi = stripMountBase(pathname, sameOriginApiPrefix)
    if (strippedApi.matched && isPrivateMediaLogicalPath(strippedApi.appPath)) {
      return strippedApi.appPath
    }
  }

  return ''
}

/**
 * 严格校验应用逻辑私有媒体路径（仅允许 `/images/...` 与 `/image-thumbnails/...`
 * 且末段为受支持光栅图扩展名，禁止穿越、反斜杠、控制字符、非法编码与二次编码歧义）。
 */
export function isPrivateMediaLogicalPath(pathname: string): boolean {
  if (typeof pathname !== 'string' || !pathname) return false
  if (
    hasControlChar(pathname) ||
    pathname.startsWith('//') ||
    pathname.includes('//') ||
    pathname.includes('\\')
  ) {
    return false
  }
  if (
    !pathname.startsWith('/images/') &&
    !pathname.startsWith('/image-thumbnails/')
  ) {
    return false
  }
  const rest = pathname.startsWith('/images/')
    ? pathname.slice('/images/'.length)
    : pathname.slice('/image-thumbnails/'.length)
  if (!rest) return false

  const segments = pathname.split('/').slice(1)
  if (segments.length < 2) return false

  let lastDecoded = ''
  for (let i = 0; i < segments.length; i += 1) {
    const seg = segments[i]
    if (seg === undefined) return false
    const checked = validateEncodedPathSegment(seg)
    if (!checked.valid) return false
    if (i === segments.length - 1) {
      lastDecoded = checked.decoded
    }
  }

  const lastSegment = segments[segments.length - 1] ?? ''
  if (
    !PRIVATE_MEDIA_EXT_RE.test(lastSegment) ||
    !PRIVATE_MEDIA_EXT_RE.test(lastDecoded)
  ) {
    return false
  }
  return true
}

/**
 * 从原始输入地址提取规范化后的同源受控逻辑私图路径（`/images/...` 或 `/image-thumbnails/...`，
 * 去除 `#fragment`，保留经安全校验的非敏感查询串）。
 */
export function extractPrivateMediaLogicalPath(
  rawUrl: string | null | undefined,
  options?: PrivateMediaPathOptions,
): string {
  const original = String(rawUrl ?? '')
  if (!original || hasControlChar(original)) return ''
  const raw = original.trim()
  if (!raw) return ''
  if (raw.includes('\\') || raw.startsWith('//')) return ''
  if (/^file-service:/i.test(raw)) return ''

  const runtime = resolveRuntimeOptions(options)

  // 1. 无前导斜杠的相对逻辑路径：images/... 或 image-thumbnails/...
  if (raw.startsWith('images/') || raw.startsWith('image-thumbnails/')) {
    const parts = splitRawPathAndSearch(`/${raw}`)
    if (!parts) return ''
    if (!isSafePrivateMediaSearch(parts.search)) return ''
    if (!isPrivateMediaLogicalPath(parts.pathname)) return ''
    return `${parts.pathname}${parts.search}`
  }

  // 2. 站内绝对路径：/images/...、/image-thumbnails/... 或带单次挂载/同源 API 前缀
  if (raw.startsWith('/')) {
    const parts = splitRawPathAndSearch(raw)
    if (!parts) return ''
    if (!isSafePrivateMediaSearch(parts.search)) return ''
    const matched = matchLogicalPathStrippingAllowedPrefixOnce(
      parts.pathname,
      runtime,
    )
    return matched ? `${matched}${parts.search}` : ''
  }

  // 3. 绝对 http(s) URL：先在 new URL() 之前检查 authority（禁 userinfo）与原始路径段，再核验严格同源
  if (HTTP_SCHEME_RE.test(raw)) {
    const schemeEnd = raw.indexOf('://')
    const afterScheme = raw.slice(schemeEnd + 3)
    const slashIdx = afterScheme.indexOf('/')
    const queryIdx = afterScheme.indexOf('?')
    const hashIdx = afterScheme.indexOf('#')

    let authorityEnd = afterScheme.length
    for (const idx of [slashIdx, queryIdx, hashIdx]) {
      if (idx >= 0 && idx < authorityEnd) {
        authorityEnd = idx
      }
    }
    const rawAuthority = afterScheme.slice(0, authorityEnd)
    if (!rawAuthority || rawAuthority.includes('@')) {
      return ''
    }

    const rawRemainder = afterScheme.slice(authorityEnd)
    if (!rawRemainder.startsWith('/')) {
      return ''
    }
    const rawParts = splitRawPathAndSearch(rawRemainder)
    if (!rawParts) return ''
    if (
      !hasSafeRawPathStructure(rawParts.pathname) ||
      !isSafePrivateMediaSearch(rawParts.search)
    ) {
      return ''
    }

    let parsed: URL
    try {
      parsed = new URL(raw)
    } catch {
      return ''
    }
    if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') return ''
    if (parsed.username || parsed.password) return ''

    const expectedOrigin = parseStrictOrigin(runtime.currentOrigin)
    if (!expectedOrigin || parsed.origin !== expectedOrigin) {
      return ''
    }
    if (!isSafePrivateMediaSearch(parsed.search)) {
      return ''
    }

    const matched = matchLogicalPathStrippingAllowedPrefixOnce(
      rawParts.pathname,
      runtime,
    )
    return matched ? `${matched}${rawParts.search}` : ''
  }

  // 拒绝其余任意协议（javascript: / data: / blob: / ftp: 等）或未知相对路径
  if (URL_SCHEME_RE.test(raw)) return ''
  return ''
}

/**
 * 由后端图库相对路径 `rel` 构造受控逻辑私图路径：
 * - 校验 `rel` 非空、无前导/尾部斜杠、无双斜杠、无穿越段、无反斜杠、无控制字符、末段为受支持图片扩展名；
 * - 按 `/` 分段分别 `encodeURIComponent`（正确转义 `#`、`?`、空格及中文等）；
 * - 缩略图前缀 `/image-thumbnails/` 沿用原始相对路径名，绝不追加 `.png`。
 */
export function buildPrivateMediaLogicalPathFromRel(
  rel: string,
  prefix: PrivateMediaPrefix,
): string {
  if (prefix !== '/images/' && prefix !== '/image-thumbnails/') {
    return ''
  }
  if (typeof rel !== 'string') return ''
  const trimmed = rel.trim()
  if (!trimmed || trimmed !== rel) return ''
  if (
    hasControlChar(trimmed) ||
    trimmed.includes('\\') ||
    trimmed.startsWith('/') ||
    trimmed.endsWith('/') ||
    trimmed.includes('//')
  ) {
    return ''
  }

  const segments = trimmed.split('/')
  if (segments.length === 0) return ''
  for (const seg of segments) {
    if (!seg || seg === '.' || seg === '..' || hasControlChar(seg)) {
      return ''
    }
  }

  const lastSegment = segments[segments.length - 1] ?? ''
  if (!PRIVATE_MEDIA_EXT_RE.test(lastSegment)) {
    return ''
  }

  const encoded = segments.map((seg) => encodeURIComponent(seg)).join('/')
  const logicalPath = `${prefix}${encoded}`
  return isPrivateMediaLogicalPath(logicalPath) ? logicalPath : ''
}

/**
 * 组合可信同源私有媒体访问地址：
 * - 仅使用 `resolveSameOriginApiBase`，跨源或非法配置一律 fail-closed 返回空串；
 * - 支持受控 `fallbackLogicalPath`（如主 URL 含未编码 `#`/`?` 或外站域名时回落至经校验逻辑路径）；
 * - 绝不双拼挂载基址前缀，绝不附加任何凭据。
 */
export function composePrivateMediaUrl(
  rawUrl: string | null | undefined,
  options?: ComposePrivateMediaUrlOptions,
): string {
  const runtime = resolveRuntimeOptions(options)
  const apiBase = resolveOptionalSameOriginPrefix(runtime)
  if (apiBase === null) {
    return ''
  }

  let logical = extractPrivateMediaLogicalPath(rawUrl, runtime)
  if (!logical && options?.fallbackLogicalPath) {
    logical = extractPrivateMediaLogicalPath(options.fallbackLogicalPath, runtime)
  }
  if (!logical) return ''

  return apiBase ? `${apiBase}${logical}` : logical
}

/**
 * 校验受控内联图片 Data URL：仅允许受支持光栅图 Base64 Data URL，
 * 明确拒绝 `image/svg+xml`、`text/html`、`application/javascript` 等可执行载荷。
 */
export function isSafeInlineImageDataUrl(rawUrl: string): boolean {
  if (typeof rawUrl !== 'string') return false
  if (!rawUrl || hasControlChar(rawUrl)) return false
  const raw = rawUrl.trim()
  if (!raw) return false
  return SAFE_INLINE_IMAGE_DATA_URL_RE.test(raw)
}

/**
 * 从日志或摘要 Markdown 图片语法 `![alt](url)` 中提取受控同源私图地址并去重保序。
 * 所有候选链接一律经 `composePrivateMediaUrl` 严格校验，自动剔除外链、脚本协议、穿越与敏感查询串。
 */
export function extractControlledMarkdownImageUrls(
  text: string,
  options?: PrivateMediaPathOptions,
): string[] {
  if (typeof text !== 'string' || !text) return []
  const seen = new Set<string>()
  const result: string[] = []

  for (const match of text.matchAll(MARKDOWN_IMAGE_RE)) {
    const candidate = (match[1] ?? '').replace(/[.,;]+$/, '')
    if (!candidate) continue
    const safeUrl = composePrivateMediaUrl(candidate, options)
    if (!safeUrl || seen.has(safeUrl)) continue
    seen.add(safeUrl)
    result.push(safeUrl)
  }

  return result
}
