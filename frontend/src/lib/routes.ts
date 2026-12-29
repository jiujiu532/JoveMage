import { z } from 'zod'
import {
  parseAccountsPageSize,
  readAccountsPageSizePreference,
  type AccountsPageSize,
} from './preferences'

export const ACCOUNT_CHANNELS = ['chatgpt', 'vivify', 'igly'] as const
export type AccountChannel = (typeof ACCOUNT_CHANNELS)[number]
export type AccountChannelFilter = AccountChannel | 'all'

export const ACCOUNT_STATUSES = [
  'normal',
  'limited',
  'abnormal',
  'disabled',
] as const
export type AccountEffectiveStatus = (typeof ACCOUNT_STATUSES)[number]
export type AccountStatusFilter = AccountEffectiveStatus | 'all'

export interface AccountsUrlSearch {
  channel?: AccountChannel
  status?: AccountEffectiveStatus
  page?: number
  page_size?: AccountsPageSize
}

export const accountsSearchSchema = z
  .object({
    channel: z.enum(ACCOUNT_CHANNELS).optional().catch(undefined),
    status: z.enum(ACCOUNT_STATUSES).optional().catch(undefined),
    page: z.coerce
      .number()
      .int()
      .positive()
      .optional()
      .transform((val) => (val && val > 1 ? val : undefined))
      .catch(undefined),
    page_size: z
      .union([z.string(), z.number()])
      .optional()
      .transform((val) => parseAccountsPageSize(val) ?? undefined)
      .catch(undefined),
  })
  .strip()

export function parseAccountsSearch(
  raw: Record<string, unknown>,
): AccountsUrlSearch {
  const parsed = accountsSearchSchema.safeParse(raw)
  if (!parsed.success) return {}
  const result: AccountsUrlSearch = {}
  if (parsed.data.channel) result.channel = parsed.data.channel
  if (parsed.data.status) result.status = parsed.data.status
  if (parsed.data.page && parsed.data.page > 1) result.page = parsed.data.page
  if (parsed.data.page_size) result.page_size = parsed.data.page_size
  return result
}

/**
 * 依据兼容基线规范化首次进入 `/accounts` 时的 URL 查询：
 * - 裸 `/accounts`（无 channel/status/page/page_size）：使用已保存页长偏好；
 * - 携带筛选或页码的分享/下钻链接（未显式传 page_size）：补默认 20，绝不改写页长偏好；
 * - 返回是否需要通过 replace 规范化当前历史项，避免多出一层后退记录。
 */
export function resolveNormalizedAccountsSearch(
  current: AccountsUrlSearch,
): { normalized: AccountsUrlSearch; needsReplace: boolean } {
  if (current.page_size !== undefined) {
    return { normalized: current, needsReplace: false }
  }
  const hasExplicitParams =
    current.channel !== undefined ||
    current.status !== undefined ||
    current.page !== undefined
  const fallbackSize: AccountsPageSize = hasExplicitParams
    ? 20
    : readAccountsPageSizePreference()
  return {
    normalized: {
      ...current,
      page_size: fallbackSize,
    },
    needsReplace: true,
  }
}

export function buildAccountsSearch(params: {
  channel?: AccountChannelFilter
  status?: AccountStatusFilter
  page?: number
  pageSize?: AccountsPageSize
}): AccountsUrlSearch {
  const out: AccountsUrlSearch = {}
  if (params.channel && params.channel !== 'all') {
    out.channel = params.channel
  }
  if (params.status && params.status !== 'all') {
    out.status = params.status
  }
  if (params.page && params.page > 1) {
    out.page = params.page
  }
  if (params.pageSize) {
    out.page_size = params.pageSize
  }
  return out
}

/**
 * 规范化应用挂载基址：`/` -> `/`；`/jovemage/` -> `/jovemage`。
 * 保证 TanStack Router `basepath` 不会重复拼接前缀或双斜杠。
 */
export function getRouterBasePath(rawBase = import.meta.env.BASE_URL): string {
  if (!rawBase || rawBase === '/' || rawBase === './') return '/'
  const trimmed = rawBase.trim().replace(/\/+$/, '')
  if (!trimmed || trimmed === '.') return '/'
  return trimmed.startsWith('/') ? trimmed : `/${trimmed}`
}

/**
 * 登录安全回跳白名单：
 * 仅允许内部路由 `/` 与 `/accounts`（含白名单查询参数），剥离所有敏感与未知参数，
 * 拒绝外部链接、协议相对路径、`/login` 循环以及跨基址前缀重复拼接。
 */
