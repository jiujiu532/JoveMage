import { z } from 'zod'
import {
  DEFAULT_KEYS_PAGE_SIZE,
  parseAccountsPageSize,
  parseKeysPageSize,
  readAccountsPageSizePreference,
  readKeysPageSizePreference,
  type AccountsPageSize,
  type KeysPageSize,
} from './preferences'
import {
  isReservedBackendPath,
  joinMountBase,
  mountBasePrefix,
  normalizeMountBase,
  stripMountBase,
} from './runtimePaths'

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

export const KEYS_STATUSES = ['enabled', 'disabled'] as const
export type KeysStatus = (typeof KEYS_STATUSES)[number]
export type KeysStatusFilter = KeysStatus | 'all'

/** F3 阶段实际注册的 7 条前端路由（在 F2 基础上纳入 /keys、/proxy，不注册未迁空壳路由）。 */
export const F3_CONSOLE_ROUTES = [
  '/setup',
  '/login',
  '/',
  '/monitor',
  '/accounts',
  '/keys',
  '/proxy',
] as const
export type F3ConsoleRoutePath = (typeof F3_CONSOLE_ROUTES)[number]
export type F3RouteName =
  | 'setup'
  | 'login'
  | 'overview'
  | 'monitor'
  | 'accounts'
  | 'keys'
  | 'proxy'

/** 保留 F1/F2 导出别名，避免既有回归测试断链。 */
export const F2_CONSOLE_ROUTES = [
  '/setup',
  '/login',
  '/',
  '/monitor',
  '/accounts',
] as const
export type F2ConsoleRoutePath = F3ConsoleRoutePath
export type F2RouteName = F3RouteName

export const F1_CONSOLE_ROUTES = ['/setup', '/login', '/', '/accounts'] as const
export type F1ConsoleRoutePath = F3ConsoleRoutePath
export type F1RouteName = F3RouteName

export type MigrationPhase = 'F4' | 'F5'

export interface UnmigratedConsoleRouteMeta {
  readonly phase: MigrationPhase
  readonly title: string
  readonly fallback: '/'
}

/**
 * 尚未迁移的 15 条旧控制台路由与责任阶段映射表（与 F3 7 条合计覆盖旧版 22 路）。
 * 仅用于审计追踪与分阶段迁移规划，严禁注册为空壳页面；访问或回跳时一律安全落回 `/`。
 */
export const UNMIGRATED_CONSOLE_ROUTES = {
  '/logs': { phase: 'F4', title: '日志管理', fallback: '/' },
  '/logs/tasks': { phase: 'F4', title: '日志管理 · 图片任务', fallback: '/' },
  '/gallery': { phase: 'F4', title: '图片管理', fallback: '/' },
  '/debug': { phase: 'F4', title: '单图检测', fallback: '/' },
  '/docs': { phase: 'F5', title: '接口文档', fallback: '/' },
  '/settings': { phase: 'F5', title: '系统设置', fallback: '/' },
  '/settings/basic': {
    phase: 'F5',
    title: '系统设置 · 基础配置',
    fallback: '/',
  },
  '/settings/channels/chatgpt': {
    phase: 'F5',
    title: '系统设置 · ChatGPT',
    fallback: '/',
  },
  '/settings/channels/vivify': {
    phase: 'F5',
    title: '系统设置 · Vivify',
    fallback: '/',
  },
  '/settings/channels/igly': {
    phase: 'F5',
    title: '系统设置 · igly',
    fallback: '/',
  },
  '/settings/api-docs': {
    phase: 'F5',
    title: '系统设置 · 接口接入',
    fallback: '/',
  },
  '/settings/image-errors': {
    phase: 'F5',
    title: '系统设置 · 图片错误',
    fallback: '/',
  },
  '/settings/storage': {
    phase: 'F5',
    title: '系统设置 · 图片存储',
    fallback: '/',
  },
  '/settings/backup': {
    phase: 'F5',
    title: '系统设置 · 数据备份',
    fallback: '/',
  },
  '/settings/security': {
    phase: 'F5',
    title: '系统设置 · 访问控制',
    fallback: '/',
  },
} as const satisfies Record<string, UnmigratedConsoleRouteMeta>

export type UnmigratedConsoleRoutePath = keyof typeof UNMIGRATED_CONSOLE_ROUTES

export const MAX_INT32 = 2147483647

const POSITIVE_INT_RE = /^[1-9]\d*$/
const ENCODED_DANGEROUS_PATH_RE = /%(?:2f|5c|2e|0[0-9a-f]|1[0-9a-f]|7f)/i
const URL_SCHEME_RE = /^[a-z][a-z0-9+.-]*:/i
const SAFE_ANCHOR_RE = /^#[A-Za-z0-9_-]{1,64}$/
const SAFE_HISTORY_KEY_RE = /^[A-Za-z0-9_-]{1,32}$/

function hasControlChar(value: string): boolean {
  for (let i = 0; i < value.length; i += 1) {
    const code = value.charCodeAt(i)
    if (code <= 0x1f || code === 0x7f) return true
  }
  return false
}

const ACCOUNT_CHANNEL_SET: ReadonlySet<string> = new Set(ACCOUNT_CHANNELS)
const ACCOUNT_STATUS_SET: ReadonlySet<string> = new Set(ACCOUNT_STATUSES)
const ACCOUNTS_MANAGED_QUERY_KEYS: ReadonlySet<string> = new Set([
  'channel',
  'status',
  'page',
  'page_size',
])
const KEYS_STATUS_SET: ReadonlySet<string> = new Set(KEYS_STATUSES)
const KEYS_MANAGED_QUERY_KEYS: ReadonlySet<string> = new Set([
  'status',
  'page',
  'page_size',
])
const ALLOWED_TSR_HISTORY_STATE_KEYS: ReadonlySet<string> = new Set([
  '__TSR_index',
  'key',
  '__TSR_key',
])

export interface AccountsUrlSearch {
  channel?: AccountChannel
  status?: AccountEffectiveStatus
  page?: number
  page_size?: AccountsPageSize
}

