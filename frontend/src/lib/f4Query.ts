import { SAFE_OPS_TASK_ID_RE } from './opsHandoff'
import {
  ALLOWED_GALLERY_PAGE_SIZES,
  ALLOWED_IMAGE_TASKS_PAGE_SIZES,
  ALLOWED_SYSTEM_LOGS_PAGE_SIZES,
  DEFAULT_GALLERY_PAGE_SIZE,
  DEFAULT_IMAGE_TASKS_PAGE_SIZE,
  DEFAULT_SYSTEM_LOGS_PAGE_SIZE,
  type GalleryPageSize,
  type ImageTasksPageSize,
  type SystemLogsPageSize,
} from './preferences'

/**
 * F4 三大列表（`/logs`、`/logs/tasks`、`/gallery`）URL 查询白名单编解码、
 * 精确任务号草稿校验与单图标签输入解析纯函数模块。
 *
 * 核心不变量（`design.md §2 / §3 / §4`）：
 * 1. `logs` 仅放行 `type/channel/status/start_date/end_date/page/page_size`（兼容旧 `limit/startDate/endDate`）；
 * 2. `imageTasks` 仅放行 `channel/status/start_date/end_date/page/page_size`，绝不把 `task_id` 序列化进 URL；
 * 3. `gallery` 仅放行 `channel/start_date/end_date/page/page_size`，绝不放行 `status/search/tag`；
 * 4. 严格校验真实公历日期（拒 `2026-02-30`）、逆序日期清空整段区间、重复键冲突丢弃、int32 offset 上限；
 * 5. `preferredPageSize` 仅在原始 query 没有任何受管列表参数时生效，防止分享链接与前进后退误用或覆写偏好。
 */

export const F4_MAX_INT32 = 2147483647

export const F4_CANONICAL_CHANNELS = ['chatgpt', 'vivify', 'igly'] as const
export type F4CanonicalChannelId = (typeof F4_CANONICAL_CHANNELS)[number]
export type F4ChannelFilter = 'all' | F4CanonicalChannelId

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
export type ImageTaskStatusFilter =
  | 'all'
  | (typeof IMAGE_TASK_STATUS_VALUES)[number]

export interface LogsQueryState {
  readonly type: LogsTypeFilter
  readonly channel: F4ChannelFilter
  readonly status: LogsStatusFilter
  readonly startDate: string
  readonly endDate: string
  readonly page: number
  readonly pageSize: SystemLogsPageSize
}

export interface ImageTasksQueryState {
  readonly channel: F4ChannelFilter
  readonly status: ImageTaskStatusFilter
  readonly startDate: string
  readonly endDate: string
  readonly page: number
  readonly pageSize: ImageTasksPageSize
}

export interface GalleryQueryState {
  readonly channel: F4ChannelFilter
  readonly startDate: string
  readonly endDate: string
  readonly page: number
  readonly pageSize: GalleryPageSize
}

export type F4RawSearchInput =
  | string
  | URLSearchParams
  | Readonly<Record<string, unknown>>

export interface ParseF4SearchOptions<TSize extends number> {
  /** 用户本地偏好每页数量；仅在原始 query 无任何受管列表参数时采纳 */
  readonly preferredPageSize?: TSize | number | null
}

export interface ParseF4SearchResult<TState> {
  readonly state: TState
  /** 原始 query 是否显式携带了合法 `page_size`（含日志旧 `limit`） */
  readonly hasExplicitPageSize: boolean
  /** 原始 query 是否出现过任一受管列表字段（哪怕非法或为默认值），用于屏蔽个人偏好覆盖深链 */
  readonly hasAnyListParam: boolean
  /** 原始 query 是否出现过未知、重复、非法、旧别名或可规范省略字段 */
  readonly hadNormalizedOrDropped: boolean
}

export type F4SerializePageSizeMode = 'always' | 'preserve-explicit'

export interface SerializeF4SearchOptions {
  readonly pageSizeMode?: F4SerializePageSizeMode
  readonly includeExplicitPageSize?: boolean
}

