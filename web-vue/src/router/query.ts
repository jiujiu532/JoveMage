/**
 * 四大核心列表（accounts / keys / logs / gallery）统一 URL 查询编解码与规范化。
 *
 * 纯函数模块，零 Vue/DOM/Store 依赖，可供路由守卫、页面控制器、P6 深链接构造器与 Node 单测直接调用。
 */

import type { ListQueryPolicyName } from './pages.ts'

export const MAX_INT32 = 2147483647

export const CANONICAL_CHANNELS = ['chatgpt', 'vivify', 'igly'] as const
export type CanonicalChannelId = (typeof CANONICAL_CHANNELS)[number]
export type ChannelFilterValue = 'all' | CanonicalChannelId

export const ACCOUNTS_STATUS_VALUES = ['normal', 'limited', 'abnormal', 'disabled'] as const
export type AccountsStatusFilter = 'all' | (typeof ACCOUNTS_STATUS_VALUES)[number]

export const KEYS_STATUS_VALUES = ['enabled', 'disabled'] as const
export type KeysStatusFilter = 'all' | (typeof KEYS_STATUS_VALUES)[number]

export const LOGS_TYPE_VALUES = ['call', 'account', 'all'] as const
export type LogsTypeFilter = (typeof LOGS_TYPE_VALUES)[number]

export const LOGS_STATUS_VALUES = ['success', 'failed', 'limited'] as const
export type LogsStatusFilter = 'all' | (typeof LOGS_STATUS_VALUES)[number]

export const IMAGE_TASK_STATUS_VALUES = [
  'submitting',
  'pending_verification',
  'result_saved',
  'succeeded',
  'failed',
] as const
export type ImageTaskStatusFilter = 'all' | (typeof IMAGE_TASK_STATUS_VALUES)[number]

export const LIST_PAGE_SIZE_OPTIONS = {
  accounts: [20, 50, 100] as const,
  keys: [10, 20, 50] as const,
  logs: [20, 50, 100, 200, 500] as const,
  imageTasks: [20, 50, 100] as const,
  gallery: [24, 48, 96] as const,
} as const

export const LIST_DEFAULT_PAGE_SIZE: Readonly<Record<ListQueryPolicyName, number>> = {
  accounts: 20,
  keys: 10,
  logs: 20,
  imageTasks: 20,
  gallery: 24,
}

export interface AccountsListQueryState {
  channel: ChannelFilterValue
  status: AccountsStatusFilter
  page: number
  pageSize: number
}

export interface KeysListQueryState {
  status: KeysStatusFilter
  page: number
  pageSize: number
}

export interface LogsListQueryState {
  type: LogsTypeFilter
  channel: ChannelFilterValue
  status: LogsStatusFilter
  startDate: string
  endDate: string
  page: number
  pageSize: number
}

export interface ImageTasksListQueryState {
  channel: ChannelFilterValue
  status: ImageTaskStatusFilter
  startDate: string
  endDate: string
  page: number
  pageSize: number
}

export interface GalleryListQueryState {
  channel: ChannelFilterValue
  startDate: string
  endDate: string
  page: number
  pageSize: number
}

export interface ListQueryStateMap {
  accounts: AccountsListQueryState
  keys: KeysListQueryState
  logs: LogsListQueryState
  imageTasks: ImageTasksListQueryState
  gallery: GalleryListQueryState
}

export type RawQueryRecord = Record<string, string | null | undefined | ReadonlyArray<string | null | undefined>>

export interface ParseListQueryOptions {
  /** 用户本地偏好每页数量；仅在裸列表无显式筛选/分页参数时采纳 */
  preferredPageSize?: number | null
}

export interface ParseListQueryResult<P extends ListQueryPolicyName> {
  state: ListQueryStateMap[P]
  /** 原始 query 是否显式携带了合法的 page_size（含日志旧书签合法 limit） */
  hasExplicitPageSize: boolean
  /** 原始 query 是否出现过任一受管列表字段（哪怕非法或为默认值），用于屏蔽个人偏好覆盖深链 */
  hasAnyListParam: boolean
  /** 原始 query 是否出现过未知或非规范字段，需要规范化回写 */
  hadNormalizedOrDropped: boolean
}