export interface KeysUrlSearch {
  status?: KeysStatus
  page?: number
  page_size?: KeysPageSize
}

/**
 * 校验页码是否满足十进制正整数与 int32 offset + pageSize 上限，防止服务端分页溢出。
 */
export function isSafePageForSize(page: number, pageSize: number): boolean {
  if (!Number.isSafeInteger(page) || page < 1) return false
  if (!Number.isSafeInteger(pageSize) || pageSize < 1) return false
  const offset = (page - 1) * pageSize
  if (!Number.isSafeInteger(offset) || offset < 0) return false
  return offset + pageSize <= MAX_INT32
}

/**
 * 校验是否为无害站内普通锚点（排除 `#/...`、含 `=`/`?` 等参数或超长片段）。
 */
export function isSafeHashAnchor(hash: string | null | undefined): boolean {
  const raw = String(hash ?? '')
  return Boolean(raw) && !raw.startsWith('#/') && SAFE_ANCHOR_RE.test(raw)
}

/**
 * 查询规范化路径是否命中未迁旧控制台路由表。
 */
export function getUnmigratedRouteMeta(
  pathname: string,
): UnmigratedConsoleRouteMeta | null {
  const trimmed = String(pathname || '').trim()
  if (!trimmed.startsWith('/')) return null
  const normalized =
    trimmed.length > 1 && trimmed.endsWith('/')
      ? trimmed.slice(0, -1)
      : trimmed
  if (
    Object.prototype.hasOwnProperty.call(UNMIGRATED_CONSOLE_ROUTES, normalized)
  ) {
    return UNMIGRATED_CONSOLE_ROUTES[normalized as UnmigratedConsoleRoutePath]
  }
  return null
}

function parseStrictPositiveInt(raw: unknown): number | undefined {
  if (typeof raw === 'number') {
    return Number.isSafeInteger(raw) && raw >= 1 ? raw : undefined
  }
  if (typeof raw === 'string') {
    if (!POSITIVE_INT_RE.test(raw)) return undefined
    const num = Number(raw)
    return Number.isSafeInteger(num) && num >= 1 ? num : undefined
  }
  return undefined
}

function parseStrictAccountsPageSize(
  raw: unknown,
): AccountsPageSize | undefined {
  if (typeof raw === 'number') {
    return parseAccountsPageSize(raw) ?? undefined
  }
  if (typeof raw === 'string') {
    if (!POSITIVE_INT_RE.test(raw)) return undefined
    return parseAccountsPageSize(raw) ?? undefined
  }
  return undefined
}

function parseStrictKeysPageSize(raw: unknown): KeysPageSize | undefined {
  if (typeof raw === 'number') {
    return parseKeysPageSize(raw) ?? undefined
  }
  if (typeof raw === 'string') {
    if (!POSITIVE_INT_RE.test(raw)) return undefined
    return parseKeysPageSize(raw) ?? undefined
  }
  return undefined
}

export const accountsSearchSchema = z
  .object({
    channel: z.enum(ACCOUNT_CHANNELS).optional().catch(undefined),
    status: z.enum(ACCOUNT_STATUSES).optional().catch(undefined),
    page: z
      .union([z.string(), z.number()])
      .optional()
      .transform((val) => {
        const parsed = parseStrictPositiveInt(val)
        return parsed && parsed > 1 ? parsed : undefined
      })
      .catch(undefined),
    page_size: z
      .union([z.string(), z.number()])
      .optional()
      .transform((val) => parseStrictAccountsPageSize(val))
      .catch(undefined),
  })
  .strip()
  .transform((data) => {
    const effectivePageSize = data.page_size ?? 20
    const safePage =
      data.page !== undefined && isSafePageForSize(data.page, effectivePageSize)
        ? data.page
        : undefined
    return {
      channel: data.channel,
      status: data.status,
      page: safePage,
      page_size: data.page_size,
    }
  })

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

export const keysSearchSchema = z
  .object({
    status: z.enum(KEYS_STATUSES).optional().catch(undefined),
    page: z
      .union([z.string(), z.number()])
      .optional()
      .transform((val) => {
        const parsed = parseStrictPositiveInt(val)
        return parsed && parsed > 1 ? parsed : undefined
      })
      .catch(undefined),
    page_size: z
      .union([z.string(), z.number()])
      .optional()
      .transform((val) => parseStrictKeysPageSize(val))
      .catch(undefined),
  })
  .strip()
  .transform((data) => {
    const effectivePageSize = data.page_size ?? DEFAULT_KEYS_PAGE_SIZE
    const safePage =
      data.page !== undefined && isSafePageForSize(data.page, effectivePageSize)
        ? data.page
        : undefined
    return {
      status: data.status,
      page: safePage,
      page_size: data.page_size,
    }
  })

export function parseKeysSearch(
  raw: Record<string, unknown>,
): KeysUrlSearch {
  const parsed = keysSearchSchema.safeParse(raw)
  if (!parsed.success) return {}
  const result: KeysUrlSearch = {}
  if (parsed.data.status) result.status = parsed.data.status
  if (parsed.data.page && parsed.data.page > 1) result.page = parsed.data.page
  if (parsed.data.page_size) result.page_size = parsed.data.page_size
  return result
}

/**
 * 依据兼容基线规范化首次进入 `/keys` 时的 URL 查询：
 * - 裸 `/keys`（无 status/page/page_size）：使用已保存页长偏好（默认 10）；
 * - 携带筛选或页码的分享链接（未显式传 page_size）：补默认 10，绝不改写页长偏好；
 * - 返回是否需要通过 replace 规范化当前历史项，避免多出一层后退记录。
 */
export function resolveNormalizedKeysSearch(
  current: KeysUrlSearch,
): { normalized: KeysUrlSearch; needsReplace: boolean } {
  if (current.page_size !== undefined) {
    return { normalized: current, needsReplace: false }
  }
  const hasExplicitParams =
    current.status !== undefined || current.page !== undefined
  const fallbackSize: KeysPageSize = hasExplicitParams
    ? DEFAULT_KEYS_PAGE_SIZE
    : readKeysPageSizePreference()
  return {
    normalized: {
      ...current,
      page_size: fallbackSize,
    },
    needsReplace: true,
  }
}