export function sanitizeRedirectTarget(
  raw: string | null | undefined,
  basePath = getRouterBasePath(),
): string {
  if (!raw || typeof raw !== 'string') return '/'
  const trimmed = raw.trim()
  if (
    !trimmed.startsWith('/') ||
    trimmed.startsWith('//') ||
    trimmed.includes('\\')
  ) {
    return '/'
  }

  let parsed: URL
  try {
    parsed = new URL(trimmed, 'http://localhost.invalid')
  } catch {
    return '/'
  }

  if (parsed.origin !== 'http://localhost.invalid') {
    return '/'
  }

  // 若调用方误传已含 basePath 的路径，先去重一次，避免 /jovemage/jovemage/...
  let pathname = parsed.pathname
  if (basePath !== '/' && (pathname === basePath || pathname.startsWith(`${basePath}/`))) {
    pathname = pathname.slice(basePath.length) || '/'
  }
  pathname = pathname.replace(/\/+$/, '') || '/'

  if (pathname === '/') {
    return '/'
  }

  if (pathname === '/accounts') {
    const rawParams: Record<string, unknown> = {}
    parsed.searchParams.forEach((value, key) => {
      if (!(key in rawParams)) {
        rawParams[key] = value
      }
    })
    const safeSearch = parseAccountsSearch(rawParams)
    const qs = new URLSearchParams()
    if (safeSearch.channel) qs.set('channel', safeSearch.channel)
    if (safeSearch.status) qs.set('status', safeSearch.status)
    if (safeSearch.page) qs.set('page', String(safeSearch.page))
    if (safeSearch.page_size) qs.set('page_size', String(safeSearch.page_size))
    const queryStr = qs.toString()
    return queryStr ? `/accounts?${queryStr}` : '/accounts'
  }

  return '/'
}

export interface LoginUrlSearch {
  redirect?: string
}

export const loginSearchSchema = z
  .object({
    redirect: z
      .string()
      .optional()
      .transform((val) => {
        if (!val) return undefined
        const safe = sanitizeRedirectTarget(val)
        return safe === '/' ? undefined : safe
      })
      .catch(undefined),
  })
  .strip()

export function parseLoginSearch(
  raw: Record<string, unknown>,
): LoginUrlSearch {
  const parsed = loginSearchSchema.safeParse(raw)
  if (!parsed.success || !parsed.data.redirect) return {}
  return { redirect: parsed.data.redirect }
}

/**
 * 在路由器挂载前或导航落定后，对当前浏览器 URL 执行白名单查询清洗：
 * - `/`：清除全部查询参数与 hash；
 * - `/login`：仅保留经白名单清洗的 `redirect`；
 * - `/accounts`：仅保留 `channel`、`status`、`page`(>1)、`page_size`，剥离 `q`/`group`/`password` 等敏感参数；
 *   若 `normalizeAccountsPageSize` 为 true 且缺少 `page_size`，在剥离 `page=1` 前判断是否为裸列表，
 *   裸列表读本地页长偏好，显式带筛选或 `?page=1` 的链接补默认 `20`。
 */
export function sanitizeLocationHref(
  rawHref: string,
  basePath = getRouterBasePath(),
  options?: { normalizeAccountsPageSize?: boolean },
): string {
  const normalizedBase =
    basePath === '/' ? '' : basePath.replace(/\/+$/, '')

  let parsed: URL
  try {
    parsed = new URL(rawHref, 'http://localhost.invalid')
  } catch {
    return normalizedBase ? `${normalizedBase}/` : '/'
  }

  let internalPath = parsed.pathname
  if (
    normalizedBase &&
    (internalPath === normalizedBase ||
      internalPath.startsWith(`${normalizedBase}/`))
  ) {
    internalPath = internalPath.slice(normalizedBase.length) || '/'
  }
  const cleanInternal = internalPath.replace(/\/+$/, '') || '/'

  const attachBase = (p: string, qs = ''): string => {
    const fullPath = normalizedBase
      ? p === '/'
        ? `${normalizedBase}/`
        : `${normalizedBase}${p}`
      : p
    return qs ? `${fullPath}?${qs}` : fullPath
  }

  if (cleanInternal === '/') {
    return attachBase('/')
  }

  if (cleanInternal === '/login') {
    const rawRedirect = parsed.searchParams.get('redirect')
    const safeRedirect = rawRedirect
      ? sanitizeRedirectTarget(rawRedirect, basePath)
      : '/'
    const qs = new URLSearchParams()
    if (safeRedirect !== '/') {
      qs.set('redirect', safeRedirect)
    }
    return attachBase('/login', qs.toString())
  }

  if (cleanInternal === '/accounts') {
    const rawObj: Record<string, unknown> = {}
    parsed.searchParams.forEach((value, key) => {
      if (!(key in rawObj)) rawObj[key] = value
    })
    const safeSearch = parseAccountsSearch(rawObj)

    if (
      options?.normalizeAccountsPageSize &&
      safeSearch.page_size === undefined
    ) {
      const hasRawExplicit =
        parsed.searchParams.has('channel') ||
        parsed.searchParams.has('status') ||
        parsed.searchParams.has('page')
      safeSearch.page_size = hasRawExplicit
        ? 20
        : readAccountsPageSizePreference()
    }

    const qs = new URLSearchParams()
    if (safeSearch.channel) qs.set('channel', safeSearch.channel)
    if (safeSearch.status) qs.set('status', safeSearch.status)
    if (safeSearch.page) qs.set('page', String(safeSearch.page))
    if (safeSearch.page_size) qs.set('page_size', String(safeSearch.page_size))
    return attachBase('/accounts', qs.toString())
  }

  // 未知路径原样保留 pathname（去除敏感 query），交由 __root.tsx 重定向
  return attachBase(cleanInternal)
}