export type SerializePageSizeMode = 'always' | 'preserve-explicit'

const POSITIVE_INT_RE = /^[1-9]\d*$/
const CALENDAR_DATE_RE = /^(\d{4})-(\d{2})-(\d{2})$/

const CHANNEL_SET: ReadonlySet<string> = new Set(CANONICAL_CHANNELS)
const ACCOUNTS_STATUS_SET: ReadonlySet<string> = new Set(ACCOUNTS_STATUS_VALUES)
const KEYS_STATUS_SET: ReadonlySet<string> = new Set(KEYS_STATUS_VALUES)
const LOGS_TYPE_SET: ReadonlySet<string> = new Set(LOGS_TYPE_VALUES)
const LOGS_STATUS_SET: ReadonlySet<string> = new Set(LOGS_STATUS_VALUES)
const IMAGE_TASK_STATUS_SET: ReadonlySet<string> = new Set(IMAGE_TASK_STATUS_VALUES)

const KNOWN_QUERY_KEYS: Readonly<Record<ListQueryPolicyName, ReadonlySet<string>>> = {
  accounts: new Set(['channel', 'status', 'page', 'page_size']),
  keys: new Set(['status', 'page', 'page_size']),
  logs: new Set(['type', 'channel', 'status', 'start_date', 'end_date', 'page', 'page_size', 'limit', 'startDate', 'endDate']),
  imageTasks: new Set(['channel', 'status', 'start_date', 'end_date', 'page', 'page_size']),
  gallery: new Set(['channel', 'start_date', 'end_date', 'page', 'page_size']),
}

/**
 * 将 URLSearchParams 转换为保留重复键（数组）信息的 RawQueryRecord。
 */