export function buildKeysSearch(params: {
  status?: KeysStatusFilter
  page?: number
  pageSize?: KeysPageSize
}): KeysUrlSearch {
  const out: KeysUrlSearch = {}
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
 * 复用 `runtimePaths` 严格边界校验，拒绝协议、点段、反斜杠与编码穿越。
 */
export function getRouterBasePath(rawBase = import.meta.env.BASE_URL): string {
  const prefix = mountBasePrefix(rawBase)
  return prefix || '/'
}

type RawQueryRecord = Record<string, string | string[]>

/**
 * 将 `URLSearchParams` 转换为保留重复键信息的记录：
 * 凡出现重复同名键一律保留为数组，后续按歧义无效参数丢弃，杜绝首值走私。
 */
function searchParamsToRawQuery(params: URLSearchParams): RawQueryRecord {
  const out: RawQueryRecord = {}
  for (const [key, value] of params.entries()) {
    const existing = out[key]
    if (existing === undefined) {
      out[key] = value
    } else if (Array.isArray(existing)) {
      existing.push(value)
    } else {
      out[key] = [existing, value]
    }
  }
  return out
}

function readSingleQueryParam(
  raw: RawQueryRecord,
  key: string,
): { present: boolean; duplicate: boolean; value: string } {
  if (!Object.prototype.hasOwnProperty.call(raw, key)) {
    return { present: false, duplicate: false, value: '' }
  }
  const entry = raw[key]
  if (entry === undefined) {
    return { present: false, duplicate: false, value: '' }
  }
  if (Array.isArray(entry)) {
    return { present: true, duplicate: true, value: '' }
  }
  return { present: true, duplicate: false, value: entry }
}

function stringifyCanonicalQuery(query: Record<string, string>): string {
  const entries = Object.entries(query)
  if (entries.length === 0) return ''
  const params = new URLSearchParams()
  for (const [key, value] of entries) {
    params.set(key, value)
  }
  return params.toString()
}

function buildFullPath(path: string, query: Record<string, string>): string {
  const qs = stringifyCanonicalQuery(query)
  return qs ? `${path}?${qs}` : path
}

interface ParsedAccountsQueryMeta {
  readonly search: AccountsUrlSearch
  readonly hasAnyManagedListParam: boolean
  readonly hasExplicitPageSize: boolean
  /** 原始参数仅含合法但规范化省略的默认列表参数（如 `?page=1`、`?channel=all`），用于保留非裸列表语义 */
  readonly hasValidOmittedListParam: boolean
  readonly hadNormalizedOrDropped: boolean
}

function parseAccountsRawQuery(raw: RawQueryRecord): ParsedAccountsQueryMeta {
  const rawKeys = Object.keys(raw)
  let hadNormalizedOrDropped = rawKeys.some(
    (key) => !ACCOUNTS_MANAGED_QUERY_KEYS.has(key),
  )
  const hasAnyManagedListParam = rawKeys.some((key) =>
    ACCOUNTS_MANAGED_QUERY_KEYS.has(key),
  )
  let hasValidOmittedListParam = false

  // 1. 先解析 page_size（重复键一律丢弃）
  const pageSizeEntry = readSingleQueryParam(raw, 'page_size')
  let pageSize: AccountsPageSize | undefined
  let hasExplicitPageSize = false
  if (pageSizeEntry.present) {
    const parsed = !pageSizeEntry.duplicate
      ? parseStrictAccountsPageSize(pageSizeEntry.value)
      : undefined
    if (parsed !== undefined) {
      pageSize = parsed
      hasExplicitPageSize = true
    } else {
      hadNormalizedOrDropped = true
    }
  }

  // 2. 基于最终页长校验 page（拒绝重复键、非正整数及 int32 偏移溢出）
  const pageEntry = readSingleQueryParam(raw, 'page')
  let page: number | undefined
  if (pageEntry.present) {
    const parsed = !pageEntry.duplicate
      ? parseStrictPositiveInt(pageEntry.value)
      : undefined
    const effectiveSize = pageSize ?? 20
    if (parsed !== undefined && isSafePageForSize(parsed, effectiveSize)) {
      if (parsed === 1) {
        hasValidOmittedListParam = true
        hadNormalizedOrDropped = true
      } else {
        page = parsed
      }
    } else {
      hadNormalizedOrDropped = true
    }
  }

  // 3. 解析 channel 与 status（重复键一律丢弃，all 视为合法默认项）
  const channelEntry = readSingleQueryParam(raw, 'channel')
  let channel: AccountChannel | undefined
  if (channelEntry.present) {
    if (!channelEntry.duplicate && channelEntry.value === 'all') {
      hasValidOmittedListParam = true
      hadNormalizedOrDropped = true
    } else if (
      !channelEntry.duplicate &&
      ACCOUNT_CHANNEL_SET.has(channelEntry.value)
    ) {
      channel = channelEntry.value as AccountChannel
    } else {
      hadNormalizedOrDropped = true
    }
  }

  const statusEntry = readSingleQueryParam(raw, 'status')
  let status: AccountEffectiveStatus | undefined
  if (statusEntry.present) {
    if (!statusEntry.duplicate && statusEntry.value === 'all') {
      hasValidOmittedListParam = true
      hadNormalizedOrDropped = true
    } else if (
      !statusEntry.duplicate &&
      ACCOUNT_STATUS_SET.has(statusEntry.value)
    ) {
      status = statusEntry.value as AccountEffectiveStatus
    } else {
      hadNormalizedOrDropped = true
    }
  }

  const search: AccountsUrlSearch = {}
  if (channel) search.channel = channel
  if (status) search.status = status
  if (page) search.page = page
  if (pageSize) search.page_size = pageSize

  return {
    search,
    hasAnyManagedListParam,
    hasExplicitPageSize,
    hasValidOmittedListParam,
    hadNormalizedOrDropped,
  }
}

function serializeAccountsSearchQuery(
  search: AccountsUrlSearch,
): Record<string, string> {
  const out: Record<string, string> = {}
  if (search.channel) out.channel = search.channel
  if (search.status) out.status = search.status
  if (search.page && search.page > 1) out.page = String(search.page)
  if (search.page_size) out.page_size = String(search.page_size)
  return out
}

interface ParsedKeysQueryMeta {
  readonly search: KeysUrlSearch
  readonly hasAnyManagedListParam: boolean
  readonly hasExplicitPageSize: boolean
  /** 原始参数仅含合法但规范化省略的默认列表参数（如 `?page=1`、`?status=all`），用于保留非裸列表语义 */
  readonly hasValidOmittedListParam: boolean
  readonly hadNormalizedOrDropped: boolean
}

function parseKeysRawQuery(raw: RawQueryRecord): ParsedKeysQueryMeta {
  const rawKeys = Object.keys(raw)
  let hadNormalizedOrDropped = rawKeys.some(
    (key) => !KEYS_MANAGED_QUERY_KEYS.has(key),
  )
  const hasAnyManagedListParam = rawKeys.some((key) =>
    KEYS_MANAGED_QUERY_KEYS.has(key),
  )
  let hasValidOmittedListParam = false

  // 1. 先解析 page_size（重复键一律丢弃）
  const pageSizeEntry = readSingleQueryParam(raw, 'page_size')
  let pageSize: KeysPageSize | undefined
  let hasExplicitPageSize = false
  if (pageSizeEntry.present) {
    const parsed = !pageSizeEntry.duplicate
      ? parseStrictKeysPageSize(pageSizeEntry.value)
      : undefined
    if (parsed !== undefined) {
      pageSize = parsed
      hasExplicitPageSize = true
    } else {
      hadNormalizedOrDropped = true
    }
  }

  // 2. 基于最终页长校验 page（拒绝重复键、非正整数及 int32 偏移溢出）
  const pageEntry = readSingleQueryParam(raw, 'page')
  let page: number | undefined
  if (pageEntry.present) {
    const parsed = !pageEntry.duplicate
      ? parseStrictPositiveInt(pageEntry.value)
      : undefined
    const effectiveSize = pageSize ?? DEFAULT_KEYS_PAGE_SIZE
    if (parsed !== undefined && isSafePageForSize(parsed, effectiveSize)) {
      if (parsed === 1) {
        hasValidOmittedListParam = true
        hadNormalizedOrDropped = true
      } else {
        page = parsed
      }
    } else {
      hadNormalizedOrDropped = true
    }
  }

  // 3. 解析 status（重复键一律丢弃，all 视为合法默认项）
  const statusEntry = readSingleQueryParam(raw, 'status')
  let status: KeysStatus | undefined
  if (statusEntry.present) {
    if (!statusEntry.duplicate && statusEntry.value === 'all') {
      hasValidOmittedListParam = true
      hadNormalizedOrDropped = true
    } else if (
      !statusEntry.duplicate &&
      KEYS_STATUS_SET.has(statusEntry.value)
    ) {
      status = statusEntry.value as KeysStatus
    } else {
      hadNormalizedOrDropped = true
    }
  }

  const search: KeysUrlSearch = {}
  if (status) search.status = status
  if (page) search.page = page
  if (pageSize) search.page_size = pageSize

  return {
    search,
    hasAnyManagedListParam,
    hasExplicitPageSize,
    hasValidOmittedListParam,
    hadNormalizedOrDropped,
  }
}

function serializeKeysSearchQuery(
  search: KeysUrlSearch,
): Record<string, string> {
  const out: Record<string, string> = {}
  if (search.status) out.status = search.status
  if (search.page && search.page > 1) out.page = String(search.page)
  if (search.page_size) out.page_size = String(search.page_size)
  return out
}

export interface SafeTargetResult {
  readonly valid: boolean
  readonly name: F3RouteName
  readonly path: F3ConsoleRoutePath
  readonly query: Record<string, string>
  readonly fullPath: string
  /** 原始输入存在被规范化、剥离或重定向的差异（如未迁旧路由、重复/多余/敏感参数、尾斜杠） */
  readonly normalized: boolean
  /** 原始安全路径若命中未迁旧控制台路由，保留其归属阶段元数据供审计 */
  readonly unmigrated?: UnmigratedConsoleRouteMeta
}

export interface SafeTargetOptions {
  /** 是否允许命中公共页（/setup、/login）；默认 false（登录回跳禁止指向公共页） */
  allowPublicRoutes?: boolean
  /** 允许在解析前按挂载基址剥离一次前缀（用于兼容已带单次前缀的回跳参数） */
  basePath?: string | null
  /** 仅用于 `/login?redirect=...` 内部回跳参数的单次前缀剥离（避免外层已剥离基址被二次剥离） */
  redirectBasePath?: string | null
  /** 若为 true，且命中 `/accounts` 无显式 `page_size` 时按裸列表偏好或默认 20 补齐 */
  normalizeAccountsPageSize?: boolean
  /** 若为 true，且命中 `/keys` 无显式 `page_size` 时按裸列表偏好或默认 10 补齐；缺省沿用 `normalizeAccountsPageSize` */
  normalizeKeysPageSize?: boolean
  /** 内部递归保护，阻止 `/login?redirect=/login?...` 嵌套 */
  depth?: number
}

const FALLBACK_OVERVIEW: SafeTargetResult = {
  valid: false,
  name: 'overview',
  path: '/',
  query: {},
  fullPath: '/',
  normalized: true,
}

/**
 * 将任意输入解析并重建为 F1 规范站内目标（严格对齐 P5 `target-and-bootstrap` 与 `query-codec`）：
 * - 拒绝外链协议、`//`、路径反斜杠、点段 `.`/`..`、编码穿越 `%2f`/`%5c`/`%2e`、控制字符、fragment `#` 与后端保留命名空间；
 * - 重复同名查询参数按歧义无效丢弃，禁止取首值走私；
 * - 显式仅带 `?page=1` 等合法省略参数的账号深链补 `page_size=20`，保留非裸列表语义；
 * - 未迁旧路由与未知路径不注册空壳，一律安全回落至 `/`（概览）。
 */
export function safeTarget(
  raw: unknown,
  options?: SafeTargetOptions,
): SafeTargetResult {
  if (typeof raw !== 'string') return FALLBACK_OVERVIEW
  if (!raw || hasControlChar(raw)) return FALLBACK_OVERVIEW
  if (raw !== raw.trim()) return FALLBACK_OVERVIEW
  if (!raw.startsWith('/') || raw.startsWith('//') || raw.includes('#')) {
    return FALLBACK_OVERVIEW
  }
  if (URL_SCHEME_RE.test(raw)) return FALLBACK_OVERVIEW

  const queryIdx = raw.indexOf('?')
  const rawPath = queryIdx >= 0 ? raw.slice(0, queryIdx) : raw
  const rawSearch = queryIdx >= 0 ? raw.slice(queryIdx + 1) : ''

  // 反斜杠与编码分隔符拦截作用于路径部分，防止路径穿越并避免 query 偶含反斜杠误伤整页
  if (
    !rawPath.startsWith('/') ||
    rawPath.includes('//') ||
    rawPath.includes('\\') ||
    ENCODED_DANGEROUS_PATH_RE.test(rawPath)
  ) {
    return FALLBACK_OVERVIEW
  }

  // 严格拒绝路径中的点段（. / ..）
  const rawSegments = rawPath.split('/').slice(1)
  if (rawSegments.some((seg) => seg === '.' || seg === '..')) {
    return FALLBACK_OVERVIEW
  }

  // 仅当显式传入非根 basePath 时剥离单次挂载前缀，双前缀 `/jovemage/jovemage/...` 留作非法路径直接拒绝
  let strippedPath = rawPath
  const basePrefix =
    options?.basePath !== undefined ? mountBasePrefix(options.basePath) : ''
  let strippedBaseOnce = false
  if (basePrefix) {
    if (rawPath === basePrefix || rawPath === `${basePrefix}/`) {
      strippedPath = '/'
      strippedBaseOnce = true
    } else if (rawPath.startsWith(`${basePrefix}/`)) {
      strippedPath = rawPath.slice(basePrefix.length)
      strippedBaseOnce = true
    }
  }

  const lookupPath =
    strippedPath.length > 1 && strippedPath.endsWith('/')
      ? strippedPath.slice(0, -1)
      : strippedPath
  const trailingNormalized = lookupPath !== strippedPath

  if (isReservedBackendPath(lookupPath)) {
    return FALLBACK_OVERVIEW
  }

  const allowPublic = Boolean(options?.allowPublicRoutes)

  if (lookupPath === '/') {
    const rawQuery = rawSearch
      ? searchParamsToRawQuery(new URLSearchParams(rawSearch))
      : {}
    const hasQuery = Object.keys(rawQuery).length > 0
    return {
      valid: true,
      name: 'overview',
      path: '/',
      query: {},
      fullPath: '/',
      normalized: strippedBaseOnce || trailingNormalized || hasQuery,
    }
  }

  if (lookupPath === '/monitor') {
    const rawQuery = rawSearch
      ? searchParamsToRawQuery(new URLSearchParams(rawSearch))
      : {}
    const hasQuery = Object.keys(rawQuery).length > 0
    return {
      valid: true,
      name: 'monitor',
      path: '/monitor',
      query: {},
      fullPath: '/monitor',
      normalized: strippedBaseOnce || trailingNormalized || hasQuery,
    }
  }

  if (lookupPath === '/setup') {
    if (!allowPublic) return FALLBACK_OVERVIEW
    const rawQuery = rawSearch
      ? searchParamsToRawQuery(new URLSearchParams(rawSearch))
      : {}
    const hasQuery = Object.keys(rawQuery).length > 0
    return {
      valid: true,
      name: 'setup',
      path: '/setup',
      query: {},
      fullPath: '/setup',
      normalized: strippedBaseOnce || trailingNormalized || hasQuery,
    }
  }

  if (lookupPath === '/login') {
    if (!allowPublic) return FALLBACK_OVERVIEW
    const depth = options?.depth ?? 0
    const rawQuery = rawSearch
      ? searchParamsToRawQuery(new URLSearchParams(rawSearch))
      : {}
    const rawQueryKeys = Object.keys(rawQuery)
    const redirectEntry = readSingleQueryParam(rawQuery, 'redirect')
    let sanitizedQuery: Record<string, string> = {}
    if (
      depth === 0 &&
      redirectEntry.present &&
      !redirectEntry.duplicate &&
      redirectEntry.value
    ) {
      const inner = safeTarget(redirectEntry.value, {
        allowPublicRoutes: false,
        basePath:
          options?.redirectBasePath !== undefined
            ? options.redirectBasePath
            : options?.basePath,
        depth: 1,
      })
      if (inner.valid && inner.fullPath !== '/') {
        sanitizedQuery = { redirect: inner.fullPath }
      }
    }
    const fullPath = buildFullPath('/login', sanitizedQuery)
    const queryNormalized =
      rawQueryKeys.length > 0 &&
      (rawQueryKeys.length !== Object.keys(sanitizedQuery).length ||
        rawSearch !== stringifyCanonicalQuery(sanitizedQuery))
    return {
      valid: true,
      name: 'login',
      path: '/login',
      query: sanitizedQuery,
      fullPath,
      normalized:
        strippedBaseOnce ||
        trailingNormalized ||
        queryNormalized ||
        fullPath !== raw,
    }
  }

  if (lookupPath === '/accounts') {
    const rawQuery = rawSearch
      ? searchParamsToRawQuery(new URLSearchParams(rawSearch))
      : {}
    const parsed = parseAccountsRawQuery(rawQuery)
    const nextSearch: AccountsUrlSearch = { ...parsed.search }

    const hasRemainingFilterOrPage =
      nextSearch.channel !== undefined ||
      nextSearch.status !== undefined ||
      nextSearch.page !== undefined

    if (nextSearch.page_size === undefined) {
      if (options?.normalizeAccountsPageSize) {
        // 首次直达已登录列表：存在任意受管列表参数时采用默认 20，真正裸列表读本地偏好
        nextSearch.page_size = parsed.hasAnyManagedListParam
          ? 20
          : readAccountsPageSizePreference()
      } else if (parsed.hasValidOmittedListParam && !hasRemainingFilterOrPage) {
        // 显式仅带 `?page=1` 等默认列表参数的分享链：补 `page_size=20` 保留非裸列表语义
        nextSearch.page_size = 20
      }
    }

    const sanitizedQuery = serializeAccountsSearchQuery(nextSearch)
    const fullPath = buildFullPath('/accounts', sanitizedQuery)
    const queryNormalized =
      parsed.hadNormalizedOrDropped ||
      rawSearch !== stringifyCanonicalQuery(sanitizedQuery)

    return {
      valid: true,
      name: 'accounts',
      path: '/accounts',
      query: sanitizedQuery,
      fullPath,
      normalized:
        strippedBaseOnce ||
        trailingNormalized ||
        queryNormalized ||
        fullPath !== raw,
    }
  }

  if (lookupPath === '/keys') {
    const rawQuery = rawSearch
      ? searchParamsToRawQuery(new URLSearchParams(rawSearch))
      : {}
    const parsed = parseKeysRawQuery(rawQuery)
    const nextSearch: KeysUrlSearch = { ...parsed.search }

    const hasRemainingFilterOrPage =
      nextSearch.status !== undefined || nextSearch.page !== undefined
    const shouldNormalizeKeysPageSize =
      options?.normalizeKeysPageSize ?? options?.normalizeAccountsPageSize ?? false

    if (nextSearch.page_size === undefined) {
      if (shouldNormalizeKeysPageSize) {
        // 首次直达已登录列表：存在任意受管列表参数时采用默认 10，真正裸列表读本地偏好
        nextSearch.page_size = parsed.hasAnyManagedListParam
          ? DEFAULT_KEYS_PAGE_SIZE
          : readKeysPageSizePreference()
      } else if (parsed.hasValidOmittedListParam && !hasRemainingFilterOrPage) {
        // 显式仅带 `?page=1` 或 `?status=all` 等默认列表参数的分享链：补 `page_size=10` 保留非裸列表语义
        nextSearch.page_size = DEFAULT_KEYS_PAGE_SIZE
      }
    }

    const sanitizedQuery = serializeKeysSearchQuery(nextSearch)
    const fullPath = buildFullPath('/keys', sanitizedQuery)
    const queryNormalized =
      parsed.hadNormalizedOrDropped ||
      rawSearch !== stringifyCanonicalQuery(sanitizedQuery)

    return {
      valid: true,
      name: 'keys',
      path: '/keys',
      query: sanitizedQuery,
      fullPath,
      normalized:
        strippedBaseOnce ||
        trailingNormalized ||
        queryNormalized ||
        fullPath !== raw,
    }
  }

  if (lookupPath === '/proxy') {
    const rawQuery = rawSearch
      ? searchParamsToRawQuery(new URLSearchParams(rawSearch))
      : {}
    const hasQuery = Object.keys(rawQuery).length > 0
    return {
      valid: true,
      name: 'proxy',
      path: '/proxy',
      query: {},
      fullPath: '/proxy',
      normalized: strippedBaseOnce || trailingNormalized || hasQuery,
    }
  }

  const unmigrated = getUnmigratedRouteMeta(lookupPath)
  if (unmigrated) {
    return {
      ...FALLBACK_OVERVIEW,
      unmigrated,
    }
  }

  return FALLBACK_OVERVIEW
}

/**
 * 登录安全回跳白名单：
 * 仅允许受控内部业务路由 `/`、`/monitor`、`/accounts`、`/keys`（含白名单查询参数）与 `/proxy`（零查询参数），
 * 剥离所有敏感、重复与未知参数，拒绝 `/setup`、`/login`、后端保留命名空间、未迁旧路由、外部链接、
 * 协议相对路径、点段穿越、编码分隔符与重复基址前缀。
 */
export function sanitizeRedirectTarget(
  raw: string | null | undefined,
  basePath = getRouterBasePath(),
): string {
  return safeTarget(raw, {
    allowPublicRoutes: false,
    basePath,
  }).fullPath
}

export type TrustedRouterDestination =
  | { readonly to: '/' }
  | { readonly to: '/monitor' }
  | { readonly to: '/accounts'; readonly search: AccountsUrlSearch }
  | { readonly to: '/keys'; readonly search: KeysUrlSearch }
  | { readonly to: '/proxy' }

/**
 * 集中式可信路由目标解析器：
 * 将任意原始回跳字符串经 `sanitizeRedirectTarget` 与白名单查询解析为强类型路由目标，
 * 供根路由启动重试、登录页回跳与各路由统一复用，杜绝重复 `new URL(...)` 分支。
 */
export function resolveTrustedRouterTarget(
  rawTarget: string | null | undefined,
  basePath = getRouterBasePath(),
): TrustedRouterDestination {
  const safe = sanitizeRedirectTarget(rawTarget, basePath)
  const resolved = safeTarget(safe, {
    allowPublicRoutes: false,
    basePath: null,
  })
  if (resolved.path === '/monitor') {
    return { to: '/monitor' }
  }
  if (resolved.path === '/accounts') {
    return {
      to: '/accounts',
      search: parseAccountsSearch(resolved.query),
    }
  }
  if (resolved.path === '/keys') {
    return {
      to: '/keys',
      search: parseKeysSearch(resolved.query),
    }
  }
  if (resolved.path === '/proxy') {
    return { to: '/proxy' }
  }
  return { to: '/' }
}

/**
 * 控制台主导航点击目标转换器：将侧栏路径统一映射为强类型导航目标（列表页携带空 search 触发默认偏好补齐）。
 */
export function resolveConsoleNavDestination(
  to: TrustedRouterDestination['to'],
): TrustedRouterDestination {
  switch (to) {
    case '/monitor':
      return { to: '/monitor' }
    case '/accounts':
      return { to: '/accounts', search: {} }
    case '/keys':
      return { to: '/keys', search: {} }
    case '/proxy':
      return { to: '/proxy' }
    default:
      return { to: '/' }
  }
}

/**
 * 解析根入口旧 Hash 书签（`#/...`），仅解析 hash 内部路径与查询，绝不合并外层 query。
 * 支持 `/setup`、`/login`、`/`、`/monitor`、`/accounts`、`/keys`、`/proxy`；未迁旧路由与非法路径安全落回 `/`。
 */
export function parseLegacyHashTarget(
  rawHash: string,
  options?: Pick<
    SafeTargetOptions,
    'redirectBasePath' | 'normalizeAccountsPageSize' | 'normalizeKeysPageSize'
  >,
): SafeTargetResult | null {
  if (!rawHash.startsWith('#/')) return null
  const legacyCandidate = rawHash.slice(1)
  const innerHashIdx = legacyCandidate.indexOf('#')
  const cleanedCandidate =
    innerHashIdx >= 0
      ? legacyCandidate.slice(0, innerHashIdx)
      : legacyCandidate
  return safeTarget(cleanedCandidate, {
    allowPublicRoutes: true,
    basePath: null,
    redirectBasePath: options?.redirectBasePath,
    normalizeAccountsPageSize: options?.normalizeAccountsPageSize,
    normalizeKeysPageSize: options?.normalizeKeysPageSize,
  })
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
  basePath = getRouterBasePath(),
): LoginUrlSearch {
  if (!raw || typeof raw !== 'object') return {}
  const redirectVal = raw.redirect
  if (typeof redirectVal !== 'string' || !redirectVal) return {}
  const safe = sanitizeRedirectTarget(redirectVal, basePath)
  return safe === '/' ? {} : { redirect: safe }
}

/**
 * TanStack Router 合法最小 `history.state` 结构（不含任何 URL 或原始目标字符串）。
 */
export interface SanitizedRouterHistoryState {
  readonly __TSR_index: number
  readonly key: string
  readonly __TSR_key: string
}

/**
 * 校验并清洗浏览器 `history.state`：
 * - 严禁将原始目标 URL 或查询字符串写入 `history.state`；
 * - 仅在状态已为干净的最小 TanStack Router 结构且 URL 未发生重写时原样保留；
 * - 凡检测到未知键、旧 Vue Router 残留字段（`current`/`back`/`forward` 等）、非标类型或敏感字段，一律重建为 `null`。
 */
export function sanitizeHistoryState(
  rawState: unknown,
  urlChanged = false,
): { state: SanitizedRouterHistoryState | null; stateChanged: boolean } {
  if (rawState === null || rawState === undefined) {
    return { state: null, stateChanged: false }
  }

  if (typeof rawState !== 'object' || Array.isArray(rawState)) {
    return { state: null, stateChanged: true }
  }

  const record = rawState as Record<string, unknown>
  const keys = Object.keys(record)
  const hasOnlyAllowedKeys =
    keys.length > 0 && keys.every((k) => ALLOWED_TSR_HISTORY_STATE_KEYS.has(k))

  const indexVal = record.__TSR_index
  const keyVal = record.key
  const tsrKeyVal = record.__TSR_key

  const isCleanTsrState =
    hasOnlyAllowedKeys &&
    typeof indexVal === 'number' &&
    Number.isSafeInteger(indexVal) &&
    indexVal >= 0 &&
    typeof keyVal === 'string' &&
    SAFE_HISTORY_KEY_RE.test(keyVal) &&
    typeof tsrKeyVal === 'string' &&
    SAFE_HISTORY_KEY_RE.test(tsrKeyVal) &&
    keyVal === tsrKeyVal

  if (!isCleanTsrState || urlChanged) {
    return { state: null, stateChanged: true }
  }

  return {
    state: {
      __TSR_index: indexVal,
      key: keyVal,
      __TSR_key: tsrKeyVal,
    },
    stateChanged: false,
  }
}

export interface InitialLocationInput {
  pathname: string
  search: string
  hash: string
  historyState: unknown
  mountBase?: string | null
  normalizeAccountsPageSize?: boolean
  normalizeKeysPageSize?: boolean
}

export interface InitialSanitizedLocationResult {
  readonly needsReplace: boolean
  readonly targetUrl: string
  readonly appFullPath: string
  readonly target: SafeTargetResult
  readonly migratedFromLegacyHash: boolean
  readonly sanitizedState: SanitizedRouterHistoryState | null
  readonly stateChanged: boolean
}

/**
 * 路由挂载前执行的纯函数启动预清洗器：
 * 1. 先按可信 `mountBase` 剥离单次挂载前缀；
 * 2. 仅在应用根入口（`/` 或 `/index.html`）识别 `#/...` 旧 Hash 书签，绝不合并外层 query，
 *    绝不允许 `#/...` 覆盖有效 History 路径；
 * 3. 普通无害锚点 `#section-1` 仅在非公共已迁页（`/`、`/monitor`、`/accounts`、`/keys`、`/proxy`）保留，
 *    `/setup`、`/login` 与回落页一律剥离 hash；
 * 4. 清洗 `history.state`，绝不复制原始目标字符串到 `history.state`。
 */
export function computeInitialSanitizedLocation(
  input: InitialLocationInput,
): InitialSanitizedLocationResult {
  const mountBase = normalizeMountBase(input.mountBase || '/')
  const rawPathname = String(input.pathname || '/')
  const rawSearch = String(input.search || '')
  const rawHash = String(input.hash || '')

  const stripped = stripMountBase(rawPathname, mountBase)
  const isAtRootEntry =
    stripped.matched &&
    (stripped.appPath === '/' || stripped.appPath === '/index.html')

  let target: SafeTargetResult
  let migratedFromLegacyHash = false
  let keptAnchor = ''

  if (isAtRootEntry && rawHash.startsWith('#/')) {
    // 旧 Hash 书签单次迁移：仅解析 hash 内部路径与查询，绝不合并外层 query
    migratedFromLegacyHash = true
    target =
      parseLegacyHashTarget(rawHash, {
        redirectBasePath: mountBase,
        normalizeAccountsPageSize: input.normalizeAccountsPageSize,
        normalizeKeysPageSize: input.normalizeKeysPageSize,
      }) ?? FALLBACK_OVERVIEW
  } else if (!stripped.matched) {
    target = FALLBACK_OVERVIEW
  } else {
    const appPathForLookup =
      stripped.appPath === '/index.html' ? '/' : stripped.appPath
    const candidate = `${appPathForLookup}${rawSearch}`
    target = safeTarget(candidate, {
      allowPublicRoutes: true,
      basePath: null,
      redirectBasePath: mountBase,
      normalizeAccountsPageSize: input.normalizeAccountsPageSize,
      normalizeKeysPageSize: input.normalizeKeysPageSize,
    })

    // 仅非公共已迁页（`/`、`/monitor`、`/accounts`、`/keys`、`/proxy`）允许保留无害普通锚点；`/setup`、`/login` 与回落页严禁保留任何 hash
    if (
      target.valid &&
      target.name !== 'login' &&
      target.name !== 'setup' &&
      isSafeHashAnchor(rawHash)
    ) {
      keptAnchor = rawHash
    }
  }

  const appFullPath = `${target.fullPath}${keptAnchor}`
  const targetUrl = joinMountBase(appFullPath, mountBase)
  const currentBrowserUrl = `${rawPathname}${rawSearch}${rawHash}`
  const urlChanged = targetUrl !== currentBrowserUrl

  const { state: sanitizedState, stateChanged } = sanitizeHistoryState(
    input.historyState,
    urlChanged,
  )

  const needsReplace = urlChanged || stateChanged

  return {
    needsReplace,
    targetUrl,
    appFullPath,
    target,
    migratedFromLegacyHash,
    sanitizedState,
    stateChanged,
  }
}

export interface SanitizeBrowserLocationOptions {
  /** 是否允许在首次进入裸 `/accounts` 时按本地偏好补齐 `page_size`（默认 false） */
  normalizeAccountsPageSize?: boolean
  /** 是否允许在首次进入裸 `/keys` 时按本地偏好补齐 `page_size`（缺省沿用 `normalizeAccountsPageSize`） */
  normalizeKeysPageSize?: boolean
  /** 测试隔离用自定义 window 对象 */
  targetWindow?: Pick<Window, 'location' | 'history'>
}

/**
 * 在创建 TanStack Router 浏览器历史前执行单次位置与 `history.state` 清洗。
 * 若 URL 或 `history.state` 含旧 Hash、敏感/重复参数、非法路径或污染字段，仅执行单次 `history.replaceState`。
 */
export function sanitizeBrowserLocationBeforeRouter(
  mountBase = import.meta.env.BASE_URL,
  options?: SanitizeBrowserLocationOptions,
): InitialSanitizedLocationResult | null {
  const win =
    options?.targetWindow ??
    (typeof window !== 'undefined' ? window : undefined)
  if (!win) return null

  const result = computeInitialSanitizedLocation({
    pathname: win.location.pathname,
    search: win.location.search,
    hash: win.location.hash,
    historyState: win.history.state,
    mountBase,
    normalizeAccountsPageSize: options?.normalizeAccountsPageSize,
    normalizeKeysPageSize: options?.normalizeKeysPageSize,
  })

  if (result.needsReplace) {
    win.history.replaceState(result.sanitizedState, '', result.targetUrl)
  }

  return result
}

/**
 * 在路由器挂载前或导航落定后，对给定相对 href 执行白名单路径与查询清洗：
 * - 拒绝非相对路径、外链协议、`//`、控制字符、点段穿越与双前缀；
 * - 支持根入口 `#/...` 旧 Hash 迁移；
 * - `/setup`、`/monitor`、`/proxy`：剥离全部 query（`/setup` 同时剥离 hash）；
 * - `/login`：仅保留经 `sanitizeRedirectTarget` 清洗的非根 `redirect`，剥离其余参数与 hash；
 * - `/accounts`：仅保留 `channel`、`status`、`page`(>1)、`page_size`，丢弃重复歧义与敏感参数，
 *   保留 `?page=1` 分享链的非裸列表语义（补 `page_size=20` 而不读本地偏好）；
 * - `/keys`：仅保留 `status`、`page`(>1)、`page_size`(10|20|50)，丢弃重复歧义与敏感/私有搜索参数，
 *   保留 `?page=1` / `?status=all` 分享链的非裸列表语义（补 `page_size=10` 而不读本地偏好）；
 * - 未知或未迁旧路由：安全规范为挂载基址下的 `/`。
 */
export function sanitizeLocationHref(
  rawHref: string,
  basePath = getRouterBasePath(),
  options?: {
    normalizeAccountsPageSize?: boolean
    normalizeKeysPageSize?: boolean
  },
): string {
  const mountBase = normalizeMountBase(basePath)
  const raw = String(rawHref ?? '')

  if (
    !raw ||
    hasControlChar(raw) ||
    !raw.startsWith('/') ||
    raw.startsWith('//')
  ) {
    return joinMountBase('/', mountBase)
  }

  const hashIdx = raw.indexOf('#')
  const beforeHash = hashIdx >= 0 ? raw.slice(0, hashIdx) : raw
  const hash = hashIdx >= 0 ? raw.slice(hashIdx) : ''
  const queryIdx = beforeHash.indexOf('?')
  const pathname = queryIdx >= 0 ? beforeHash.slice(0, queryIdx) : beforeHash
  const search = queryIdx >= 0 ? beforeHash.slice(queryIdx) : ''

  return computeInitialSanitizedLocation({
    pathname,
    search,
    hash,
    historyState: null,
    mountBase,
    normalizeAccountsPageSize: options?.normalizeAccountsPageSize,
    normalizeKeysPageSize: options?.normalizeKeysPageSize,
  }).targetUrl
}
