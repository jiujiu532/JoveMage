/**
 * 图片存储与 WebDAV 节点纯函数校验库（与 Go `internal/config/image_storage.go` 严格 1:1 对齐）。
 *
 * 供 `realDataSource.ts` 与 `features/storage/` 共享，无 UI / Store / 网络依赖。
 */

export const DEFAULT_WEBDAV_ROOT_PATH = 'jovemage/images'
export const DEFAULT_LOCAL_RETENTION_DAYS = 15
export const DEFAULT_WEBDAV_RETENTION_DAYS = 0
export const DEFAULT_THUMBNAIL_RETENTION_DAYS = 15

export const LEGACY_WEBDAV_TOP_LEVEL_KEYS = [
  'webdav_url',
  'webdav_root_path',
  'webdav_username',
  'webdav_password',
  'has_webdav_password',
] as const

const WEBDAV_NODE_ID_RE = /^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$/

export function isBlankOrSentinelPassword(raw?: string | null): boolean {
  const trimmed = String(raw ?? '').trim()
  return (
    trimmed.length === 0 ||
    trimmed === '********' ||
    trimmed === '[REDACTED]' ||
    trimmed.toUpperCase() === '[REDACTED]'
  )
}

function hasControlOrBackslashChar(value: string): boolean {
  for (let i = 0; i < value.length; i += 1) {
    const code = value.charCodeAt(i)
    if (code < 0x20 || code === 0x7f || code === 0x5c) return true
    if (code >= 0xd800 && code <= 0xdfff) {
      if (code <= 0xdbff) {
        const next = value.charCodeAt(i + 1)
        if (next >= 0xdc00 && next <= 0xdfff) {
          i += 1
          continue
        }
      }
      return true
    }
  }
  return false
}

function hasForbiddenWebdavEscape(value: string): boolean {
  const lower = value.toLowerCase()
  return (
    lower.includes('%2f') ||
    lower.includes('%5c') ||
    lower.includes('%00') ||
    lower.includes('%3f') ||
    lower.includes('%23') ||
    lower.includes('%2e%2e')
  )
}

export function validateWebdavNodeId(raw: string): string {
  const trimmed = String(raw ?? '').trim()
  if (!trimmed) return '请填写节点 ID。'
  if (!WEBDAV_NODE_ID_RE.test(trimmed)) {
    return '节点 ID 须以字母或数字开头，仅支持字母、数字、中划线（-）与下划线（_），最多 64 位。'
  }
  return ''
}

export function validateWebdavPathSegment(
  seg: string,
  label = '存储根目录',
): string {
  if (!seg || seg === '.' || seg === '..') {
    return `${label}不能包含空段或相对路径段（. / ..）。`
  }
  if (
    hasControlOrBackslashChar(seg) ||
    seg.includes('/') ||
    seg.includes('?') ||
    seg.includes('#')
  ) {
    return `${label}包含非法字符。`
  }
  if (hasForbiddenWebdavEscape(seg)) {
    return `${label}包含非法编码序列（%2f/%5c/%2e%2e 等）。`
  }
  let cur = seg
  for (let round = 0; round < 2; round += 1) {
    let decoded: string
    try {
      decoded = decodeURIComponent(cur)
    } catch {
      return `${label}包含无效的百分号编码。`
    }
    if (decoded === '.' || decoded === '..') {
      return `${label}不能包含空段或相对路径段（. / ..）。`
    }
    if (
      hasControlOrBackslashChar(decoded) ||
      decoded.includes('/') ||
      decoded.includes('?') ||
      decoded.includes('#') ||
      hasForbiddenWebdavEscape(decoded)
    ) {
      return `${label}包含非法编码序列（禁止编码穿越如 %2f/%5c/%2e%2e 或二次编码）。`
    }
    if (decoded === cur) break
    cur = decoded
  }
  return ''
}

export function validateWebdavRootPath(raw: string): string {
  const text = String(raw ?? '')
  if (
    hasControlOrBackslashChar(text) ||
    text.includes('?') ||
    text.includes('#')
  ) {
    return '存储根目录不允许包含控制字符、反斜杠（\\）、? 或 #。'
  }
  const clean = text.trim()
  if (!clean) return ''
  if (hasForbiddenWebdavEscape(clean)) {
    return '存储根目录包含非法编码序列（%2f/%5c/%2e%2e 等）。'
  }
  if (clean.includes('//')) {
    return '存储根目录不能包含双斜杠（//）或空路径段。'
  }
  const trimmed = clean.replace(/^\/+|\/+$/g, '')
  if (!trimmed) return ''
  for (const seg of trimmed.split('/')) {
    const err = validateWebdavPathSegment(seg, '存储根目录')
    if (err) return err
  }
  return ''
}