export type TaskIdDraftValidationResult =
  | {
      readonly valid: true
      readonly taskId: string
      readonly isClear: boolean
    }
  | {
      readonly valid: false
      readonly taskId: ''
      readonly isClear: false
      readonly error: string
    }

const POSITIVE_INT_RE = /^[1-9]\d*$/
const CALENDAR_DATE_RE = /^(\d{4})-(\d{2})-(\d{2})$/

const CHANNEL_SET: ReadonlySet<string> = new Set(F4_CANONICAL_CHANNELS)
const LOGS_TYPE_SET: ReadonlySet<string> = new Set(LOGS_TYPE_VALUES)
const LOGS_STATUS_SET: ReadonlySet<string> = new Set(LOGS_STATUS_VALUES)
const IMAGE_TASK_STATUS_SET: ReadonlySet<string> = new Set(
  IMAGE_TASK_STATUS_VALUES,
)

const LOGS_MANAGED_KEYS: ReadonlySet<string> = new Set([
  'type',
  'channel',
  'status',
  'start_date',
  'end_date',
  'page',
  'page_size',
  'limit',
  'startDate',
  'endDate',
])

const IMAGE_TASKS_MANAGED_KEYS: ReadonlySet<string> = new Set([
  'channel',
  'status',
  'start_date',
  'end_date',
  'page',
  'page_size',
])

const GALLERY_MANAGED_KEYS: ReadonlySet<string> = new Set([
  'channel',
  'start_date',
  'end_date',
  'page',
  'page_size',
])

type NormalizedRawRecord = Record<string, unknown>

function normalizeRawSearchInput(raw: F4RawSearchInput): NormalizedRawRecord {
  if (typeof raw === 'string') {
    const trimmed = raw.startsWith('?') ? raw.slice(1) : raw
    return searchParamsToRawRecord(new URLSearchParams(trimmed))
  }
  if (raw instanceof URLSearchParams) {
    return searchParamsToRawRecord(raw)
  }
  const out: NormalizedRawRecord = {}
  for (const [key, value] of Object.entries(raw)) {
    if (value !== undefined) {
      out[key] = value
    }
  }
  return out
}