export function searchParamsToRawQuery(params: URLSearchParams): RawQueryRecord {
  const out: Record<string, string | string[]> = {}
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

/**
 * 提取单个原始值：重复参数（数组）、null、undefined 或空字符串均返回 `{ present, valid, value }`。
 */
function readSingleParam(
  raw: RawQueryRecord,
  key: string,
): { present: boolean; duplicate: boolean; value: string } {
  if (!Object.prototype.hasOwnProperty.call(raw, key)) {
    return { present: false, duplicate: false, value: '' }
  }
  const entry = raw[key]
  if (Array.isArray(entry)) {
    return { present: true, duplicate: true, value: '' }
  }
  if (entry === null || entry === undefined) {
    return { present: true, duplicate: false, value: '' }
  }
  return { present: true, duplicate: false, value: String(entry) }
}

/**
 * 校验真实公历 YYYY-MM-DD，拒绝 2026-02-30 等无效日期。
 */
export function isValidCalendarDate(value: string): boolean {
  const match = CALENDAR_DATE_RE.exec(value)
  if (!match) return false
  const year = Number(match[1])
  const month = Number(match[2])
  const day = Number(match[3])
  if (!Number.isInteger(year) || month < 1 || month > 12 || day < 1 || day > 31) {
    return false
  }
  const date = new Date(Date.UTC(year, month - 1, day))
  return (
    date.getUTCFullYear() === year
    && date.getUTCMonth() === month - 1
    && date.getUTCDate() === day
  )
}

function parseChannelParam(raw: RawQueryRecord): { value: ChannelFilterValue; dirty: boolean } {
  const entry = readSingleParam(raw, 'channel')
  if (!entry.present) return { value: 'all', dirty: false }
  if (entry.duplicate || !entry.value) return { value: 'all', dirty: true }
  const lower = entry.value.toLowerCase()
  if (lower === 'all') return { value: 'all', dirty: true }
  if (CHANNEL_SET.has(lower)) {
    return { value: lower as CanonicalChannelId, dirty: entry.value !== lower }
  }
  return { value: 'all', dirty: true }
}

function parseEnumOrAll<T extends string>(
  raw: RawQueryRecord,
  key: string,
  allowed: ReadonlySet<string>,
): { value: 'all' | T; dirty: boolean } {
  const entry = readSingleParam(raw, key)
  if (!entry.present) return { value: 'all', dirty: false }
  if (entry.duplicate || !entry.value) return { value: 'all', dirty: true }
  const lower = entry.value.toLowerCase()
  if (lower === 'all') return { value: 'all', dirty: true }
  if (allowed.has(lower)) {
    return { value: lower as T, dirty: entry.value !== lower }
  }
  return { value: 'all', dirty: true }
}

function parseLogsTypeParam(raw: RawQueryRecord): { value: LogsTypeFilter; dirty: boolean } {
  const entry = readSingleParam(raw, 'type')
  if (!entry.present) return { value: 'call', dirty: false }
  if (entry.duplicate || !entry.value) return { value: 'call', dirty: true }
  const lower = entry.value.toLowerCase()
  if (LOGS_TYPE_SET.has(lower)) {
    // 默认 call 在规范 URL 中省略，故显式 ?type=call 标记为可规范化
    return { value: lower as LogsTypeFilter, dirty: lower === 'call' || entry.value !== lower }
  }
  return { value: 'call', dirty: true }
}

function parseDatePair(
  raw: RawQueryRecord,
  allowLegacyCamel: boolean,
): { startDate: string; endDate: string; dirty: boolean } {
  let dirty = false

  const startCanonical = readSingleParam(raw, 'start_date')
  const startLegacy = allowLegacyCamel ? readSingleParam(raw, 'startDate') : { present: false, duplicate: false, value: '' }
  const endCanonical = readSingleParam(raw, 'end_date')
  const endLegacy = allowLegacyCamel ? readSingleParam(raw, 'endDate') : { present: false, duplicate: false, value: '' }

  let startDate = ''
  if (startCanonical.present) {
    if (!startCanonical.duplicate && isValidCalendarDate(startCanonical.value)) {
      startDate = startCanonical.value
    } else {
      dirty = true
    }
    if (startLegacy.present) dirty = true
  } else if (startLegacy.present) {
    dirty = true
    if (!startLegacy.duplicate && isValidCalendarDate(startLegacy.value)) {
      startDate = startLegacy.value
    }
  }

  let endDate = ''
  if (endCanonical.present) {
    if (!endCanonical.duplicate && isValidCalendarDate(endCanonical.value)) {
      endDate = endCanonical.value
    } else {
      dirty = true
    }
    if (endLegacy.present) dirty = true
  } else if (endLegacy.present) {
    dirty = true
    if (!endLegacy.duplicate && isValidCalendarDate(endLegacy.value)) {
      endDate = endLegacy.value
    }
  }

  // 起止日期颠倒时移除整个区间
  if (startDate && endDate && startDate > endDate) {
    return { startDate: '', endDate: '', dirty: true }
  }

  return { startDate, endDate, dirty }
}

function parseAllowedPageSize(
  policy: ListQueryPolicyName,
  rawValue: string,
): number | null {
  if (!POSITIVE_INT_RE.test(rawValue)) return null
  const num = Number(rawValue)
  if (!Number.isSafeInteger(num)) return null
  const allowed: readonly number[] = LIST_PAGE_SIZE_OPTIONS[policy]
  return allowed.includes(num) ? num : null
}

/**
 * 校验页码是否满足十进制正整数与 int32 offset+pageSize 上限。
 */
export function isSafePageForSize(page: number, pageSize: number): boolean {
  if (!Number.isSafeInteger(page) || page < 1) return false
  if (!Number.isSafeInteger(pageSize) || pageSize < 1) return false
  const offset = (page - 1) * pageSize
  if (!Number.isSafeInteger(offset) || offset < 0) return false
  return offset + pageSize <= MAX_INT32
}

function parsePageParam(raw: RawQueryRecord, pageSize: number): { value: number; dirty: boolean } {
  const entry = readSingleParam(raw, 'page')
  if (!entry.present) return { value: 1, dirty: false }
  if (entry.duplicate || !POSITIVE_INT_RE.test(entry.value)) {
    return { value: 1, dirty: true }
  }
  const num = Number(entry.value)
  if (!isSafePageForSize(num, pageSize)) {
    return { value: 1, dirty: true }
  }
  return { value: num, dirty: num === 1 }
}

/**
 * 按指定列表页面策略解析原始 query，返回规范状态与元信息。
 */
export function parseListQuery<P extends ListQueryPolicyName>(
  policy: P,
  raw: RawQueryRecord,
  options?: ParseListQueryOptions,
): ParseListQueryResult<P> {
  const allowedKeys = KNOWN_QUERY_KEYS[policy]
  const rawKeys = Object.keys(raw)
  let hadNormalizedOrDropped = rawKeys.some((key) => !allowedKeys.has(key))
  const hasAnyListParam = rawKeys.some((key) => allowedKeys.has(key))

  const defaultSize = LIST_DEFAULT_PAGE_SIZE[policy]
  const allowedSizes: readonly number[] = LIST_PAGE_SIZE_OPTIONS[policy]

  // 1. 先解析 page_size（logs 支持无 page_size 时的旧 limit 档位迁移）
  const pageSizeEntry = readSingleParam(raw, 'page_size')
  const legacyLimitEntry = policy === 'logs'
    ? readSingleParam(raw, 'limit')
    : { present: false, duplicate: false, value: '' }

  let pageSize = defaultSize
  let hasExplicitPageSize = false

  if (pageSizeEntry.present) {
    const parsed = !pageSizeEntry.duplicate ? parseAllowedPageSize(policy, pageSizeEntry.value) : null
    if (parsed !== null) {
      pageSize = parsed
      hasExplicitPageSize = true
    } else {
      hadNormalizedOrDropped = true
    }
    if (legacyLimitEntry.present) hadNormalizedOrDropped = true
  } else if (legacyLimitEntry.present) {
    hadNormalizedOrDropped = true
    const parsed = !legacyLimitEntry.duplicate ? parseAllowedPageSize(policy, legacyLimitEntry.value) : null
    if (parsed !== null) {
      pageSize = parsed
      hasExplicitPageSize = true
    }
  } else if (!hasAnyListParam) {
    // 仅新进裸列表（无任何列表筛选/分页参数）时读取合法个人偏好
    const preferred = options?.preferredPageSize
    if (typeof preferred === 'number' && Number.isSafeInteger(preferred) && allowedSizes.includes(preferred)) {
      pageSize = preferred
    }
  }

  // 2. 基于最终 pageSize 校验 page（保证 offset + pageSize <= MAX_INT32）
  const pageResult = parsePageParam(raw, pageSize)
  if (pageResult.dirty) hadNormalizedOrDropped = true

  if (policy === 'accounts') {
    const channel = parseChannelParam(raw)
    const status = parseEnumOrAll<(typeof ACCOUNTS_STATUS_VALUES)[number]>(raw, 'status', ACCOUNTS_STATUS_SET)
    if (channel.dirty || status.dirty) hadNormalizedOrDropped = true
    const state: AccountsListQueryState = {
      channel: channel.value,
      status: status.value,
      page: pageResult.value,
      pageSize,
    }
    return {
      state: state as ListQueryStateMap[P],
      hasExplicitPageSize,
      hasAnyListParam,
      hadNormalizedOrDropped,
    }
  }

  if (policy === 'keys') {
    const status = parseEnumOrAll<(typeof KEYS_STATUS_VALUES)[number]>(raw, 'status', KEYS_STATUS_SET)
    if (status.dirty) hadNormalizedOrDropped = true
    const state: KeysListQueryState = {
      status: status.value,
      page: pageResult.value,
      pageSize,
    }
    return {
      state: state as ListQueryStateMap[P],
      hasExplicitPageSize,
      hasAnyListParam,
      hadNormalizedOrDropped,
    }
  }

  if (policy === 'logs') {
    const type = parseLogsTypeParam(raw)
    const channel = parseChannelParam(raw)
    const status = parseEnumOrAll<(typeof LOGS_STATUS_VALUES)[number]>(raw, 'status', LOGS_STATUS_SET)
    const dates = parseDatePair(raw, true)
    if (type.dirty || channel.dirty || status.dirty || dates.dirty) hadNormalizedOrDropped = true
    const state: LogsListQueryState = {
      type: type.value,
      channel: channel.value,
      status: status.value,
      startDate: dates.startDate,
      endDate: dates.endDate,
      page: pageResult.value,
      pageSize,
    }
    return {
      state: state as ListQueryStateMap[P],
      hasExplicitPageSize,
      hasAnyListParam,
      hadNormalizedOrDropped,
    }
  }

  if (policy === 'imageTasks') {
    const channel = parseChannelParam(raw)
    const status = parseEnumOrAll<(typeof IMAGE_TASK_STATUS_VALUES)[number]>(raw, 'status', IMAGE_TASK_STATUS_SET)
    const dates = parseDatePair(raw, false)
    if (channel.dirty || status.dirty || dates.dirty) hadNormalizedOrDropped = true
    const state: ImageTasksListQueryState = {
      channel: channel.value,
      status: status.value,
      startDate: dates.startDate,
      endDate: dates.endDate,
      page: pageResult.value,
      pageSize,
    }
    return {
      state: state as ListQueryStateMap[P],
      hasExplicitPageSize,
      hasAnyListParam,
      hadNormalizedOrDropped,
    }
  }

  // gallery
  const channel = parseChannelParam(raw)
  const dates = parseDatePair(raw, false)
  if (channel.dirty || dates.dirty) hadNormalizedOrDropped = true
  const state: GalleryListQueryState = {
    channel: channel.value,
    startDate: dates.startDate,
    endDate: dates.endDate,
    page: pageResult.value,
    pageSize,
  }
  return {
    state: state as ListQueryStateMap[P],
    hasExplicitPageSize,
    hasAnyListParam,
    hadNormalizedOrDropped,
  }
}

/**
 * 将规范状态序列化为按键顺序稳定的纯字符串 query 字典。
 *
 * - `mode === 'always'`：始终输出 `page_size`（四页首次解析与运行期统一使用，保证后退恢复精确页大小）。
 * - `mode === 'preserve-explicit'`：仅在 `includeExplicitPageSize` 为 true 时输出 `page_size`（用于安全回跳、启动预清洗与深链接构造）。
 */
export function serializeListQuery<P extends ListQueryPolicyName>(
  policy: P,
  state: ListQueryStateMap[P],
  options?: {
    pageSizeMode?: SerializePageSizeMode
    includeExplicitPageSize?: boolean
  },
): Record<string, string> {
  const mode = options?.pageSizeMode ?? 'always'
  const emitPageSize = mode === 'always' || Boolean(options?.includeExplicitPageSize)
  const out: Record<string, string> = {}

  if (policy === 'accounts') {
    const s = state as AccountsListQueryState
    if (s.channel !== 'all') out.channel = s.channel
    if (s.status !== 'all') out.status = s.status
    if (s.page > 1) out.page = String(s.page)
    if (emitPageSize) out.page_size = String(s.pageSize)
    return out
  }

  if (policy === 'keys') {
    const s = state as KeysListQueryState
    if (s.status !== 'all') out.status = s.status
    if (s.page > 1) out.page = String(s.page)
    if (emitPageSize) out.page_size = String(s.pageSize)
    return out
  }

  if (policy === 'logs') {
    const s = state as LogsListQueryState
    // 关键约定：logs 默认 type=call，type=all 不可省略！
    if (s.type !== 'call') out.type = s.type
    if (s.channel !== 'all') out.channel = s.channel
    if (s.status !== 'all') out.status = s.status
    if (s.startDate) out.start_date = s.startDate
    if (s.endDate) out.end_date = s.endDate
    if (s.page > 1) out.page = String(s.page)
    if (emitPageSize) out.page_size = String(s.pageSize)
    return out
  }

  if (policy === 'imageTasks') {
    const s = state as ImageTasksListQueryState
    if (s.channel !== 'all') out.channel = s.channel
    if (s.status !== 'all') out.status = s.status
    if (s.startDate) out.start_date = s.startDate
    if (s.endDate) out.end_date = s.endDate
    if (s.page > 1) out.page = String(s.page)
    if (emitPageSize) out.page_size = String(s.pageSize)
    return out
  }

  const s = state as GalleryListQueryState
  if (s.channel !== 'all') out.channel = s.channel
  if (s.startDate) out.start_date = s.startDate
  if (s.endDate) out.end_date = s.endDate
  if (s.page > 1) out.page = String(s.page)
  if (emitPageSize) out.page_size = String(s.pageSize)
  return out
}

/**
 * 将规范 query 字典序列化为查询串（不含 `?`；空字典返回 `''`）。
 */
export function stringifyCanonicalQuery(query: Record<string, string>): string {
  const entries = Object.entries(query)
  if (entries.length === 0) return ''
  const params = new URLSearchParams()
  for (const [key, value] of entries) {
    params.set(key, value)
  }
  return params.toString()
}

/**
 * 判断原始路由 query 与目标规范 query 是否完全一致（含键集合与单一字符串值）。
 */
export function isRawQueryIdentical(
  raw: RawQueryRecord,
  canonical: Record<string, string>,
): boolean {
  const rawKeys = Object.keys(raw)
  const canonicalKeys = Object.keys(canonical)
  if (rawKeys.length !== canonicalKeys.length) return false
  for (const key of canonicalKeys) {
    const entry = raw[key]
    if (Array.isArray(entry) || typeof entry !== 'string') return false
    if (entry !== canonical[key]) return false
  }
  return true
}

/**
 * 生成规范状态指纹（用于判重，避免规范化 replace 后重复发请求）。
 */
export function listStateKey<P extends ListQueryPolicyName>(
  policy: P,
  state: ListQueryStateMap[P],
): string {
  return stringifyCanonicalQuery(serializeListQuery(policy, state, { pageSizeMode: 'always' }))
}

/**
 * 获取指定策略的默认状态（可指定页大小）。
 */
export function createDefaultListState<P extends ListQueryPolicyName>(
  policy: P,
  pageSize?: number,
): ListQueryStateMap[P] {
  const allowed: readonly number[] = LIST_PAGE_SIZE_OPTIONS[policy]
  const resolvedSize = typeof pageSize === 'number' && allowed.includes(pageSize)
    ? pageSize
    : LIST_DEFAULT_PAGE_SIZE[policy]

  if (policy === 'accounts') {
    return { channel: 'all', status: 'all', page: 1, pageSize: resolvedSize } as ListQueryStateMap[P]
  }
  if (policy === 'keys') {
    return { status: 'all', page: 1, pageSize: resolvedSize } as ListQueryStateMap[P]
  }
  if (policy === 'logs') {
    return {
      type: 'call',
      channel: 'all',
      status: 'all',
      startDate: '',
      endDate: '',
      page: 1,
      pageSize: resolvedSize,
    } as ListQueryStateMap[P]
  }
  if (policy === 'imageTasks') {
    return {
      channel: 'all',
      status: 'all',
      startDate: '',
      endDate: '',
      page: 1,
      pageSize: resolvedSize,
    } as ListQueryStateMap[P]
  }
  return {
    channel: 'all',
    startDate: '',
    endDate: '',
    page: 1,
    pageSize: resolvedSize,
  } as ListQueryStateMap[P]
}