export function validateWebdavNodeUrl(raw: string): string {
  const text = String(raw ?? '')
  if (hasControlOrBackslashChar(text)) {
    return 'WebDAV 服务地址包含非法字符或反斜杠。'
  }
  const trimmed = text.trim()
  if (!trimmed) return '请填写 WebDAV 服务地址（URL）。'
  if (/\s/.test(trimmed)) return 'WebDAV 服务地址不能包含空白字符。'
  let parsed: URL
  try {
    parsed = new URL(trimmed)
  } catch {
    return 'WebDAV 服务地址须为有效的 http:// 或 https:// 地址。'
  }
  const protocol = parsed.protocol.toLowerCase()
  if ((protocol !== 'http:' && protocol !== 'https:') || !parsed.hostname) {
    return 'WebDAV 服务地址仅支持包含有效主机名的 http:// 或 https:// 地址。'
  }
  if (parsed.username || parsed.password) {
    return 'WebDAV 服务地址不允许内嵌用户名或密码，请通过独立凭据字段填写。'
  }
  if (parsed.search || trimmed.includes('?')) {
    return 'WebDAV 服务地址不允许包含查询参数（?）。'
  }
  if (parsed.hash || trimmed.includes('#')) {
    return 'WebDAV 服务地址不允许包含片段标识（#）。'
  }
  const schemeSep = trimmed.indexOf('://')
  const afterScheme = schemeSep >= 0 ? trimmed.slice(schemeSep + 3) : ''
  const authority = afterScheme.split('/')[0] || ''
  if (authority.includes('@')) {
    return 'WebDAV 服务地址不允许内嵌用户名或密码，请通过独立凭据字段填写。'
  }
  const pathStart = afterScheme.indexOf('/')
  const rawPath = pathStart >= 0 ? afterScheme.slice(pathStart) : ''
  for (const candidate of [rawPath, parsed.pathname]) {
    if (!candidate || candidate === '/') continue
    if (candidate.includes('\\')) {
      return 'WebDAV 服务地址路径不允许包含反斜杠（\\）。'
    }
    if (candidate.includes('//')) {
      return 'WebDAV 服务地址路径不允许包含双斜杠（//）或空路径段。'
    }
    if (hasForbiddenWebdavEscape(candidate)) {
      return 'WebDAV 服务地址路径不允许包含编码路径分隔符或编码相对路径。'
    }
    const segTrimmed = candidate.replace(/^\/+|\/+$/g, '')
    if (!segTrimmed) continue
    for (const seg of segTrimmed.split('/')) {
      const segErr = validateWebdavPathSegment(seg, 'WebDAV 服务地址路径')
      if (segErr) return segErr
    }
  }
  return ''
}

export function validatePublicBaseUrl(raw: string): string {
  const text = String(raw ?? '')
  if (hasControlOrBackslashChar(text)) {
    return '公开访问前缀包含非法字符。'
  }
  const trimmed = text.trim()
  if (!trimmed) return ''
  if (/\s/.test(trimmed)) {
    return '公开访问前缀不能包含空白字符。'
  }
  if (trimmed.includes('?') || trimmed.includes('#')) {
    return '公开访问前缀不能包含查询参数（?）或片段（#）。'
  }
  let parsed: URL
  try {
    parsed = new URL(trimmed)
  } catch {
    return '公开访问前缀须为有效的 http:// 或 https:// 地址。'
  }
  const protocol = parsed.protocol.toLowerCase()
  if ((protocol !== 'http:' && protocol !== 'https:') || !parsed.hostname) {
    return '公开访问前缀仅支持包含有效主机名的 http:// 或 https:// 地址。'
  }
  if (parsed.username || parsed.password) {
    return '公开访问前缀不允许内嵌用户名或密码。'
  }
  return ''
}

function effectiveHttpPort(protocol: string, port: string): string {
  if (port) return port
  if (protocol === 'http:') return '80'
  if (protocol === 'https:') return '443'
  return ''
}

/**
 * 严格提取 HTTP(S) URL 的规范化同源指纹 `(scheme, hostname, effectivePort)`，
 * 与 Go `isSameHTTPOrigin` 完全一致，用于识别跨源改址强制重输密码规则。
 */
export function extractHttpUrlOrigin(raw: string): string {
  const trimmed = String(raw ?? '').trim()
  if (!trimmed) return ''
  try {
    const parsed = new URL(trimmed)
    const protocol = parsed.protocol.toLowerCase()
    if ((protocol !== 'http:' && protocol !== 'https:') || !parsed.hostname) {
      return ''
    }
    const host = parsed.hostname.toLowerCase()
    const port = effectiveHttpPort(protocol, parsed.port)
    return `${protocol}//${host}:${port}`
  } catch {
    return ''
  }
}

export function isSameHttpOrigin(urlA: string, urlB: string): boolean {
  const originA = extractHttpUrlOrigin(urlA)
  const originB = extractHttpUrlOrigin(urlB)
  return Boolean(originA && originB && originA === originB)
}

export function normalizeWebdavRootPath(raw: string): string {
  const cleaned = String(raw ?? '')
    .trim()
    .replace(/^\/+|\/+$/g, '')
  return cleaned || DEFAULT_WEBDAV_ROOT_PATH
}

export function normalizeWebdavNodeUrl(raw: string): string {
  return String(raw ?? '')
    .trim()
    .replace(/\/+$/, '')
}