function searchParamsToRawRecord(
  params: URLSearchParams,
): Record<string, string | string[]> {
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

function readSingleParam(
  raw: NormalizedRawRecord,
  key: string,
): { present: boolean; duplicate: boolean; invalidType: boolean; value: string } {
  if (!Object.prototype.hasOwnProperty.call(raw, key)) {
    return { present: false, duplicate: false, invalidType: false, value: '' }
  }
  const entry = raw[key]
  if (entry === undefined) {
    return { present: false, duplicate: false, invalidType: false, value: '' }
  }
  if (Array.isArray(entry)) {
    return { present: true, duplicate: true, invalidType: false, value: '' }
  }
  if (entry === null) {
    return { present: true, duplicate: false, invalidType: true, value: '' }
  }
  if (typeof entry === 'string') {
    return { present: true, duplicate: false, invalidType: false, value: entry }
  }
  if (typeof entry === 'number') {
    if (!Number.isFinite(entry)) {
      return { present: true, duplicate: false, invalidType: true, value: '' }
    }
    return {
      present: true,
      duplicate: false,
      invalidType: false,
      value: String(entry),
    }
  }
  return { present: true, duplicate: false, invalidType: true, value: '' }
}

/**
 * 校验真实公历 `YYYY-MM-DD`，拒绝 `2026-02-30`、平年 `2025-02-29` 等无效日期。
 */
export function isValidCalendarDate(value: string): boolean {
  if (typeof value !== 'string') return false
  const match = CALENDAR_DATE_RE.exec(value)
  if (!match) return false
  const year = Number(match[1])
  const month = Number(match[2])
  const day = Number(match[3])
  if (
    !Number.isInteger(year) ||
    month < 1 ||
    month > 12 ||
    day < 1 ||
    day > 31
  ) {
    return false
  }
  const date = new Date(Date.UTC(year, month - 1, day))
  return (
    date.getUTCFullYear() === year &&
    date.getUTCMonth() === month - 1 &&
    date.getUTCDate() === day
  )
}

/**
 * 校验页码是否满足十进制正整数与 int32 `(page - 1) * pageSize + pageSize <= 2147483647` 上限。
 */
export function isSafeF4PageForSize(page: number, pageSize: number): boolean {
  if (!Number.isSafeInteger(page) || page < 1) return false
  if (!Number.isSafeInteger(pageSize) || pageSize < 1) return false
  const offset = (page - 1) * pageSize
  if (!Number.isSafeInteger(offset) || offset < 0) return false
  return offset + pageSize <= F4_MAX_INT32
}

function parseChannelParam(raw: NormalizedRawRecord): {
  value: F4ChannelFilter
  dirty: boolean
} {
  const entry = readSingleParam(raw, 'channel')
  if (!entry.present) return { value: 'all', dirty: false }
  if (entry.duplicate || entry.invalidType || !entry.value) {
    return { value: 'all', dirty: true }
  }
  const lower = entry.value.toLowerCase()
  if (lower === 'all') return { value: 'all', dirty: true }
  if (CHANNEL_SET.has(lower)) {
    return {
      value: lower as F4CanonicalChannelId,
      dirty: entry.value !== lower,
    }
  }
  return { value: 'all', dirty: true }
}

function parseEnumOrAll<T extends string>(
  raw: NormalizedRawRecord,
  key: string,
  allowed: ReadonlySet<string>,
): { value: 'all' | T; dirty: boolean } {
  const entry = readSingleParam(raw, key)
  if (!entry.present) return { value: 'all', dirty: false }
  if (entry.duplicate || entry.invalidType || !entry.value) {
    return { value: 'all', dirty: true }
  }
  const lower = entry.value.toLowerCase()
  if (lower === 'all') return { value: 'all', dirty: true }
  if (allowed.has(lower)) {
    return { value: lower as T, dirty: entry.value !== lower }
  }
  return { value: 'all', dirty: true }
}

function parseLogsTypeParam(raw: NormalizedRawRecord): {
  value: LogsTypeFilter
  dirty: boolean
} {
  const entry = readSingleParam(raw, 'type')
  if (!entry.present) return { value: 'call', dirty: false }
  if (entry.duplicate || entry.invalidType || !entry.value) {
    return { value: 'call', dirty: true }
  }
  const lower = entry.value.toLowerCase()
  if (LOGS_TYPE_SET.has(lower)) {
    // 默认 call 在规范 URL 中省略，显式 ?type=call 标记为可规范化；type=all 不省略
    return {
      value: lower as LogsTypeFilter,
      dirty: lower === 'call' || entry.value !== lower,
    }
  }
  return { value: 'call', dirty: true }
}

function parseDatePair(
  raw: NormalizedRawRecord,
  allowLegacyCamel: boolean,
): { startDate: string; endDate: string; dirty: boolean } {
  let dirty = false

  const startCanonical = readSingleParam(raw, 'start_date')
  const startLegacy = allowLegacyCamel
    ? readSingleParam(raw, 'startDate')
    : { present: false, duplicate: false, invalidType: false, value: '' }
  const endCanonical = readSingleParam(raw, 'end_date')
  const endLegacy = allowLegacyCamel
    ? readSingleParam(raw, 'endDate')
    : { present: false, duplicate: false, invalidType: false, value: '' }

  let startDate = ''
  if (startCanonical.present) {
    if (
      !startCanonical.duplicate &&
      !startCanonical.invalidType &&
      isValidCalendarDate(startCanonical.value)
    ) {
      startDate = startCanonical.value
    } else {
      dirty = true
    }
    if (startLegacy.present) dirty = true
  } else if (startLegacy.present) {
    dirty = true
    if (
      !startLegacy.duplicate &&
      !startLegacy.invalidType &&
      isValidCalendarDate(startLegacy.value)
    ) {
      startDate = startLegacy.value
    }
  }

  let endDate = ''
  if (endCanonical.present) {
    if (
      !endCanonical.duplicate &&
      !endCanonical.invalidType &&
      isValidCalendarDate(endCanonical.value)
    ) {
      endDate = endCanonical.value
    } else {
      dirty = true
    }
    if (endLegacy.present) dirty = true
  } else if (endLegacy.present) {
    dirty = true
    if (
      !endLegacy.duplicate &&
      !endLegacy.invalidType &&
      isValidCalendarDate(endLegacy.value)
    ) {
      endDate = endLegacy.value
    }
  }

  // 起止日期逆序时清空整个日期区间
  if (startDate && endDate && startDate > endDate) {
    return { startDate: '', endDate: '', dirty: true }
  }

  return { startDate, endDate, dirty }
}

function parseAllowedSize<TSize extends number>(
  rawValue: string,
  allowed: readonly TSize[],
): TSize | null {
  if (!POSITIVE_INT_RE.test(rawValue)) return null
  const num = Number(rawValue)
  if (!Number.isSafeInteger(num)) return null
  return allowed.includes(num as TSize) ? (num as TSize) : null
}

function parsePageParam(
  raw: NormalizedRawRecord,
  pageSize: number,
): { value: number; dirty: boolean } {
  const entry = readSingleParam(raw, 'page')
  if (!entry.present) return { value: 1, dirty: false }
  if (
    entry.duplicate ||
    entry.invalidType ||
    !POSITIVE_INT_RE.test(entry.value)
  ) {
    return { value: 1, dirty: true }
  }
  const num = Number(entry.value)
  if (!isSafeF4PageForSize(num, pageSize)) {
    return { value: 1, dirty: true }
  }
  return { value: num, dirty: num === 1 }
}

function resolvePageSizeForPolicy<TSize extends number>(params: {
  raw: NormalizedRawRecord
  allowed: readonly TSize[]
  defaultSize: TSize
  allowLegacyLimit: boolean
  hasAnyListParam: boolean
  preferredPageSize?: number | null
}): {
  pageSize: TSize
  hasExplicitPageSize: boolean
  dirty: boolean
} {
  const pageSizeEntry = readSingleParam(params.raw, 'page_size')
  const legacyLimitEntry = params.allowLegacyLimit
    ? readSingleParam(params.raw, 'limit')
    : { present: false, duplicate: false, invalidType: false, value: '' }

  let pageSize = params.defaultSize
  let hasExplicitPageSize = false
  let dirty = false

  if (pageSizeEntry.present) {
    const parsed =
      !pageSizeEntry.duplicate && !pageSizeEntry.invalidType
        ? parseAllowedSize(pageSizeEntry.value, params.allowed)
        : null
    if (parsed !== null) {
      pageSize = parsed
      hasExplicitPageSize = true
    } else {
      dirty = true
    }
    if (legacyLimitEntry.present) dirty = true
  } else if (legacyLimitEntry.present) {
    dirty = true
    const parsed =
      !legacyLimitEntry.duplicate && !legacyLimitEntry.invalidType
        ? parseAllowedSize(legacyLimitEntry.value, params.allowed)
        : null
    if (parsed !== null) {
      pageSize = parsed
      hasExplicitPageSize = true
    }
  } else if (!params.hasAnyListParam) {
    const preferred = params.preferredPageSize
    if (
      typeof preferred === 'number' &&
      Number.isSafeInteger(preferred) &&
      params.allowed.includes(preferred as TSize)
    ) {
      pageSize = preferred as TSize
    }
  }

  return { pageSize, hasExplicitPageSize, dirty }
}

/**
 * 解析 `/logs`（系统日志）URL 查询参数，支持旧 `limit`/`startDate`/`endDate` 兼容。
 */
export function parseLogsSearch(
  rawInput: F4RawSearchInput,
  options?: ParseF4SearchOptions<SystemLogsPageSize>,
): ParseF4SearchResult<LogsQueryState> {
  const raw = normalizeRawSearchInput(rawInput)
  const rawKeys = Object.keys(raw)
  let hadNormalizedOrDropped = rawKeys.some((key) => !LOGS_MANAGED_KEYS.has(key))
  const hasAnyListParam = rawKeys.some((key) => LOGS_MANAGED_KEYS.has(key))

  const sizeRes = resolvePageSizeForPolicy({
    raw,
    allowed: ALLOWED_SYSTEM_LOGS_PAGE_SIZES,
    defaultSize: DEFAULT_SYSTEM_LOGS_PAGE_SIZE,
    allowLegacyLimit: true,
    hasAnyListParam,
    preferredPageSize: options?.preferredPageSize,
  })
  if (sizeRes.dirty) hadNormalizedOrDropped = true

  const pageRes = parsePageParam(raw, sizeRes.pageSize)
  const typeRes = parseLogsTypeParam(raw)
  const channelRes = parseChannelParam(raw)
  const statusRes = parseEnumOrAll<(typeof LOGS_STATUS_VALUES)[number]>(
    raw,
    'status',
    LOGS_STATUS_SET,
  )
  const datesRes = parseDatePair(raw, true)

  if (
    pageRes.dirty ||
    typeRes.dirty ||
    channelRes.dirty ||
    statusRes.dirty ||
    datesRes.dirty
  ) {
    hadNormalizedOrDropped = true
  }

  return {
    state: {
      type: typeRes.value,
      channel: channelRes.value,
      status: statusRes.value,
      startDate: datesRes.startDate,
      endDate: datesRes.endDate,
      page: pageRes.value,
      pageSize: sizeRes.pageSize,
    },
    hasExplicitPageSize: sizeRes.hasExplicitPageSize,
    hasAnyListParam,
    hadNormalizedOrDropped,
  }
}

/**
 * 序列化 `/logs` 规范 URL 查询字典（默认 `type=call` 省略，`type=all` 必须保留）。
 */
export function serializeLogsSearch(
  state: LogsQueryState,
  options?: SerializeF4SearchOptions,
): Record<string, string> {
  const mode = options?.pageSizeMode ?? 'always'
  const emitPageSize =
    mode === 'always' || Boolean(options?.includeExplicitPageSize)
  const out: Record<string, string> = {}

  if (state.type !== 'call') out.type = state.type
  if (state.channel !== 'all') out.channel = state.channel
  if (state.status !== 'all') out.status = state.status
  if (state.startDate && isValidCalendarDate(state.startDate)) {
    if (
      !state.endDate ||
      !isValidCalendarDate(state.endDate) ||
      state.startDate <= state.endDate
    ) {
      out.start_date = state.startDate
    }
  }
  if (state.endDate && isValidCalendarDate(state.endDate)) {
    if (
      !state.startDate ||
      !isValidCalendarDate(state.startDate) ||
      state.startDate <= state.endDate
    ) {
      out.end_date = state.endDate
    }
  }
  if (state.page > 1 && isSafeF4PageForSize(state.page, state.pageSize)) {
    out.page = String(state.page)
  }
  if (emitPageSize) out.page_size = String(state.pageSize)
  return out
}

/**
 * 解析 `/logs/tasks`（图片任务）URL 查询参数，严格剥离 `task_id` / `resolution_token` 等敏感字段。
 */
export function parseImageTasksSearch(
  rawInput: F4RawSearchInput,
  options?: ParseF4SearchOptions<ImageTasksPageSize>,
): ParseF4SearchResult<ImageTasksQueryState> {
  const raw = normalizeRawSearchInput(rawInput)
  const rawKeys = Object.keys(raw)
  let hadNormalizedOrDropped = rawKeys.some(
    (key) => !IMAGE_TASKS_MANAGED_KEYS.has(key),
  )
  const hasAnyListParam = rawKeys.some((key) =>
    IMAGE_TASKS_MANAGED_KEYS.has(key),
  )

  const sizeRes = resolvePageSizeForPolicy({
    raw,
    allowed: ALLOWED_IMAGE_TASKS_PAGE_SIZES,
    defaultSize: DEFAULT_IMAGE_TASKS_PAGE_SIZE,
    allowLegacyLimit: false,
    hasAnyListParam,
    preferredPageSize: options?.preferredPageSize,
  })
  if (sizeRes.dirty) hadNormalizedOrDropped = true

  const pageRes = parsePageParam(raw, sizeRes.pageSize)
  const channelRes = parseChannelParam(raw)
  const statusRes = parseEnumOrAll<(typeof IMAGE_TASK_STATUS_VALUES)[number]>(
    raw,
    'status',
    IMAGE_TASK_STATUS_SET,
  )
  const datesRes = parseDatePair(raw, false)

  if (pageRes.dirty || channelRes.dirty || statusRes.dirty || datesRes.dirty) {
    hadNormalizedOrDropped = true
  }

  return {
    state: {
      channel: channelRes.value,
      status: statusRes.value,
      startDate: datesRes.startDate,
      endDate: datesRes.endDate,
      page: pageRes.value,
      pageSize: sizeRes.pageSize,
    },
    hasExplicitPageSize: sizeRes.hasExplicitPageSize,
    hasAnyListParam,
    hadNormalizedOrDropped,
  }
}

/**
 * 序列化 `/logs/tasks` 规范 URL 查询字典（绝不输出 `task_id`）。
 */
export function serializeImageTasksSearch(
  state: ImageTasksQueryState,
  options?: SerializeF4SearchOptions,
): Record<string, string> {
  const mode = options?.pageSizeMode ?? 'always'
  const emitPageSize =
    mode === 'always' || Boolean(options?.includeExplicitPageSize)
  const out: Record<string, string> = {}

  if (state.channel !== 'all') out.channel = state.channel
  if (state.status !== 'all') out.status = state.status
  if (state.startDate && isValidCalendarDate(state.startDate)) {
    if (
      !state.endDate ||
      !isValidCalendarDate(state.endDate) ||
      state.startDate <= state.endDate
    ) {
      out.start_date = state.startDate
    }
  }
  if (state.endDate && isValidCalendarDate(state.endDate)) {
    if (
      !state.startDate ||
      !isValidCalendarDate(state.startDate) ||
      state.startDate <= state.endDate
    ) {
      out.end_date = state.endDate
    }
  }
  if (state.page > 1 && isSafeF4PageForSize(state.page, state.pageSize)) {
    out.page = String(state.page)
  }
  if (emitPageSize) out.page_size = String(state.pageSize)
  return out
}

/**
 * 解析 `/gallery`（图库）URL 查询参数，严格剔除 `status`/`search`/`tag`。
 */
export function parseGallerySearch(
  rawInput: F4RawSearchInput,
  options?: ParseF4SearchOptions<GalleryPageSize>,
): ParseF4SearchResult<GalleryQueryState> {
  const raw = normalizeRawSearchInput(rawInput)
  const rawKeys = Object.keys(raw)
  let hadNormalizedOrDropped = rawKeys.some(
    (key) => !GALLERY_MANAGED_KEYS.has(key),
  )
  const hasAnyListParam = rawKeys.some((key) => GALLERY_MANAGED_KEYS.has(key))

  const sizeRes = resolvePageSizeForPolicy({
    raw,
    allowed: ALLOWED_GALLERY_PAGE_SIZES,
    defaultSize: DEFAULT_GALLERY_PAGE_SIZE,
    allowLegacyLimit: false,
    hasAnyListParam,
    preferredPageSize: options?.preferredPageSize,
  })
  if (sizeRes.dirty) hadNormalizedOrDropped = true

  const pageRes = parsePageParam(raw, sizeRes.pageSize)
  const channelRes = parseChannelParam(raw)
  const datesRes = parseDatePair(raw, false)

  if (pageRes.dirty || channelRes.dirty || datesRes.dirty) {
    hadNormalizedOrDropped = true
  }

  return {
    state: {
      channel: channelRes.value,
      startDate: datesRes.startDate,
      endDate: datesRes.endDate,
      page: pageRes.value,
      pageSize: sizeRes.pageSize,
    },
    hasExplicitPageSize: sizeRes.hasExplicitPageSize,
    hasAnyListParam,
    hadNormalizedOrDropped,
  }
}

/**
 * 序列化 `/gallery` 规范 URL 查询字典（不含 `status`/`search`/`tag`）。
 */
export function serializeGallerySearch(
  state: GalleryQueryState,
  options?: SerializeF4SearchOptions,
): Record<string, string> {
  const mode = options?.pageSizeMode ?? 'always'
  const emitPageSize =
    mode === 'always' || Boolean(options?.includeExplicitPageSize)
  const out: Record<string, string> = {}

  if (state.channel !== 'all') out.channel = state.channel
  if (state.startDate && isValidCalendarDate(state.startDate)) {
    if (
      !state.endDate ||
      !isValidCalendarDate(state.endDate) ||
      state.startDate <= state.endDate
    ) {
      out.start_date = state.startDate
    }
  }
  if (state.endDate && isValidCalendarDate(state.endDate)) {
    if (
      !state.startDate ||
      !isValidCalendarDate(state.startDate) ||
      state.startDate <= state.endDate
    ) {
      out.end_date = state.endDate
    }
  }
  if (state.page > 1 && isSafeF4PageForSize(state.page, state.pageSize)) {
    out.page = String(state.page)
  }
  if (emitPageSize) out.page_size = String(state.pageSize)
  return out
}

/**
 * 解析图库单图标签草稿输入：支持英文逗号 `,`、空白字符、中文逗号 `，`、顿号 `、` 分隔，去重并保持首次出现顺序。
 */
export function parseImageTagsInput(raw: string): string[] {
  if (typeof raw !== 'string') return []
  const trimmed = raw.trim()
  if (!trimmed) return []
  const seen = new Set<string>()
  const out: string[] = []
  for (const token of trimmed.split(/[,\s，、]+/)) {
    const clean = token.trim()
    if (!clean || seen.has(clean)) continue
    seen.add(clean)
    out.push(clean)
  }
  return out
}

/**
 * 校验图片任务/待核验页面中的精确任务号草稿：
 * - 空串或纯空白返回 `{ valid: true, taskId: '', isClear: true }`，表示清除任务号筛选；
 * - 非空时要求大小写精确匹配 `^[A-Za-z0-9_.:-]{1,128}$`，排除 `.` 与任何包含 `..` 的值；
 * - 非法输入明确返回 `{ valid: false, error }`，前端必须拦截发请求，严禁降级为全量查询。
 */
export function validateTaskIdDraft(raw: string): TaskIdDraftValidationResult {
  if (typeof raw !== 'string') {
    return {
      valid: false,
      taskId: '',
      isClear: false,
      error: '任务 ID 必须为字符串',
    }
  }
  const trimmed = raw.trim()
  if (!trimmed) {
    return { valid: true, taskId: '', isClear: true }
  }
  if (trimmed.length > 128) {
    return {
      valid: false,
      taskId: '',
      isClear: false,
      error: '任务 ID 长度不能超过 128 个字符',
    }
  }
  if (trimmed === '.' || trimmed === '..' || trimmed.includes('..')) {
    return {
      valid: false,
      taskId: '',
      isClear: false,
      error: '任务 ID 不能为 "." 或包含 ".."',
    }
  }
  if (!SAFE_OPS_TASK_ID_RE.test(trimmed)) {
    return {
      valid: false,
      taskId: '',
      isClear: false,
      error:
        '任务 ID 仅支持大小写字母、数字及 _ . : -，且不能包含空白或路径分隔符',
    }
  }
  return { valid: true, taskId: trimmed, isClear: false }
}
