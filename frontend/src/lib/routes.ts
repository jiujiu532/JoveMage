import { z } from 'zod'
import {
  IMAGE_TASK_STATUS_VALUES,
  LOGS_STATUS_VALUES,
  LOGS_TYPE_VALUES,
  isSafeF4PageForSize,
  isValidCalendarDate,
  parseGallerySearch,
  parseImageTasksSearch,
  parseLogsSearch,
  serializeGallerySearch,
  serializeImageTasksSearch,
  serializeLogsSearch,
  type F4ChannelFilter,
  type ImageTaskStatusFilter,
  type LogsStatusFilter,
  type LogsTypeFilter,
} from './f4Query'
import {
  TASK_LOGS_ACTOR_FILTER_VALUES,
  TASK_LOGS_STATUS_FILTER_VALUES,
  normalizeTaskLogsModuleValue,
  type TaskLogsActorFilter,
  type TaskLogsModuleFilter,
  type TaskLogsStatusFilter,
} from './adminOperationLabels'
import {
  DEFAULT_CALLS_PAGE_SIZE,
  DEFAULT_GALLERY_PAGE_SIZE,
  DEFAULT_IMAGE_TASKS_PAGE_SIZE,
  DEFAULT_KEYS_PAGE_SIZE,
  DEFAULT_STORAGE_SYNC_JOBS_PAGE_SIZE,
  DEFAULT_SYSTEM_LOGS_PAGE_SIZE,
  DEFAULT_TASK_LOGS_PAGE_SIZE,
  normalizeLegacyCallsPageSize,
  parseAccountsPageSize,
  parseCallsPageSize,
  parseGalleryPageSize,
  parseImageTasksPageSize,
  parseKeysPageSize,
  parseStorageSyncJobsPageSize,
  parseSystemLogsPageSize,
  parseTaskLogsPageSize,
  readAccountsPageSizePreference,
  readCallsPageSizePreference,
  readGalleryPageSizePreference,
  readImageTasksPageSizePreference,
  readKeysPageSizePreference,
  readStorageSyncJobsPageSizePreference,
  readSystemLogsPageSizePreference,
  readTaskLogsPageSizePreference,
  type AccountsPageSize,
  type CallsPageSize,
  type GalleryPageSize,
  type ImageTasksPageSize,
  type KeysPageSize,
  type StorageSyncJobsPageSize,
  type SystemLogsPageSize,
  type TaskLogsPageSize,
} from './preferences'
import {
  ACTIVE_CONSOLE_NAV_REGISTRY,
  resolveRegistryPath,
  type ConsoleAllKnownPath,
  type ConsoleNavRegistry,
  type ConsoleRouteId,
} from './navRegistry'
import {
  isReservedBackendPath,
  joinMountBase,
  mountBasePrefix,
  normalizeMountBase,
  stripMountBase,
} from './runtimePaths'

export {
  IMAGE_TASK_STATUS_VALUES,
  LOGS_STATUS_VALUES,
  LOGS_TYPE_VALUES,
  isValidCalendarDate,
  type F4ChannelFilter,
  type ImageTaskStatusFilter,
  type LogsStatusFilter,
  type LogsTypeFilter,
}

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

/** F4 阶段实际注册的 11 条前端路由（在 F3 基础上纳入 /logs、/logs/tasks、/gallery、/debug，不注册未迁空壳路由）。 */
export const F4_CONSOLE_ROUTES = [
  '/setup',
  '/login',
  '/',
  '/monitor',
  '/accounts',
  '/keys',
  '/proxy',
  '/logs',
  '/logs/tasks',
  '/gallery',
  '/debug',
] as const
export type F4ConsoleRoutePath = (typeof F4_CONSOLE_ROUTES)[number]
export type F4RouteName =
  | 'setup'
  | 'login'
  | 'overview'
  | 'monitor'
  | 'accounts'
  | 'keys'
  | 'proxy'
  | 'logs'
  | 'image-tasks'
  | 'gallery'
  | 'debug'

/** 保留 F1/F2/F3 导出常量与别名，避免既有回归测试断链。 */
export const F3_CONSOLE_ROUTES = [
  '/setup',
  '/login',
  '/',
  '/monitor',
  '/accounts',
  '/keys',
  '/proxy',
] as const
export type F3ConsoleRoutePath = F4ConsoleRoutePath
export type F3RouteName = F4RouteName

export const F2_CONSOLE_ROUTES = [
  '/setup',
  '/login',
  '/',
  '/monitor',
  '/accounts',
] as const
export type F2ConsoleRoutePath = F4ConsoleRoutePath
export type F2RouteName = F4RouteName

export const F1_CONSOLE_ROUTES = ['/setup', '/login', '/', '/accounts'] as const
export type F1ConsoleRoutePath = F4ConsoleRoutePath
export type F1RouteName = F4RouteName

export type MigrationPhase = 'F5'

export interface UnmigratedConsoleRouteMeta {
  readonly phase: MigrationPhase
  readonly title: string
  readonly fallback: '/'
}

/**
 * 尚未迁移的控制台路由与责任阶段映射表：
 * 随着 C08 开放 `/docs`，全部 5 组 13 个一级页面与旧版 22 条路径已全部迁入，当前未迁集合为空（0 条）。
 * 保留该类型导出供历史审计测试校验零残留。
 */
export const UNMIGRATED_CONSOLE_ROUTES = {} as const satisfies Record<
  string,
  UnmigratedConsoleRouteMeta
>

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
export const CALLS_OPERATION_VALUES = [
  'models',
  'generate',
  'edit',
  'image',
] as const
export type CallsUrlOperation = (typeof CALLS_OPERATION_VALUES)[number]

export const CALLS_LINE_VALUES = [
  'web',
  'codex',
  'chatgpt_web',
  'chatgpt_codex',
  'vivify',
  'igly',
] as const
export type CallsUrlLine = (typeof CALLS_LINE_VALUES)[number]

export const CALLS_STATUS_VALUES = [
  'succeeded',
  'partial',
  'pending_verification',
  'rate_limited',
  'failed',
  'cancelled',
  'unknown',
] as const
export type CallsUrlStatus = (typeof CALLS_STATUS_VALUES)[number]

const CALLS_OPERATION_SET: ReadonlySet<string> = new Set(CALLS_OPERATION_VALUES)
const CALLS_LINE_SET: ReadonlySet<string> = new Set(CALLS_LINE_VALUES)
const CALLS_STATUS_SET: ReadonlySet<string> = new Set(CALLS_STATUS_VALUES)
const CALLS_MANAGED_QUERY_KEYS: ReadonlySet<string> = new Set([
  'operation',
  'channel',
  'line',
  'status',
  'http_status',
  'min_duration_ms',
  'start_date',
  'end_date',
  'page',
  'page_size',
  'limit',
  'startDate',
  'endDate',
])
const CALLS_MAX_MIN_DURATION_MS = 86_400_000

const LOGS_TYPE_SET: ReadonlySet<string> = new Set(LOGS_TYPE_VALUES)
const LOGS_STATUS_SET: ReadonlySet<string> = new Set(LOGS_STATUS_VALUES)
const IMAGE_TASK_STATUS_SET: ReadonlySet<string> = new Set(
  IMAGE_TASK_STATUS_VALUES,
)
const TASK_LOGS_STATUS_SET: ReadonlySet<string> = new Set(
  TASK_LOGS_STATUS_FILTER_VALUES,
)
const TASK_LOGS_ACTOR_SET: ReadonlySet<string> = new Set(
  TASK_LOGS_ACTOR_FILTER_VALUES,
)
const TASK_LOGS_MANAGED_QUERY_KEYS: ReadonlySet<string> = new Set([
  'module',
  'status',
  'actor_type',
  'start_date',
  'end_date',
  'page',
  'page_size',
])

export const STORAGE_SYNC_STATUS_VALUES = [
  'pending',
  'running',
  'cleanup_staging',
  'succeeded',
  'failed',
  'paused_node_disabled',
] as const
export type StorageSyncUrlStatus = (typeof STORAGE_SYNC_STATUS_VALUES)[number]

export const STORAGE_SYNC_SOURCE_KIND_VALUES = ['local', 'staging'] as const
export type StorageSyncUrlSourceKind =
  (typeof STORAGE_SYNC_SOURCE_KIND_VALUES)[number]

const STORAGE_SYNC_STATUS_SET: ReadonlySet<string> = new Set(
  STORAGE_SYNC_STATUS_VALUES,
)
const STORAGE_SYNC_SOURCE_KIND_SET: ReadonlySet<string> = new Set(
  STORAGE_SYNC_SOURCE_KIND_VALUES,
)
const STORAGE_SYNC_NODE_ID_RE = /^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$/
const STORAGE_SYNC_MANAGED_QUERY_KEYS: ReadonlySet<string> = new Set([
  'status',
  'node_id',
  'source_kind',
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

export type LogsUrlType = Exclude<LogsTypeFilter, 'call'>
export type LogsUrlStatus = (typeof LOGS_STATUS_VALUES)[number]
export type ImageTaskUrlStatus = (typeof IMAGE_TASK_STATUS_VALUES)[number]

/**
 * C04 统一「调用日志」（`/logs`）URL 白名单查询参数：
 * 严禁把 `call_id`、`request_id`、`trace_id`、`task_id`、`api_key_id`、`account_id`、`q` 写入浏览器地址。
 */
export interface CallsUrlSearch {
  operation?: CallsUrlOperation
  channel?: AccountChannel
  line?: CallsUrlLine
  status?: CallsUrlStatus
  http_status?: number
  min_duration_ms?: number
  start_date?: string
  end_date?: string
  page?: number
  page_size?: CallsPageSize
}

export interface LogsUrlSearch {
  type?: LogsUrlType
  channel?: AccountChannel
  status?: LogsUrlStatus
  start_date?: string
  end_date?: string
  page?: number
  page_size?: SystemLogsPageSize
}

export interface ImageTasksUrlSearch {
  channel?: AccountChannel
  status?: ImageTaskUrlStatus
  start_date?: string
  end_date?: string
  page?: number
  page_size?: ImageTasksPageSize
}

export interface GalleryUrlSearch {
  channel?: AccountChannel
  start_date?: string
  end_date?: string
  page?: number
  page_size?: GalleryPageSize
}

export type TaskLogsUrlModule = Exclude<TaskLogsModuleFilter, 'all'>
export type TaskLogsUrlStatus = Exclude<TaskLogsStatusFilter, 'all'>
export type TaskLogsUrlActorType = Exclude<TaskLogsActorFilter, 'all'>

/**
 * `/task-logs` 白名单 URL 查询参数：
 * 严禁将 `operation_id`、`target_id`、`target_type`、`q`、`idempotency_key` 序列化进浏览器地址。
 */
export interface TaskLogsUrlSearch {
  module?: TaskLogsUrlModule
  status?: TaskLogsUrlStatus
  actor_type?: TaskLogsUrlActorType
  start_date?: string
  end_date?: string
  page?: number
  page_size?: TaskLogsPageSize
}

/**
 * `/storage/sync` 白名单 URL 查询参数：
 * 仅允许安全枚举、安全节点 ID 与合法分页；严禁将 `rel`、`batch_id`、`q`、凭据或未知参数写入地址栏。
 */
export interface StorageSyncUrlSearch {
  status?: StorageSyncUrlStatus
  node_id?: string
  source_kind?: StorageSyncUrlSourceKind
  page?: number
  page_size?: StorageSyncJobsPageSize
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

// ---------------------------------------------------------------------------
// C04 调用日志（`/logs`）URL 查询白名单编解码与 50/200/500 页长归一化
// ---------------------------------------------------------------------------

interface ParsedCallsQueryMeta {
  readonly search: CallsUrlSearch
  readonly hasAnyManagedListParam: boolean
  readonly hasExplicitPageSize: boolean
  readonly hasValidOmittedListParam: boolean
  readonly hadNormalizedOrDropped: boolean
}

function parseNonNegIntInRange(
  raw: string,
  min: number,
  max: number,
): number | undefined {
  if (!/^\d+$/.test(raw)) return undefined
  if (raw.length > 1 && raw.startsWith('0')) return undefined
  const num = Number(raw)
  if (!Number.isSafeInteger(num) || num < min || num > max) return undefined
  return num
}

function normalizeCallsLineParam(raw: string): CallsUrlLine | undefined {
  const lower = raw.trim().toLowerCase()
  if (lower === 'chatgpt_web') return 'web'
  if (lower === 'chatgpt_codex') return 'codex'
  if (CALLS_LINE_SET.has(lower)) return lower as CallsUrlLine
  return undefined
}

function normalizeCallsStatusParam(
  raw: string,
): { value: CallsUrlStatus; aliased: boolean } | undefined {
  const lower = raw.trim().toLowerCase()
  if (lower === 'success') return { value: 'succeeded', aliased: true }
  if (lower === 'limited') return { value: 'rate_limited', aliased: true }
  if (CALLS_STATUS_SET.has(lower)) {
    return { value: lower as CallsUrlStatus, aliased: lower !== raw }
  }
  return undefined
}

function parseCallsRawQuery(raw: RawQueryRecord): ParsedCallsQueryMeta {
  const rawKeys = Object.keys(raw)
  let hadNormalizedOrDropped = rawKeys.some(
    (key) => !CALLS_MANAGED_QUERY_KEYS.has(key),
  )
  const hasAnyManagedListParam = rawKeys.some((key) =>
    CALLS_MANAGED_QUERY_KEYS.has(key),
  )
  let hasValidOmittedListParam = false

  // 1. 解析 page_size（兼容旧 limit 与 20->50、100->200 归一；重复键一律丢弃）
  const pageSizeEntry = readSingleQueryParam(raw, 'page_size')
  const legacyLimitEntry = readSingleQueryParam(raw, 'limit')
  let pageSize: CallsPageSize | undefined
  let hasExplicitPageSize = false

  if (pageSizeEntry.present) {
    const normalized = !pageSizeEntry.duplicate
      ? normalizeLegacyCallsPageSize(pageSizeEntry.value)
      : null
    if (normalized) {
      pageSize = normalized.value
      hasExplicitPageSize = true
      if (normalized.normalized) hadNormalizedOrDropped = true
    } else {
      hadNormalizedOrDropped = true
    }
    if (legacyLimitEntry.present) hadNormalizedOrDropped = true
  } else if (legacyLimitEntry.present) {
    hadNormalizedOrDropped = true
    const normalized = !legacyLimitEntry.duplicate
      ? normalizeLegacyCallsPageSize(legacyLimitEntry.value)
      : null
    if (normalized) {
      pageSize = normalized.value
      hasExplicitPageSize = true
    }
  }

  // 2. 基于最终页长校验 page
  const pageEntry = readSingleQueryParam(raw, 'page')
  let page: number | undefined
  if (pageEntry.present) {
    const parsed = !pageEntry.duplicate
      ? parseStrictPositiveInt(pageEntry.value)
      : undefined
    const effectiveSize = pageSize ?? DEFAULT_CALLS_PAGE_SIZE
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

  // 3. operation / channel / line / status 白名单
  const opEntry = readSingleQueryParam(raw, 'operation')
  let operationVal: CallsUrlOperation | undefined
  if (opEntry.present) {
    const lower = opEntry.value.trim().toLowerCase()
    if (!opEntry.duplicate && lower === 'all') {
      hasValidOmittedListParam = true
      hadNormalizedOrDropped = true
    } else if (!opEntry.duplicate && CALLS_OPERATION_SET.has(lower)) {
      operationVal = lower as CallsUrlOperation
      if (opEntry.value !== lower) hadNormalizedOrDropped = true
    } else {
      hadNormalizedOrDropped = true
    }
  }

  const channelEntry = readSingleQueryParam(raw, 'channel')
  let channelVal: AccountChannel | undefined
  if (channelEntry.present) {
    const lower = channelEntry.value.trim().toLowerCase()
    if (!channelEntry.duplicate && lower === 'all') {
      hasValidOmittedListParam = true
      hadNormalizedOrDropped = true
    } else if (!channelEntry.duplicate && ACCOUNT_CHANNEL_SET.has(lower)) {
      channelVal = lower as AccountChannel
      if (channelEntry.value !== lower) hadNormalizedOrDropped = true
    } else {
      hadNormalizedOrDropped = true
    }
  }

  const lineEntry = readSingleQueryParam(raw, 'line')
  let lineVal: CallsUrlLine | undefined
  if (lineEntry.present) {
    const lower = lineEntry.value.trim().toLowerCase()
    if (!lineEntry.duplicate && lower === 'all') {
      hasValidOmittedListParam = true
      hadNormalizedOrDropped = true
    } else if (!lineEntry.duplicate) {
      const normalizedLine = normalizeCallsLineParam(lower)
      const channelAllowsLine =
        !channelVal ||
        (channelVal === 'chatgpt'
          ? normalizedLine === 'web' || normalizedLine === 'codex'
          : normalizedLine === channelVal)
      if (normalizedLine && channelAllowsLine) {
        lineVal = normalizedLine
        if (lineEntry.value !== normalizedLine) hadNormalizedOrDropped = true
      } else {
        hadNormalizedOrDropped = true
      }
    } else {
      hadNormalizedOrDropped = true
    }
  }

  const statusEntry = readSingleQueryParam(raw, 'status')
  let statusVal: CallsUrlStatus | undefined
  if (statusEntry.present) {
    const lower = statusEntry.value.trim().toLowerCase()
    if (!statusEntry.duplicate && lower === 'all') {
      hasValidOmittedListParam = true
      hadNormalizedOrDropped = true
    } else if (!statusEntry.duplicate) {
      const normalizedStatus = normalizeCallsStatusParam(statusEntry.value)
      if (normalizedStatus) {
        statusVal = normalizedStatus.value
        if (normalizedStatus.aliased) hadNormalizedOrDropped = true
      } else {
        hadNormalizedOrDropped = true
      }
    } else {
      hadNormalizedOrDropped = true
    }
  }

  // 4. http_status (0..599) 与 min_duration_ms (1..86400000)
  const httpStatusEntry = readSingleQueryParam(raw, 'http_status')
  let httpStatusVal: number | undefined
  if (httpStatusEntry.present) {
    const lower = httpStatusEntry.value.trim().toLowerCase()
    if (!httpStatusEntry.duplicate && lower === 'all') {
      hasValidOmittedListParam = true
      hadNormalizedOrDropped = true
    } else if (!httpStatusEntry.duplicate) {
      const parsed = parseNonNegIntInRange(httpStatusEntry.value.trim(), 0, 599)
      if (parsed !== undefined) {
        httpStatusVal = parsed
        if (httpStatusEntry.value !== String(parsed)) {
          hadNormalizedOrDropped = true
        }
      } else {
        hadNormalizedOrDropped = true
      }
    } else {
      hadNormalizedOrDropped = true
    }
  }

  const minDurationEntry = readSingleQueryParam(raw, 'min_duration_ms')
  let minDurationVal: number | undefined
  if (minDurationEntry.present) {
    const lower = minDurationEntry.value.trim().toLowerCase()
    if (!minDurationEntry.duplicate && lower === 'all') {
      hasValidOmittedListParam = true
      hadNormalizedOrDropped = true
    } else if (!minDurationEntry.duplicate) {
      const parsed = parseNonNegIntInRange(
        minDurationEntry.value.trim(),
        1,
        CALLS_MAX_MIN_DURATION_MS,
      )
      if (parsed !== undefined) {
        minDurationVal = parsed
        if (minDurationEntry.value !== String(parsed)) {
          hadNormalizedOrDropped = true
        }
      } else {
        hadNormalizedOrDropped = true
      }
    } else {
      hadNormalizedOrDropped = true
    }
  }

  // 5. UTC+8 自然日区间（兼容旧 startDate/endDate，反序清空整段区间）
  const startCanonical = readSingleQueryParam(raw, 'start_date')
  const startLegacy = readSingleQueryParam(raw, 'startDate')
  const endCanonical = readSingleQueryParam(raw, 'end_date')
  const endLegacy = readSingleQueryParam(raw, 'endDate')

  let startDate: string | undefined
  if (startCanonical.present) {
    const trimmed = startCanonical.value.trim()
    if (!startCanonical.duplicate && isValidCalendarDate(trimmed)) {
      startDate = trimmed
      if (startCanonical.value !== trimmed) hadNormalizedOrDropped = true
    } else {
      hadNormalizedOrDropped = true
    }
    if (startLegacy.present) hadNormalizedOrDropped = true
  } else if (startLegacy.present) {
    hadNormalizedOrDropped = true
    const trimmed = startLegacy.value.trim()
    if (!startLegacy.duplicate && isValidCalendarDate(trimmed)) {
      startDate = trimmed
    }
  }

  let endDate: string | undefined
  if (endCanonical.present) {
    const trimmed = endCanonical.value.trim()
    if (!endCanonical.duplicate && isValidCalendarDate(trimmed)) {
      endDate = trimmed
      if (endCanonical.value !== trimmed) hadNormalizedOrDropped = true
    } else {
      hadNormalizedOrDropped = true
    }
    if (endLegacy.present) hadNormalizedOrDropped = true
  } else if (endLegacy.present) {
    hadNormalizedOrDropped = true
    const trimmed = endLegacy.value.trim()
    if (!endLegacy.duplicate && isValidCalendarDate(trimmed)) {
      endDate = trimmed
    }
  }

  if (startDate && endDate && startDate > endDate) {
    startDate = undefined
    endDate = undefined
    hadNormalizedOrDropped = true
  }

  const search: CallsUrlSearch = {}
  if (operationVal) search.operation = operationVal
  if (channelVal) search.channel = channelVal
  if (lineVal) search.line = lineVal
  if (statusVal) search.status = statusVal
  if (httpStatusVal !== undefined) search.http_status = httpStatusVal
  if (minDurationVal !== undefined) search.min_duration_ms = minDurationVal
  if (startDate) search.start_date = startDate
  if (endDate) search.end_date = endDate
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

function serializeCallsSearchQuery(
  search: CallsUrlSearch,
): Record<string, string> {
  const out: Record<string, string> = {}
  if (search.operation) out.operation = search.operation
  if (search.channel) out.channel = search.channel
  if (search.line) out.line = search.line
  if (search.status) out.status = search.status
  if (search.http_status !== undefined) {
    out.http_status = String(search.http_status)
  }
  if (search.min_duration_ms !== undefined) {
    out.min_duration_ms = String(search.min_duration_ms)
  }
  if (search.start_date) out.start_date = search.start_date
  if (search.end_date) out.end_date = search.end_date
  if (search.page && search.page > 1) out.page = String(search.page)
  if (search.page_size) out.page_size = String(search.page_size)
  return out
}

/**
 * 解析 `/logs`（C04 统一调用日志）URL 查询白名单，
 * 严禁放行 `call_id`、`request_id`、`trace_id`、`task_id`、`api_key_id`、`account_id`、`q`。
 */
export function parseCallsUrlSearch(
  raw: Record<string, unknown>,
): CallsUrlSearch {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return {}
  const record: RawQueryRecord = {}
  for (const [k, v] of Object.entries(raw)) {
    if (typeof v === 'string') {
      record[k] = v
    } else if (typeof v === 'number' && Number.isFinite(v)) {
      record[k] = String(v)
    } else if (Array.isArray(v)) {
      record[k] = v.map((item) => String(item))
    }
  }
  return parseCallsRawQuery(record).search
}

/**
 * 规范化首次进入 `/logs`（调用日志）时的 URL 查询：
 * - 裸 `/logs`：使用已保存页长偏好（默认 50）；
 * - 携带筛选/日期/页码的分享链（未显式传 page_size）：补默认 50，绝不改写本地偏好。
 */
export function resolveNormalizedCallsSearch(current: CallsUrlSearch): {
  normalized: CallsUrlSearch
  needsReplace: boolean
} {
  if (current.page_size !== undefined) {
    return { normalized: current, needsReplace: false }
  }
  const hasExplicitParams =
    current.operation !== undefined ||
    current.channel !== undefined ||
    current.line !== undefined ||
    current.status !== undefined ||
    current.http_status !== undefined ||
    current.min_duration_ms !== undefined ||
    current.start_date !== undefined ||
    current.end_date !== undefined ||
    current.page !== undefined
  const fallbackSize: CallsPageSize = hasExplicitParams
    ? DEFAULT_CALLS_PAGE_SIZE
    : readCallsPageSizePreference()
  return {
    normalized: {
      ...current,
      page_size: fallbackSize,
    },
    needsReplace: true,
  }
}

export function buildCallsUrlSearch(params: {
  operation?: CallsUrlOperation | 'all'
  channel?: F4ChannelFilter
  line?: CallsUrlLine | 'all'
  status?: CallsUrlStatus | 'all'
  httpStatus?: number | null
  minDurationMs?: number | null
  startDate?: string
  endDate?: string
  page?: number
  pageSize?: CallsPageSize
}): CallsUrlSearch {
  const validPageSize =
    params.pageSize !== undefined
      ? (parseCallsPageSize(params.pageSize) ?? undefined)
      : undefined
  const effectivePageSize: CallsPageSize =
    validPageSize ?? DEFAULT_CALLS_PAGE_SIZE

  const out: CallsUrlSearch = {}
  if (
    params.operation &&
    params.operation !== 'all' &&
    CALLS_OPERATION_SET.has(params.operation)
  ) {
    out.operation = params.operation
  }
  if (
    params.channel &&
    params.channel !== 'all' &&
    ACCOUNT_CHANNEL_SET.has(params.channel)
  ) {
    out.channel = params.channel
  }
  if (params.line && params.line !== 'all') {
    const normalizedLine = normalizeCallsLineParam(params.line)
    const channelAllowsLine =
      !out.channel ||
      (out.channel === 'chatgpt'
        ? normalizedLine === 'web' || normalizedLine === 'codex'
        : normalizedLine === out.channel)
    if (normalizedLine && channelAllowsLine) out.line = normalizedLine
  }
  if (
    params.status &&
    params.status !== 'all' &&
    CALLS_STATUS_SET.has(params.status)
  ) {
    out.status = params.status
  }
  if (
    typeof params.httpStatus === 'number' &&
    Number.isSafeInteger(params.httpStatus) &&
    params.httpStatus >= 0 &&
    params.httpStatus <= 599
  ) {
    out.http_status = params.httpStatus
  }
  if (
    typeof params.minDurationMs === 'number' &&
    Number.isSafeInteger(params.minDurationMs) &&
    params.minDurationMs >= 1 &&
    params.minDurationMs <= CALLS_MAX_MIN_DURATION_MS
  ) {
    out.min_duration_ms = params.minDurationMs
  }
  const cleanStart =
    typeof params.startDate === 'string' &&
    isValidCalendarDate(params.startDate.trim())
      ? params.startDate.trim()
      : ''
  const cleanEnd =
    typeof params.endDate === 'string' &&
    isValidCalendarDate(params.endDate.trim())
      ? params.endDate.trim()
      : ''
  if (cleanStart && cleanEnd && cleanStart <= cleanEnd) {
    out.start_date = cleanStart
    out.end_date = cleanEnd
  } else if (cleanStart && !cleanEnd) {
    out.start_date = cleanStart
  } else if (!cleanStart && cleanEnd) {
    out.end_date = cleanEnd
  }
  if (
    typeof params.page === 'number' &&
    params.page > 1 &&
    isSafePageForSize(params.page, effectivePageSize)
  ) {
    out.page = params.page
  }
  if (validPageSize !== undefined) {
    out.page_size = validPageSize
  }
  return out
}

// ---------------------------------------------------------------------------
// F4 列表路由 URL 查询编解码与页长偏好归一化（复用 f4Query.ts 单一事实源）
// ---------------------------------------------------------------------------

function logsParseResultToUrlSearch(
  parsed: ReturnType<typeof parseLogsSearch>,
): LogsUrlSearch {
  const out: LogsUrlSearch = {}
  if (parsed.state.type !== 'call') {
    out.type = parsed.state.type
  }
  if (parsed.state.channel !== 'all') {
    out.channel = parsed.state.channel
  }
  if (parsed.state.status !== 'all') {
    out.status = parsed.state.status
  }
  if (parsed.state.startDate) {
    out.start_date = parsed.state.startDate
  }
  if (parsed.state.endDate) {
    out.end_date = parsed.state.endDate
  }
  if (parsed.state.page > 1) {
    out.page = parsed.state.page
  }
  if (parsed.hasExplicitPageSize) {
    out.page_size = parsed.state.pageSize
  }
  return out
}

/**
 * 解析 `/logs`（系统日志）URL 查询白名单，兼容旧 `limit`/`startDate`/`endDate`，
 * 省略默认 `type=call` 并保留 `type=all` 与 `type=account`。
 */
export function parseLogsUrlSearch(
  raw: Record<string, unknown>,
): LogsUrlSearch {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return {}
  return logsParseResultToUrlSearch(parseLogsSearch(raw))
}

/**
 * 依据兼容基线规范化首次进入 `/logs` 时的 URL 查询：
 * - 裸 `/logs`（无 type/channel/status/start_date/end_date/page/page_size）：使用已保存页长偏好；
 * - 携带筛选、日期或页码的分享链接（未显式传 page_size）：补默认 20，绝不改写页长偏好。
 */
export function resolveNormalizedLogsSearch(current: LogsUrlSearch): {
  normalized: LogsUrlSearch
  needsReplace: boolean
} {
  if (current.page_size !== undefined) {
    return { normalized: current, needsReplace: false }
  }
  const hasExplicitParams =
    current.type !== undefined ||
    current.channel !== undefined ||
    current.status !== undefined ||
    current.start_date !== undefined ||
    current.end_date !== undefined ||
    current.page !== undefined
  const fallbackSize: SystemLogsPageSize = hasExplicitParams
    ? DEFAULT_SYSTEM_LOGS_PAGE_SIZE
    : readSystemLogsPageSizePreference()
  return {
    normalized: {
      ...current,
      page_size: fallbackSize,
    },
    needsReplace: true,
  }
}

export function buildLogsUrlSearch(params: {
  type?: LogsTypeFilter
  channel?: F4ChannelFilter
  status?: LogsStatusFilter
  startDate?: string
  endDate?: string
  page?: number
  pageSize?: SystemLogsPageSize
}): LogsUrlSearch {
  const validPageSize =
    params.pageSize !== undefined
      ? (parseSystemLogsPageSize(params.pageSize) ?? undefined)
      : undefined
  const effectivePageSize: SystemLogsPageSize =
    validPageSize ?? DEFAULT_SYSTEM_LOGS_PAGE_SIZE
  const safeType: LogsTypeFilter =
    params.type && LOGS_TYPE_SET.has(params.type) ? params.type : 'call'
  const safeChannel: F4ChannelFilter =
    params.channel && ACCOUNT_CHANNEL_SET.has(params.channel)
      ? params.channel
      : 'all'
  const safeStatus: LogsStatusFilter =
    params.status && LOGS_STATUS_SET.has(params.status) ? params.status : 'all'
  const safePage =
    typeof params.page === 'number' &&
    isSafeF4PageForSize(params.page, effectivePageSize)
      ? params.page
      : 1

  const serialized = serializeLogsSearch(
    {
      type: safeType,
      channel: safeChannel,
      status: safeStatus,
      startDate: typeof params.startDate === 'string' ? params.startDate : '',
      endDate: typeof params.endDate === 'string' ? params.endDate : '',
      page: safePage,
      pageSize: effectivePageSize,
    },
    {
      pageSizeMode: 'preserve-explicit',
      includeExplicitPageSize: validPageSize !== undefined,
    },
  )
  return parseLogsUrlSearch(serialized)
}

function imageTasksParseResultToUrlSearch(
  parsed: ReturnType<typeof parseImageTasksSearch>,
): ImageTasksUrlSearch {
  const out: ImageTasksUrlSearch = {}
  if (parsed.state.channel !== 'all') {
    out.channel = parsed.state.channel
  }
  if (parsed.state.status !== 'all') {
    out.status = parsed.state.status
  }
  if (parsed.state.startDate) {
    out.start_date = parsed.state.startDate
  }
  if (parsed.state.endDate) {
    out.end_date = parsed.state.endDate
  }
  if (parsed.state.page > 1) {
    out.page = parsed.state.page
  }
  if (parsed.hasExplicitPageSize) {
    out.page_size = parsed.state.pageSize
  }
  return out
}

/**
 * 解析 `/logs/tasks`（图片任务）URL 查询白名单，绝不允许 `task_id`/`resolution_token` 进入 URL。
 */
export function parseImageTasksUrlSearch(
  raw: Record<string, unknown>,
): ImageTasksUrlSearch {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return {}
  return imageTasksParseResultToUrlSearch(parseImageTasksSearch(raw))
}

/**
 * 依据兼容基线规范化首次进入 `/logs/tasks` 时的 URL 查询：
 * - 裸 `/logs/tasks`（无 channel/status/start_date/end_date/page/page_size）：使用已保存页长偏好；
 * - 携带筛选、日期或页码的分享链接（未显式传 page_size）：补默认 20，绝不改写页长偏好。
 */
export function resolveNormalizedImageTasksSearch(
  current: ImageTasksUrlSearch,
): {
  normalized: ImageTasksUrlSearch
  needsReplace: boolean
} {
  if (current.page_size !== undefined) {
    return { normalized: current, needsReplace: false }
  }
  const hasExplicitParams =
    current.channel !== undefined ||
    current.status !== undefined ||
    current.start_date !== undefined ||
    current.end_date !== undefined ||
    current.page !== undefined
  const fallbackSize: ImageTasksPageSize = hasExplicitParams
    ? DEFAULT_IMAGE_TASKS_PAGE_SIZE
    : readImageTasksPageSizePreference()
  return {
    normalized: {
      ...current,
      page_size: fallbackSize,
    },
    needsReplace: true,
  }
}

export function buildImageTasksUrlSearch(params: {
  channel?: F4ChannelFilter
  status?: ImageTaskStatusFilter
  startDate?: string
  endDate?: string
  page?: number
  pageSize?: ImageTasksPageSize
}): ImageTasksUrlSearch {
  const validPageSize =
    params.pageSize !== undefined
      ? (parseImageTasksPageSize(params.pageSize) ?? undefined)
      : undefined
  const effectivePageSize: ImageTasksPageSize =
    validPageSize ?? DEFAULT_IMAGE_TASKS_PAGE_SIZE
  const safeChannel: F4ChannelFilter =
    params.channel && ACCOUNT_CHANNEL_SET.has(params.channel)
      ? params.channel
      : 'all'
  const safeStatus: ImageTaskStatusFilter =
    params.status && IMAGE_TASK_STATUS_SET.has(params.status)
      ? params.status
      : 'all'
  const safePage =
    typeof params.page === 'number' &&
    isSafeF4PageForSize(params.page, effectivePageSize)
      ? params.page
      : 1

  const serialized = serializeImageTasksSearch(
    {
      channel: safeChannel,
      status: safeStatus,
      startDate: typeof params.startDate === 'string' ? params.startDate : '',
      endDate: typeof params.endDate === 'string' ? params.endDate : '',
      page: safePage,
      pageSize: effectivePageSize,
    },
    {
      pageSizeMode: 'preserve-explicit',
      includeExplicitPageSize: validPageSize !== undefined,
    },
  )
  return parseImageTasksUrlSearch(serialized)
}

function galleryParseResultToUrlSearch(
  parsed: ReturnType<typeof parseGallerySearch>,
): GalleryUrlSearch {
  const out: GalleryUrlSearch = {}
  if (parsed.state.channel !== 'all') {
    out.channel = parsed.state.channel
  }
  if (parsed.state.startDate) {
    out.start_date = parsed.state.startDate
  }
  if (parsed.state.endDate) {
    out.end_date = parsed.state.endDate
  }
  if (parsed.state.page > 1) {
    out.page = parsed.state.page
  }
  if (parsed.hasExplicitPageSize) {
    out.page_size = parsed.state.pageSize
  }
  return out
}

/**
 * 解析 `/gallery`（图库）URL 查询白名单，严格剔除 `status`/`search`/`tag`/`task_id`。
 */
export function parseGalleryUrlSearch(
  raw: Record<string, unknown>,
): GalleryUrlSearch {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return {}
  return galleryParseResultToUrlSearch(parseGallerySearch(raw))
}

/**
 * 依据兼容基线规范化首次进入 `/gallery` 时的 URL 查询：
 * - 裸 `/gallery`（无 channel/start_date/end_date/page/page_size）：使用已保存页长偏好（默认 24）；
 * - 携带筛选、日期或页码的分享链接（未显式传 page_size）：补默认 24，绝不改写页长偏好。
 */
export function resolveNormalizedGallerySearch(current: GalleryUrlSearch): {
  normalized: GalleryUrlSearch
  needsReplace: boolean
} {
  if (current.page_size !== undefined) {
    return { normalized: current, needsReplace: false }
  }
  const hasExplicitParams =
    current.channel !== undefined ||
    current.start_date !== undefined ||
    current.end_date !== undefined ||
    current.page !== undefined
  const fallbackSize: GalleryPageSize = hasExplicitParams
    ? DEFAULT_GALLERY_PAGE_SIZE
    : readGalleryPageSizePreference()
  return {
    normalized: {
      ...current,
      page_size: fallbackSize,
    },
    needsReplace: true,
  }
}

export function buildGalleryUrlSearch(params: {
  channel?: F4ChannelFilter
  startDate?: string
  endDate?: string
  page?: number
  pageSize?: GalleryPageSize
}): GalleryUrlSearch {
  const validPageSize =
    params.pageSize !== undefined
      ? (parseGalleryPageSize(params.pageSize) ?? undefined)
      : undefined
  const effectivePageSize: GalleryPageSize =
    validPageSize ?? DEFAULT_GALLERY_PAGE_SIZE
  const safeChannel: F4ChannelFilter =
    params.channel && ACCOUNT_CHANNEL_SET.has(params.channel)
      ? params.channel
      : 'all'
  const safePage =
    typeof params.page === 'number' &&
    isSafeF4PageForSize(params.page, effectivePageSize)
      ? params.page
      : 1

  const serialized = serializeGallerySearch(
    {
      channel: safeChannel,
      startDate: typeof params.startDate === 'string' ? params.startDate : '',
      endDate: typeof params.endDate === 'string' ? params.endDate : '',
      page: safePage,
      pageSize: effectivePageSize,
    },
    {
      pageSizeMode: 'preserve-explicit',
      includeExplicitPageSize: validPageSize !== undefined,
    },
  )
  return parseGalleryUrlSearch(serialized)
}

interface ParsedTaskLogsQueryMeta {
  readonly search: TaskLogsUrlSearch
  readonly hasAnyManagedListParam: boolean
  readonly hasExplicitPageSize: boolean
  readonly hasValidOmittedListParam: boolean
  readonly hadNormalizedOrDropped: boolean
}

function parseTaskLogsRawQuery(raw: RawQueryRecord): ParsedTaskLogsQueryMeta {
  const rawKeys = Object.keys(raw)
  let hadNormalizedOrDropped = rawKeys.some(
    (key) => !TASK_LOGS_MANAGED_QUERY_KEYS.has(key),
  )
  const hasAnyManagedListParam = rawKeys.some((key) =>
    TASK_LOGS_MANAGED_QUERY_KEYS.has(key),
  )
  let hasValidOmittedListParam = false

  // 1. 先解析 page_size（仅允许 50 / 200 / 500，重复键丢弃）
  const pageSizeEntry = readSingleQueryParam(raw, 'page_size')
  let pageSize: TaskLogsPageSize | undefined
  let hasExplicitPageSize = false
  if (pageSizeEntry.present) {
    const parsed = !pageSizeEntry.duplicate
      ? (parseTaskLogsPageSize(pageSizeEntry.value) ?? undefined)
      : undefined
    if (parsed !== undefined) {
      pageSize = parsed
      hasExplicitPageSize = true
    } else {
      hadNormalizedOrDropped = true
    }
  }

  // 2. 基于最终页长校验 page
  const pageEntry = readSingleQueryParam(raw, 'page')
  let page: number | undefined
  if (pageEntry.present) {
    const parsed = !pageEntry.duplicate
      ? parseStrictPositiveInt(pageEntry.value)
      : undefined
    const effectiveSize = pageSize ?? DEFAULT_TASK_LOGS_PAGE_SIZE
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

  // 3. module / status / actor_type 白名单（历史别名 images -> gallery、backup -> backups 规范化）
  const moduleEntry = readSingleQueryParam(raw, 'module')
  let moduleVal: TaskLogsUrlModule | undefined
  if (moduleEntry.present) {
    const lower = moduleEntry.value.trim().toLowerCase()
    if (!moduleEntry.duplicate && lower === 'all') {
      hasValidOmittedListParam = true
      hadNormalizedOrDropped = true
    } else if (!moduleEntry.duplicate) {
      const normalizedMod = normalizeTaskLogsModuleValue(lower)
      if (normalizedMod) {
        moduleVal = normalizedMod.canonical
        if (
          normalizedMod.aliased ||
          moduleEntry.value !== normalizedMod.canonical
        ) {
          hadNormalizedOrDropped = true
        }
      } else {
        hadNormalizedOrDropped = true
      }
    } else {
      hadNormalizedOrDropped = true
    }
  }

  const statusEntry = readSingleQueryParam(raw, 'status')
  let statusVal: TaskLogsUrlStatus | undefined
  if (statusEntry.present) {
    const lower = statusEntry.value.trim().toLowerCase()
    if (!statusEntry.duplicate && lower === 'all') {
      hasValidOmittedListParam = true
      hadNormalizedOrDropped = true
    } else if (!statusEntry.duplicate && TASK_LOGS_STATUS_SET.has(lower)) {
      statusVal = lower as TaskLogsUrlStatus
      if (statusEntry.value !== lower) hadNormalizedOrDropped = true
    } else {
      hadNormalizedOrDropped = true
    }
  }

  const actorEntry = readSingleQueryParam(raw, 'actor_type')
  let actorVal: TaskLogsUrlActorType | undefined
  if (actorEntry.present) {
    const lower = actorEntry.value.trim().toLowerCase()
    if (!actorEntry.duplicate && lower === 'all') {
      hasValidOmittedListParam = true
      hadNormalizedOrDropped = true
    } else if (!actorEntry.duplicate && TASK_LOGS_ACTOR_SET.has(lower)) {
      actorVal = lower as TaskLogsUrlActorType
      if (actorEntry.value !== lower) hadNormalizedOrDropped = true
    } else {
      hadNormalizedOrDropped = true
    }
  }

  // 4. UTC+8 自然日区间（反序清空整段区间）
  const startEntry = readSingleQueryParam(raw, 'start_date')
  let startDate: string | undefined
  if (startEntry.present) {
    const trimmed = startEntry.value.trim()
    if (!startEntry.duplicate && isValidCalendarDate(trimmed)) {
      startDate = trimmed
      if (startEntry.value !== trimmed) hadNormalizedOrDropped = true
    } else {
      hadNormalizedOrDropped = true
    }
  }

  const endEntry = readSingleQueryParam(raw, 'end_date')
  let endDate: string | undefined
  if (endEntry.present) {
    const trimmed = endEntry.value.trim()
    if (!endEntry.duplicate && isValidCalendarDate(trimmed)) {
      endDate = trimmed
      if (endEntry.value !== trimmed) hadNormalizedOrDropped = true
    } else {
      hadNormalizedOrDropped = true
    }
  }

  if (startDate && endDate && startDate > endDate) {
    startDate = undefined
    endDate = undefined
    hadNormalizedOrDropped = true
  }

  const search: TaskLogsUrlSearch = {}
  if (moduleVal) search.module = moduleVal
  if (statusVal) search.status = statusVal
  if (actorVal) search.actor_type = actorVal
  if (startDate) search.start_date = startDate
  if (endDate) search.end_date = endDate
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

function serializeTaskLogsSearchQuery(
  search: TaskLogsUrlSearch,
): Record<string, string> {
  const out: Record<string, string> = {}
  if (search.module) out.module = search.module
  if (search.status) out.status = search.status
  if (search.actor_type) out.actor_type = search.actor_type
  if (search.start_date) out.start_date = search.start_date
  if (search.end_date) out.end_date = search.end_date
  if (search.page && search.page > 1) out.page = String(search.page)
  if (search.page_size) out.page_size = String(search.page_size)
  return out
}

/**
 * 解析 `/task-logs`（任务日志）URL 查询白名单，
 * 严格剔除 `operation_id` / `target_id` / `target_type` / `q` / `idempotency_key` 等敏感定位与搜索值。
 */
export function parseTaskLogsUrlSearch(
  raw: Record<string, unknown>,
): TaskLogsUrlSearch {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return {}
  const record: RawQueryRecord = {}
  for (const [k, v] of Object.entries(raw)) {
    if (typeof v === 'string') {
      record[k] = v
    } else if (typeof v === 'number' && Number.isFinite(v)) {
      record[k] = String(v)
    } else if (Array.isArray(v)) {
      record[k] = v.map((item) => String(item))
    }
  }
  return parseTaskLogsRawQuery(record).search
}

/**
 * 规范化首次进入 `/task-logs` 时的 URL 查询：
 * - 裸 `/task-logs`：使用已保存页长偏好（默认 50）；
 * - 携带筛选/日期/页码的分享链（未显式传 page_size）：补默认 50，绝不改写本地偏好。
 */
export function resolveNormalizedTaskLogsSearch(current: TaskLogsUrlSearch): {
  normalized: TaskLogsUrlSearch
  needsReplace: boolean
} {
  if (current.page_size !== undefined) {
    return { normalized: current, needsReplace: false }
  }
  const hasExplicitParams =
    current.module !== undefined ||
    current.status !== undefined ||
    current.actor_type !== undefined ||
    current.start_date !== undefined ||
    current.end_date !== undefined ||
    current.page !== undefined
  const fallbackSize: TaskLogsPageSize = hasExplicitParams
    ? DEFAULT_TASK_LOGS_PAGE_SIZE
    : readTaskLogsPageSizePreference()
  return {
    normalized: {
      ...current,
      page_size: fallbackSize,
    },
    needsReplace: true,
  }
}

export function buildTaskLogsUrlSearch(params: {
  module?: TaskLogsModuleFilter | 'images' | 'backup'
  status?: TaskLogsStatusFilter
  actorType?: TaskLogsActorFilter
  startDate?: string
  endDate?: string
  page?: number
  pageSize?: TaskLogsPageSize
}): TaskLogsUrlSearch {
  const validPageSize =
    params.pageSize !== undefined
      ? (parseTaskLogsPageSize(params.pageSize) ?? undefined)
      : undefined
  const effectivePageSize: TaskLogsPageSize =
    validPageSize ?? DEFAULT_TASK_LOGS_PAGE_SIZE

  const out: TaskLogsUrlSearch = {}
  if (params.module && params.module !== 'all') {
    const normalizedMod = normalizeTaskLogsModuleValue(params.module)
    if (normalizedMod) {
      out.module = normalizedMod.canonical
    }
  }
  if (params.status && params.status !== 'all' && TASK_LOGS_STATUS_SET.has(params.status)) {
    out.status = params.status
  }
  if (
    params.actorType &&
    params.actorType !== 'all' &&
    TASK_LOGS_ACTOR_SET.has(params.actorType)
  ) {
    out.actor_type = params.actorType
  }
  const cleanStart =
    typeof params.startDate === 'string' && isValidCalendarDate(params.startDate.trim())
      ? params.startDate.trim()
      : ''
  const cleanEnd =
    typeof params.endDate === 'string' && isValidCalendarDate(params.endDate.trim())
      ? params.endDate.trim()
      : ''
  if (cleanStart && cleanEnd && cleanStart <= cleanEnd) {
    out.start_date = cleanStart
    out.end_date = cleanEnd
  } else if (cleanStart && !cleanEnd) {
    out.start_date = cleanStart
  } else if (!cleanStart && cleanEnd) {
    out.end_date = cleanEnd
  }
  if (
    typeof params.page === 'number' &&
    params.page > 1 &&
    isSafePageForSize(params.page, effectivePageSize)
  ) {
    out.page = params.page
  }
  if (validPageSize !== undefined) {
    out.page_size = validPageSize
  }
  return out
}

// ---------------------------------------------------------------------------
// C05 存储同步队列（`/storage/sync`）URL 白名单编解码与 50/100/200 页长归一化
// ---------------------------------------------------------------------------

interface ParsedStorageSyncQueryMeta {
  readonly search: StorageSyncUrlSearch
  readonly hasAnyManagedListParam: boolean
  readonly hasExplicitPageSize: boolean
  readonly hasValidOmittedListParam: boolean
  readonly hadNormalizedOrDropped: boolean
}

function isSafeStorageSyncNodeId(raw: string): boolean {
  if (!raw || raw.includes('@') || hasControlChar(raw)) return false
  if (/^(?:eyJ[A-Za-z0-9_-]{8,}|jm_live_|sk-|rt_|sess_)/i.test(raw)) {
    return false
  }
  return STORAGE_SYNC_NODE_ID_RE.test(raw)
}

function parseStorageSyncRawQuery(
  raw: RawQueryRecord,
): ParsedStorageSyncQueryMeta {
  const rawKeys = Object.keys(raw)
  let hadNormalizedOrDropped = rawKeys.some(
    (key) => !STORAGE_SYNC_MANAGED_QUERY_KEYS.has(key),
  )
  const hasAnyManagedListParam = rawKeys.some((key) =>
    STORAGE_SYNC_MANAGED_QUERY_KEYS.has(key),
  )
  let hasValidOmittedListParam = false

  // 1. 解析 page_size（仅允许 50 / 100 / 200，重复键丢弃）
  const pageSizeEntry = readSingleQueryParam(raw, 'page_size')
  let pageSize: StorageSyncJobsPageSize | undefined
  let hasExplicitPageSize = false
  if (pageSizeEntry.present) {
    const parsed = !pageSizeEntry.duplicate
      ? (parseStorageSyncJobsPageSize(pageSizeEntry.value) ?? undefined)
      : undefined
    if (parsed !== undefined) {
      pageSize = parsed
      hasExplicitPageSize = true
    } else {
      hadNormalizedOrDropped = true
    }
  }

  // 2. 基于最终页长校验 page
  const pageEntry = readSingleQueryParam(raw, 'page')
  let page: number | undefined
  if (pageEntry.present) {
    const parsed = !pageEntry.duplicate
      ? parseStrictPositiveInt(pageEntry.value)
      : undefined
    const effectiveSize = pageSize ?? DEFAULT_STORAGE_SYNC_JOBS_PAGE_SIZE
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

  // 3. status 白名单
  const statusEntry = readSingleQueryParam(raw, 'status')
  let statusVal: StorageSyncUrlStatus | undefined
  if (statusEntry.present) {
    const lower = statusEntry.value.trim().toLowerCase()
    if (!statusEntry.duplicate && lower === 'all') {
      hasValidOmittedListParam = true
      hadNormalizedOrDropped = true
    } else if (!statusEntry.duplicate && STORAGE_SYNC_STATUS_SET.has(lower)) {
      statusVal = lower as StorageSyncUrlStatus
      if (statusEntry.value !== lower) hadNormalizedOrDropped = true
    } else {
      hadNormalizedOrDropped = true
    }
  }

  // 4. node_id 白名单（严格正则，拒凭据/点段/路径字符）
  const nodeIdEntry = readSingleQueryParam(raw, 'node_id')
  let nodeIdVal: string | undefined
  if (nodeIdEntry.present) {
    const trimmed = nodeIdEntry.value.trim()
    if (!nodeIdEntry.duplicate && trimmed.toLowerCase() === 'all') {
      hasValidOmittedListParam = true
      hadNormalizedOrDropped = true
    } else if (!nodeIdEntry.duplicate && isSafeStorageSyncNodeId(trimmed)) {
      nodeIdVal = trimmed
      if (nodeIdEntry.value !== trimmed) hadNormalizedOrDropped = true
    } else {
      hadNormalizedOrDropped = true
    }
  }

  // 5. source_kind 白名单（local / staging）
  const sourceKindEntry = readSingleQueryParam(raw, 'source_kind')
  let sourceKindVal: StorageSyncUrlSourceKind | undefined
  if (sourceKindEntry.present) {
    const lower = sourceKindEntry.value.trim().toLowerCase()
    if (!sourceKindEntry.duplicate && lower === 'all') {
      hasValidOmittedListParam = true
      hadNormalizedOrDropped = true
    } else if (
      !sourceKindEntry.duplicate &&
      STORAGE_SYNC_SOURCE_KIND_SET.has(lower)
    ) {
      sourceKindVal = lower as StorageSyncUrlSourceKind
      if (sourceKindEntry.value !== lower) hadNormalizedOrDropped = true
    } else {
      hadNormalizedOrDropped = true
    }
  }

  const search: StorageSyncUrlSearch = {}
  if (statusVal) search.status = statusVal
  if (nodeIdVal) search.node_id = nodeIdVal
  if (sourceKindVal) search.source_kind = sourceKindVal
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

function serializeStorageSyncSearchQuery(
  search: StorageSyncUrlSearch,
): Record<string, string> {
  const out: Record<string, string> = {}
  if (search.status) out.status = search.status
  if (search.node_id) out.node_id = search.node_id
  if (search.source_kind) out.source_kind = search.source_kind
  if (search.page && search.page > 1) out.page = String(search.page)
  if (search.page_size) out.page_size = String(search.page_size)
  return out
}

/**
 * 解析 `/storage/sync` URL 查询白名单：
 * 仅保留 `status`/`node_id`/`source_kind`/`page`/`page_size`，严禁把 `rel`/`batch_id`/`q` 写入 URL。
 */
export function parseStorageSyncUrlSearch(
  raw: Record<string, unknown>,
): StorageSyncUrlSearch {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return {}
  const record: RawQueryRecord = {}
  for (const [k, v] of Object.entries(raw)) {
    if (typeof v === 'string') {
      record[k] = v
    } else if (typeof v === 'number' && Number.isFinite(v)) {
      record[k] = String(v)
    } else if (Array.isArray(v)) {
      record[k] = v.map((item) => String(item))
    }
  }
  return parseStorageSyncRawQuery(record).search
}

/**
 * 规范化首次进入 `/storage/sync` 时的 URL 查询：
 * - 裸 `/storage/sync`：使用已保存页长偏好（默认 50）；
 * - 携带筛选/页码的分享链（未显式传 page_size）：补默认 50，绝不改写本地偏好。
 */
export function resolveNormalizedStorageSyncSearch(
  current: StorageSyncUrlSearch,
): {
  normalized: StorageSyncUrlSearch
  needsReplace: boolean
} {
  if (current.page_size !== undefined) {
    return { normalized: current, needsReplace: false }
  }
  const hasExplicitParams =
    current.status !== undefined ||
    current.node_id !== undefined ||
    current.source_kind !== undefined ||
    current.page !== undefined
  const fallbackSize: StorageSyncJobsPageSize = hasExplicitParams
    ? DEFAULT_STORAGE_SYNC_JOBS_PAGE_SIZE
    : readStorageSyncJobsPageSizePreference()
  return {
    normalized: {
      ...current,
      page_size: fallbackSize,
    },
    needsReplace: true,
  }
}

export function buildStorageSyncUrlSearch(params: {
  status?: StorageSyncUrlStatus | 'all'
  nodeId?: string
  sourceKind?: StorageSyncUrlSourceKind | 'all'
  page?: number
  pageSize?: StorageSyncJobsPageSize
}): StorageSyncUrlSearch {
  const validPageSize =
    params.pageSize !== undefined
      ? (parseStorageSyncJobsPageSize(params.pageSize) ?? undefined)
      : undefined
  const effectivePageSize: StorageSyncJobsPageSize =
    validPageSize ?? DEFAULT_STORAGE_SYNC_JOBS_PAGE_SIZE

  const out: StorageSyncUrlSearch = {}
  if (
    params.status &&
    params.status !== 'all' &&
    STORAGE_SYNC_STATUS_SET.has(params.status)
  ) {
    out.status = params.status
  }
  const trimmedNodeId = params.nodeId?.trim() ?? ''
  if (
    trimmedNodeId &&
    trimmedNodeId !== 'all' &&
    isSafeStorageSyncNodeId(trimmedNodeId)
  ) {
    out.node_id = trimmedNodeId
  }
  if (
    params.sourceKind &&
    params.sourceKind !== 'all' &&
    STORAGE_SYNC_SOURCE_KIND_SET.has(params.sourceKind)
  ) {
    out.source_kind = params.sourceKind
  }
  if (
    typeof params.page === 'number' &&
    params.page > 1 &&
    isSafePageForSize(params.page, effectivePageSize)
  ) {
    out.page = params.page
  }
  if (validPageSize !== undefined) {
    out.page_size = validPageSize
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

function hasValidOmittedF4ListParam(
  raw: RawQueryRecord,
  options: { checkTypeCall?: boolean; checkStatusAll?: boolean },
): boolean {
  if (options.checkTypeCall) {
    const typeEntry = readSingleQueryParam(raw, 'type')
    if (
      typeEntry.present &&
      !typeEntry.duplicate &&
      typeEntry.value.toLowerCase() === 'call'
    ) {
      return true
    }
  }
  const channelEntry = readSingleQueryParam(raw, 'channel')
  if (
    channelEntry.present &&
    !channelEntry.duplicate &&
    channelEntry.value.toLowerCase() === 'all'
  ) {
    return true
  }
  if (options.checkStatusAll) {
    const statusEntry = readSingleQueryParam(raw, 'status')
    if (
      statusEntry.present &&
      !statusEntry.duplicate &&
      statusEntry.value.toLowerCase() === 'all'
    ) {
      return true
    }
  }
  const pageEntry = readSingleQueryParam(raw, 'page')
  return pageEntry.present && !pageEntry.duplicate && pageEntry.value === '1'
}

export interface SafeTargetResult {
  readonly valid: boolean
  readonly name: F4RouteName | ConsoleRouteId
  readonly path: ConsoleAllKnownPath
  readonly query: Record<string, string>
  readonly fullPath: string
  /** 原始输入存在被规范化、剥离或重定向的差异（如未迁旧路由、重复/多余/敏感参数、尾斜杠、路径别名） */
  readonly normalized: boolean
  /** 若由旧路径别名规范化（如 `/settings` -> `/settings/basic`、`/settings/storage` -> `/storage`、`/logs/tasks` -> `/logs`），标记为 true */
  readonly aliasedFrom?: string
  /** 旧参数中无法一一映射而被安全归一的键名（例如 `/logs/tasks` 迁至 `/logs` 时的不可映射执行状态） */
  readonly unmappedParams?: readonly string[]
  /** 旧参数中被兼容归一化（如 `page_size: 20 -> 50`）的可读说明 */
  readonly normalizedNotes?: readonly string[]
  /** 从旧链接剥离的非白名单或敏感参数数量（绝不回显原始值） */
  readonly strippedSensitiveCount?: number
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
  /** 若为 true，且命中 `/logs` 无显式 `page_size` 时按裸列表偏好或默认 20 补齐；缺省沿用 `normalizeAccountsPageSize` */
  normalizeLogsPageSize?: boolean
  /** 若为 true，且命中 `/logs/tasks` 无显式 `page_size` 时按裸列表偏好或默认 20 补齐；缺省沿用 `normalizeAccountsPageSize` */
  normalizeImageTasksPageSize?: boolean
  /** 若为 true，且命中 `/gallery` 无显式 `page_size` 时按裸列表偏好或默认 24 补齐；缺省沿用 `normalizeAccountsPageSize` */
  normalizeGalleryPageSize?: boolean
  /** 若为 true，且命中 `/task-logs` 无显式 `page_size` 时按裸列表偏好或默认 50 补齐；缺省沿用 `normalizeAccountsPageSize` */
  normalizeTaskLogsPageSize?: boolean
  /** 若为 true，且命中 `/storage/sync` 无显式 `page_size` 时按裸列表偏好或默认 50 补齐；缺省沿用 `normalizeAccountsPageSize` */
  normalizeStorageSyncPageSize?: boolean
  /** 可选覆盖静态导航注册表（默认采用 `ACTIVE_CONSOLE_NAV_REGISTRY`，用于 A01/A02 验证全开放与部分交付两种状态） */
  registry?: ConsoleNavRegistry
  /** 内部递归保护，阻止 `/login?redirect=/login?...` 嵌套 */
  depth?: number
}

const LEGACY_TASK_STATUS_TO_CALL_STATUS: Readonly<Record<string, CallsUrlStatus>> = {
  succeeded: 'succeeded',
  pending_verification: 'pending_verification',
  failed: 'failed',
}

const LEGACY_TASKS_KNOWN_KEYS: ReadonlySet<string> = new Set([
  'channel',
  'status',
  'start_date',
  'end_date',
  'startDate',
  'endDate',
  'page',
  'page_size',
  'limit',
])

/**
 * 将 C04 切换后仍访问旧 `/logs/tasks?...` 的书签查询映射为 `/logs`（调用日志）受控白名单查询：
 * - 附加 `operation=image` 进入图片请求筛选态；
 * - 映射 `channel`（三渠道）、`start_date`/`end_date`、`page`、`page_size`（旧合法 20→50、100→200 自动归一）及原始图片任务执行状态（`succeeded`/`pending_verification`/`failed`）；
 * - 无法映射的执行状态（如 `submitting`/`result_saved`）或非法页长显式记录于 `unmappedParams` 并安全归一；
 * - 严禁携带 `task_id`/`resolution_token`/未知敏感参数（仅计入 `strippedSensitiveCount` 不回显值），也绝不映射到 `/task-logs`。
 */
export function mapLegacyImageTasksQueryToLogs(raw: RawQueryRecord): {
  query: Record<string, string>
  search: CallsUrlSearch
  unmappedParams: string[]
  normalizedNotes: string[]
  strippedSensitiveCount: number
  hadNormalizedOrDropped: boolean
  hasAnyListParam: boolean
  hasExplicitSupportedPageSize: boolean
  hasValidOmittedListParam: boolean
} {
  const parsedTasks = parseImageTasksSearch(raw)
  const unmappedParams: string[] = []
  const normalizedNotes: string[] = []
  let strippedSensitiveCount = 0
  let hadNormalizedOrDropped = parsedTasks.hadNormalizedOrDropped

  for (const key of Object.keys(raw)) {
    if (!LEGACY_TASKS_KNOWN_KEYS.has(key)) {
      strippedSensitiveCount += 1
      hadNormalizedOrDropped = true
    }
  }

  let mappedStatus: CallsUrlStatus | undefined
  const rawStatusEntry = readSingleQueryParam(raw, 'status')
  if (parsedTasks.state.status !== 'all') {
    const mapped = LEGACY_TASK_STATUS_TO_CALL_STATUS[parsedTasks.state.status]
    if (mapped) {
      mappedStatus = mapped
    } else {
      unmappedParams.push(`status:${parsedTasks.state.status}`)
      normalizedNotes.push(
        `旧任务状态 ${parsedTasks.state.status} 无一一对应调用结果，已放宽为全部图片结果`,
      )
      hadNormalizedOrDropped = true
    }
  } else if (
    rawStatusEntry.present &&
    !rawStatusEntry.duplicate &&
    rawStatusEntry.value.trim().toLowerCase() !== 'all'
  ) {
    unmappedParams.push('status:invalid')
    normalizedNotes.push('旧链接中包含无法识别的任务状态筛选，已安全忽略')
    hadNormalizedOrDropped = true
  }

  // 解析并兼容旧 page_size / limit（50/200/500 原样保留，仅白名单 20->50、100->200 展示具体归一数值；
  // 其余任意非法、重复、非数字或不支持值一律记录 page_size:invalid 与固定安全文案，绝不回显原始参数值）
  const rawPageSizeEntry = readSingleQueryParam(raw, 'page_size')
  const rawLimitEntry = readSingleQueryParam(raw, 'limit')
  let supportedPageSize: CallsPageSize | undefined

  const recordInvalidLegacyPageSize = () => {
    unmappedParams.push('page_size:invalid')
    normalizedNotes.push(
      `旧链接中的每页条数不在支持范围，已回落为默认 ${DEFAULT_CALLS_PAGE_SIZE}`,
    )
    hadNormalizedOrDropped = true
  }

  const tryParseLegacySize = (entry: {
    present: boolean
    duplicate: boolean
    value: string
  }) => {
    if (!entry.present) return
    if (entry.duplicate) {
      recordInvalidLegacyPageSize()
      return
    }
    const parsedNum = parseStrictPositiveInt(entry.value)
    if (parsedNum === undefined) {
      recordInvalidLegacyPageSize()
      return
    }
    const normalized = normalizeLegacyCallsPageSize(parsedNum)
    if (normalized) {
      supportedPageSize = normalized.value
      if (normalized.normalized && (parsedNum === 20 || parsedNum === 100)) {
        normalizedNotes.push(
          `每页条数已从 ${parsedNum} 归一为 ${normalized.value}`,
        )
        hadNormalizedOrDropped = true
      }
    } else {
      recordInvalidLegacyPageSize()
    }
  }

  if (rawPageSizeEntry.present) {
    tryParseLegacySize(rawPageSizeEntry)
    if (rawLimitEntry.present) hadNormalizedOrDropped = true
  } else if (rawLimitEntry.present) {
    hadNormalizedOrDropped = true
    tryParseLegacySize(rawLimitEntry)
  }

  const effectivePageSize: CallsPageSize =
    supportedPageSize ?? DEFAULT_CALLS_PAGE_SIZE

  const search = buildCallsUrlSearch({
    operation: 'image',
    channel: parsedTasks.state.channel,
    status: mappedStatus ?? 'all',
    startDate: parsedTasks.state.startDate,
    endDate: parsedTasks.state.endDate,
    page: isSafePageForSize(parsedTasks.state.page, effectivePageSize)
      ? parsedTasks.state.page
      : 1,
    ...(supportedPageSize !== undefined ? { pageSize: supportedPageSize } : {}),
  })

  const query = serializeCallsSearchQuery(search)

  const hasValidOmittedListParam =
    hasValidOmittedF4ListParam(raw, { checkStatusAll: true }) ||
    unmappedParams.length > 0

  return {
    query,
    search,
    unmappedParams,
    normalizedNotes,
    strippedSensitiveCount,
    hadNormalizedOrDropped:
      hadNormalizedOrDropped ||
      unmappedParams.length > 0 ||
      normalizedNotes.length > 0 ||
      strippedSensitiveCount > 0,
    hasAnyListParam:
      parsedTasks.hasAnyListParam ||
      unmappedParams.length > 0 ||
      rawLimitEntry.present,
    hasExplicitSupportedPageSize: Boolean(supportedPageSize),
    hasValidOmittedListParam,
  }
}

/**
 * 供 `/logs/tasks` 路由重定向直接调用的便捷入口（接受查询字符串、URLSearchParams 或对象）。
 */
export function mapLegacyImageTasksSearchToCalls(
  rawInput: string | URLSearchParams | Readonly<Record<string, unknown>>,
) {
  let rawRecord: RawQueryRecord = {}
  if (typeof rawInput === 'string') {
    const trimmed = rawInput.startsWith('?') ? rawInput.slice(1) : rawInput
    rawRecord = searchParamsToRawQuery(new URLSearchParams(trimmed))
  } else if (rawInput instanceof URLSearchParams) {
    rawRecord = searchParamsToRawQuery(rawInput)
  } else if (rawInput && typeof rawInput === 'object') {
    for (const [k, v] of Object.entries(rawInput)) {
      if (typeof v === 'string') {
        rawRecord[k] = v
      } else if (typeof v === 'number' && Number.isFinite(v)) {
        rawRecord[k] = String(v)
      } else if (Array.isArray(v)) {
        rawRecord[k] = v.map((item) => String(item))
      }
    }
  }
  return mapLegacyImageTasksQueryToLogs(rawRecord)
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
  const registry = options?.registry ?? ACTIVE_CONSOLE_NAV_REGISTRY
  const resolvedEntry = resolveRegistryPath(lookupPath, registry)

  if (resolvedEntry.status === 'pending') {
    const legacyMeta = getUnmigratedRouteMeta(lookupPath)
    return {
      ...FALLBACK_OVERVIEW,
      unmigrated: legacyMeta ?? {
        phase: 'F5',
        title: resolvedEntry.pendingTitle ?? lookupPath,
        fallback: '/',
      },
    }
  }

  if (resolvedEntry.status !== 'available') {
    const unmigrated = getUnmigratedRouteMeta(lookupPath)
    if (unmigrated) {
      return {
        ...FALLBACK_OVERVIEW,
        unmigrated,
      }
    }
    return FALLBACK_OVERVIEW
  }

  const targetCanonicalPath = resolvedEntry.canonicalPath as ConsoleAllKnownPath
  const aliasedFrom = resolvedEntry.redirectedFromAlias ? lookupPath : undefined

  if (targetCanonicalPath === '/') {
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
      normalized:
        strippedBaseOnce || trailingNormalized || hasQuery || queryIdx >= 0,
    }
  }

  if (targetCanonicalPath === '/monitor') {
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
      normalized:
        strippedBaseOnce || trailingNormalized || hasQuery || queryIdx >= 0,
    }
  }

  if (targetCanonicalPath === '/setup') {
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
      normalized:
        strippedBaseOnce || trailingNormalized || hasQuery || queryIdx >= 0,
    }
  }

  if (targetCanonicalPath === '/login') {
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
        registry,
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

  if (targetCanonicalPath === '/accounts') {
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

  if (targetCanonicalPath === '/keys') {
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

  if (targetCanonicalPath === '/proxy') {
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
      normalized:
        strippedBaseOnce || trailingNormalized || hasQuery || queryIdx >= 0,
    }
  }

  if (targetCanonicalPath === '/logs') {
    const rawQuery = rawSearch
      ? searchParamsToRawQuery(new URLSearchParams(rawSearch))
      : {}
    const shouldNormalizeLogsPageSize =
      options?.normalizeLogsPageSize ??
      options?.normalizeAccountsPageSize ??
      false

    if (resolvedEntry.legacyTasksToCallsAlias) {
      const mapped = mapLegacyImageTasksQueryToLogs(rawQuery)
      const finalQuery: Record<string, string> = { ...mapped.query }

      if (!mapped.hasExplicitSupportedPageSize) {
        if (shouldNormalizeLogsPageSize) {
          finalQuery.page_size = String(
            mapped.hasAnyListParam
              ? DEFAULT_CALLS_PAGE_SIZE
              : readCallsPageSizePreference(),
          )
        } else if (mapped.hasValidOmittedListParam) {
          // 显式仅带 `?page=1` / `?status=all` / 不可映射状态 的旧分享链：补默认 page_size=50 保留非裸列表语义
          finalQuery.page_size = String(DEFAULT_CALLS_PAGE_SIZE)
        }
      }

      const fullPath = buildFullPath('/logs', finalQuery)
      return {
        valid: true,
        name: 'logs',
        path: '/logs',
        query: finalQuery,
        fullPath,
        normalized: true,
        aliasedFrom,
        ...(mapped.unmappedParams.length > 0
          ? { unmappedParams: mapped.unmappedParams }
          : {}),
        ...(mapped.normalizedNotes.length > 0
          ? { normalizedNotes: mapped.normalizedNotes }
          : {}),
        ...(mapped.strippedSensitiveCount > 0
          ? { strippedSensitiveCount: mapped.strippedSensitiveCount }
          : {}),
      }
    }

    // 过渡态注册表（仅用于历史回溯测试）沿用旧系统日志 URL 编解码；C04 生效态统一采用调用日志白名单
    if (registry.legacyLogsSubrouteActive) {
      const parsed = parseLogsSearch(rawQuery)
      const remainingQueryWithoutPageSize = serializeLogsSearch(parsed.state, {
        pageSizeMode: 'preserve-explicit',
        includeExplicitPageSize: false,
      })
      const hasRemainingFilterOrPage =
        Object.keys(remainingQueryWithoutPageSize).length > 0
      const hasValidOmitted = hasValidOmittedF4ListParam(rawQuery, {
        checkTypeCall: true,
        checkStatusAll: true,
      })

      let nextPageSize: SystemLogsPageSize = parsed.state.pageSize
      let includeExplicitPageSize = parsed.hasExplicitPageSize

      if (!includeExplicitPageSize) {
        if (shouldNormalizeLogsPageSize) {
          nextPageSize = parsed.hasAnyListParam
            ? DEFAULT_SYSTEM_LOGS_PAGE_SIZE
            : readSystemLogsPageSizePreference()
          includeExplicitPageSize = true
        } else if (hasValidOmitted && !hasRemainingFilterOrPage) {
          nextPageSize = DEFAULT_SYSTEM_LOGS_PAGE_SIZE
          includeExplicitPageSize = true
        }
      }

      const sanitizedQuery = serializeLogsSearch(
        { ...parsed.state, pageSize: nextPageSize },
        {
          pageSizeMode: 'preserve-explicit',
          includeExplicitPageSize,
        },
      )
      const fullPath = buildFullPath('/logs', sanitizedQuery)
      const queryNormalized =
        parsed.hadNormalizedOrDropped ||
        rawSearch !== stringifyCanonicalQuery(sanitizedQuery)

      return {
        valid: true,
        name: 'logs',
        path: '/logs',
        query: sanitizedQuery,
        fullPath,
        normalized:
          strippedBaseOnce ||
          trailingNormalized ||
          queryNormalized ||
          fullPath !== raw,
      }
    }

    const parsed = parseCallsRawQuery(rawQuery)
    const nextSearch: CallsUrlSearch = { ...parsed.search }
    const hasRemainingFilterOrPage =
      nextSearch.operation !== undefined ||
      nextSearch.channel !== undefined ||
      nextSearch.line !== undefined ||
      nextSearch.status !== undefined ||
      nextSearch.http_status !== undefined ||
      nextSearch.min_duration_ms !== undefined ||
      nextSearch.start_date !== undefined ||
      nextSearch.end_date !== undefined ||
      nextSearch.page !== undefined

    if (nextSearch.page_size === undefined) {
      if (shouldNormalizeLogsPageSize) {
        nextSearch.page_size = parsed.hasAnyManagedListParam
          ? DEFAULT_CALLS_PAGE_SIZE
          : readCallsPageSizePreference()
      } else if (parsed.hasValidOmittedListParam && !hasRemainingFilterOrPage) {
        nextSearch.page_size = DEFAULT_CALLS_PAGE_SIZE
      }
    }

    const sanitizedQuery = serializeCallsSearchQuery(nextSearch)
    const fullPath = buildFullPath('/logs', sanitizedQuery)
    const queryNormalized =
      parsed.hadNormalizedOrDropped ||
      rawSearch !== stringifyCanonicalQuery(sanitizedQuery)

    return {
      valid: true,
      name: 'logs',
      path: '/logs',
      query: sanitizedQuery,
      fullPath,
      normalized:
        strippedBaseOnce ||
        trailingNormalized ||
        queryNormalized ||
        fullPath !== raw,
    }
  }

  if (targetCanonicalPath === '/logs/tasks') {
    const rawQuery = rawSearch
      ? searchParamsToRawQuery(new URLSearchParams(rawSearch))
      : {}
    const parsed = parseImageTasksSearch(rawQuery)
    const shouldNormalizeImageTasksPageSize =
      options?.normalizeImageTasksPageSize ??
      options?.normalizeAccountsPageSize ??
      false

    const remainingQueryWithoutPageSize = serializeImageTasksSearch(
      parsed.state,
      {
        pageSizeMode: 'preserve-explicit',
        includeExplicitPageSize: false,
      },
    )
    const hasRemainingFilterOrPage =
      Object.keys(remainingQueryWithoutPageSize).length > 0
    const hasValidOmitted = hasValidOmittedF4ListParam(rawQuery, {
      checkStatusAll: true,
    })

    let nextPageSize: ImageTasksPageSize = parsed.state.pageSize
    let includeExplicitPageSize = parsed.hasExplicitPageSize

    if (!includeExplicitPageSize) {
      if (shouldNormalizeImageTasksPageSize) {
        // 首次直达已登录列表：存在任意受管列表参数时采用默认 20，真正裸列表读本地偏好
        nextPageSize = parsed.hasAnyListParam
          ? DEFAULT_IMAGE_TASKS_PAGE_SIZE
          : readImageTasksPageSizePreference()
        includeExplicitPageSize = true
      } else if (hasValidOmitted && !hasRemainingFilterOrPage) {
        // 显式仅带 `?status=all` / `?channel=all` / `?page=1` 的分享链：补 `page_size=20` 保留非裸列表语义
        nextPageSize = DEFAULT_IMAGE_TASKS_PAGE_SIZE
        includeExplicitPageSize = true
      }
    }

    const sanitizedQuery = serializeImageTasksSearch(
      { ...parsed.state, pageSize: nextPageSize },
      {
        pageSizeMode: 'preserve-explicit',
        includeExplicitPageSize,
      },
    )
    const fullPath = buildFullPath('/logs/tasks', sanitizedQuery)
    const queryNormalized =
      parsed.hadNormalizedOrDropped ||
      rawSearch !== stringifyCanonicalQuery(sanitizedQuery)

    return {
      valid: true,
      name: 'image-tasks',
      path: '/logs/tasks',
      query: sanitizedQuery,
      fullPath,
      normalized:
        strippedBaseOnce ||
        trailingNormalized ||
        queryNormalized ||
        fullPath !== raw,
    }
  }

  if (targetCanonicalPath === '/gallery') {
    const rawQuery = rawSearch
      ? searchParamsToRawQuery(new URLSearchParams(rawSearch))
      : {}
    const parsed = parseGallerySearch(rawQuery)
    const shouldNormalizeGalleryPageSize =
      options?.normalizeGalleryPageSize ??
      options?.normalizeAccountsPageSize ??
      false

    const remainingQueryWithoutPageSize = serializeGallerySearch(parsed.state, {
      pageSizeMode: 'preserve-explicit',
      includeExplicitPageSize: false,
    })
    const hasRemainingFilterOrPage =
      Object.keys(remainingQueryWithoutPageSize).length > 0
    const hasValidOmitted = hasValidOmittedF4ListParam(rawQuery, {})

    let nextPageSize: GalleryPageSize = parsed.state.pageSize
    let includeExplicitPageSize = parsed.hasExplicitPageSize

    if (!includeExplicitPageSize) {
      if (shouldNormalizeGalleryPageSize) {
        // 首次直达已登录列表：存在任意受管列表参数时采用默认 24，真正裸列表读本地偏好
        nextPageSize = parsed.hasAnyListParam
          ? DEFAULT_GALLERY_PAGE_SIZE
          : readGalleryPageSizePreference()
        includeExplicitPageSize = true
      } else if (hasValidOmitted && !hasRemainingFilterOrPage) {
        // 显式仅带 `?channel=all` / `?page=1` 的分享链：补 `page_size=24` 保留非裸列表语义
        nextPageSize = DEFAULT_GALLERY_PAGE_SIZE
        includeExplicitPageSize = true
      }
    }

    const sanitizedQuery = serializeGallerySearch(
      { ...parsed.state, pageSize: nextPageSize },
      {
        pageSizeMode: 'preserve-explicit',
        includeExplicitPageSize,
      },
    )
    const fullPath = buildFullPath('/gallery', sanitizedQuery)
    const queryNormalized =
      parsed.hadNormalizedOrDropped ||
      rawSearch !== stringifyCanonicalQuery(sanitizedQuery)

    return {
      valid: true,
      name: 'gallery',
      path: '/gallery',
      query: sanitizedQuery,
      fullPath,
      normalized:
        strippedBaseOnce ||
        trailingNormalized ||
        queryNormalized ||
        fullPath !== raw,
    }
  }

  if (targetCanonicalPath === '/task-logs') {
    const rawQuery = rawSearch
      ? searchParamsToRawQuery(new URLSearchParams(rawSearch))
      : {}
    const parsed = parseTaskLogsRawQuery(rawQuery)
    const nextSearch: TaskLogsUrlSearch = { ...parsed.search }

    const hasRemainingFilterOrPage =
      nextSearch.module !== undefined ||
      nextSearch.status !== undefined ||
      nextSearch.actor_type !== undefined ||
      nextSearch.start_date !== undefined ||
      nextSearch.end_date !== undefined ||
      nextSearch.page !== undefined
    const shouldNormalizeTaskLogsPageSize =
      options?.normalizeTaskLogsPageSize ??
      options?.normalizeAccountsPageSize ??
      false

    if (nextSearch.page_size === undefined) {
      if (shouldNormalizeTaskLogsPageSize) {
        nextSearch.page_size = parsed.hasAnyManagedListParam
          ? DEFAULT_TASK_LOGS_PAGE_SIZE
          : readTaskLogsPageSizePreference()
      } else if (parsed.hasValidOmittedListParam && !hasRemainingFilterOrPage) {
        nextSearch.page_size = DEFAULT_TASK_LOGS_PAGE_SIZE
      }
    }

    const sanitizedQuery = serializeTaskLogsSearchQuery(nextSearch)
    const fullPath = buildFullPath('/task-logs', sanitizedQuery)
    const queryNormalized =
      parsed.hadNormalizedOrDropped ||
      rawSearch !== stringifyCanonicalQuery(sanitizedQuery)

    return {
      valid: true,
      name: 'operations',
      path: '/task-logs',
      query: sanitizedQuery,
      fullPath,
      normalized:
        strippedBaseOnce ||
        trailingNormalized ||
        queryNormalized ||
        fullPath !== raw,
    }
  }

  if (targetCanonicalPath === '/debug') {
    const rawQuery = rawSearch
      ? searchParamsToRawQuery(new URLSearchParams(rawSearch))
      : {}
    const hasQuery = Object.keys(rawQuery).length > 0
    return {
      valid: true,
      name: 'debug',
      path: '/debug',
      query: {},
      fullPath: '/debug',
      normalized:
        strippedBaseOnce || trailingNormalized || hasQuery || queryIdx >= 0,
    }
  }

  if (targetCanonicalPath === '/storage') {
    const rawQuery = rawSearch
      ? searchParamsToRawQuery(new URLSearchParams(rawSearch))
      : {}
    const hasQuery = Object.keys(rawQuery).length > 0
    return {
      valid: true,
      name: 'storage',
      path: '/storage',
      query: {},
      fullPath: '/storage',
      normalized:
        strippedBaseOnce ||
        trailingNormalized ||
        resolvedEntry.redirectedFromAlias ||
        hasQuery ||
        queryIdx >= 0,
      ...(aliasedFrom ? { aliasedFrom } : {}),
    }
  }

  if (targetCanonicalPath === '/storage/sync') {
    const rawQuery = rawSearch
      ? searchParamsToRawQuery(new URLSearchParams(rawSearch))
      : {}
    const parsed = parseStorageSyncRawQuery(rawQuery)
    const nextSearch: StorageSyncUrlSearch = { ...parsed.search }

    const hasRemainingFilterOrPage =
      nextSearch.status !== undefined ||
      nextSearch.node_id !== undefined ||
      nextSearch.source_kind !== undefined ||
      nextSearch.page !== undefined
    const shouldNormalizeStorageSyncPageSize =
      options?.normalizeStorageSyncPageSize ??
      options?.normalizeAccountsPageSize ??
      false

    if (nextSearch.page_size === undefined) {
      if (shouldNormalizeStorageSyncPageSize) {
        nextSearch.page_size = parsed.hasAnyManagedListParam
          ? DEFAULT_STORAGE_SYNC_JOBS_PAGE_SIZE
          : readStorageSyncJobsPageSizePreference()
      } else if (parsed.hasValidOmittedListParam && !hasRemainingFilterOrPage) {
        nextSearch.page_size = DEFAULT_STORAGE_SYNC_JOBS_PAGE_SIZE
      }
    }

    const sanitizedQuery = serializeStorageSyncSearchQuery(nextSearch)
    const fullPath = buildFullPath('/storage/sync', sanitizedQuery)
    const queryNormalized =
      parsed.hadNormalizedOrDropped ||
      rawSearch !== stringifyCanonicalQuery(sanitizedQuery)

    return {
      valid: true,
      name: 'storage',
      path: '/storage/sync',
      query: sanitizedQuery,
      fullPath,
      normalized:
        strippedBaseOnce ||
        trailingNormalized ||
        queryNormalized ||
        fullPath !== raw,
    }
  }

  if (targetCanonicalPath === '/storage/maintenance') {
    const rawQuery = rawSearch
      ? searchParamsToRawQuery(new URLSearchParams(rawSearch))
      : {}
    const hasQuery = Object.keys(rawQuery).length > 0
    return {
      valid: true,
      name: 'storage',
      path: '/storage/maintenance',
      query: {},
      fullPath: '/storage/maintenance',
      normalized:
        strippedBaseOnce || trailingNormalized || hasQuery || queryIdx >= 0,
    }
  }

  // 后续 C03/C05/C06/C07/C08 开放的已注册路由与别名（如 /task-logs、/storage/*、/settings/*、/backups、/docs）
  const rawQuery = rawSearch
    ? searchParamsToRawQuery(new URLSearchParams(rawSearch))
    : {}
  const hasQuery = Object.keys(rawQuery).length > 0
  return {
    valid: true,
    name: resolvedEntry.pageId ?? 'overview',
    path: targetCanonicalPath,
    query: {},
    fullPath: targetCanonicalPath,
    normalized:
      strippedBaseOnce ||
      trailingNormalized ||
      resolvedEntry.redirectedFromAlias ||
      hasQuery ||
      queryIdx >= 0,
    ...(aliasedFrom ? { aliasedFrom } : {}),
  }
}

/**
 * 登录安全回跳白名单：
 * 仅允许受控内部业务路由 `/`、`/monitor`、`/accounts`、`/keys`、`/proxy`、`/logs`、`/logs/tasks`、`/gallery`、`/debug`
 * （列表路由仅放行白名单查询参数，`/monitor`、`/proxy`、`/debug` 零查询参数），
 * 剥离所有敏感（`task_id`/`resolution_token`/`search`/`tag`/`prompt`/`key` 等）、重复与未知参数，
 * 拒绝 `/setup`、`/login`、后端保留命名空间、未迁旧路由、外部链接、协议相对路径、点段穿越、编码分隔符与重复基址前缀。
 */
export function sanitizeRedirectTarget(
  raw: string | null | undefined,
  basePath = getRouterBasePath(),
  registry?: ConsoleNavRegistry,
): string {
  return safeTarget(raw, {
    allowPublicRoutes: false,
    basePath,
    registry,
  }).fullPath
}

export type TrustedRouterDestination =
  | { readonly to: '/' }
  | { readonly to: '/monitor' }
  | { readonly to: '/accounts'; readonly search: AccountsUrlSearch }
  | { readonly to: '/keys'; readonly search: KeysUrlSearch }
  | { readonly to: '/proxy' }
  | { readonly to: '/logs'; readonly search: CallsUrlSearch }
  | { readonly to: '/logs/tasks'; readonly search: ImageTasksUrlSearch }
  | { readonly to: '/task-logs'; readonly search: TaskLogsUrlSearch }
  | { readonly to: '/gallery'; readonly search: GalleryUrlSearch }
  | { readonly to: '/storage' }
  | { readonly to: '/storage/sync'; readonly search: StorageSyncUrlSearch }
  | { readonly to: '/storage/maintenance' }
  | { readonly to: '/debug' }
  | { readonly to: '/settings/basic' }
  | { readonly to: '/settings/channels/chatgpt' }
  | { readonly to: '/settings/channels/vivify' }
  | { readonly to: '/settings/channels/igly' }
  | { readonly to: '/settings/api-docs' }
  | { readonly to: '/settings/image-errors' }
  | { readonly to: '/settings/security' }
  | { readonly to: '/backups' }
  | { readonly to: '/docs' }

/**
 * 集中式可信路由目标解析器：
 * 将任意原始回跳字符串经 `sanitizeRedirectTarget` 与白名单查询解析为强类型路由目标，
 * 供根路由启动重试、登录页回跳与各路由统一复用，杜绝重复 `new URL(...)` 分支。
 */
export function resolveTrustedRouterTarget(
  rawTarget: string | null | undefined,
  basePath = getRouterBasePath(),
  registry?: ConsoleNavRegistry,
): TrustedRouterDestination {
  const safe = sanitizeRedirectTarget(rawTarget, basePath, registry)
  const resolved = safeTarget(safe, {
    allowPublicRoutes: false,
    basePath: null,
    registry,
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
  if (resolved.path === '/logs') {
    return {
      to: '/logs',
      search: parseCallsUrlSearch(resolved.query),
    }
  }
  if (resolved.path === '/logs/tasks') {
    return {
      to: '/logs/tasks',
      search: parseImageTasksUrlSearch(resolved.query),
    }
  }
  if (resolved.path === '/task-logs') {
    return {
      to: '/task-logs',
      search: parseTaskLogsUrlSearch(resolved.query),
    }
  }
  if (resolved.path === '/gallery') {
    return {
      to: '/gallery',
      search: parseGalleryUrlSearch(resolved.query),
    }
  }
  if (resolved.path === '/storage') {
    return { to: '/storage' }
  }
  if (resolved.path === '/storage/sync') {
    return {
      to: '/storage/sync',
      search: parseStorageSyncUrlSearch(resolved.query),
    }
  }
  if (resolved.path === '/storage/maintenance') {
    return { to: '/storage/maintenance' }
  }
  if (resolved.path === '/debug') {
    return { to: '/debug' }
  }
  if (resolved.path === '/settings/basic') {
    return { to: '/settings/basic' }
  }
  if (resolved.path === '/settings/channels/chatgpt') {
    return { to: '/settings/channels/chatgpt' }
  }
  if (resolved.path === '/settings/channels/vivify') {
    return { to: '/settings/channels/vivify' }
  }
  if (resolved.path === '/settings/channels/igly') {
    return { to: '/settings/channels/igly' }
  }
  if (resolved.path === '/settings/api-docs') {
    return { to: '/settings/api-docs' }
  }
  if (resolved.path === '/settings/image-errors') {
    return { to: '/settings/image-errors' }
  }
  if (resolved.path === '/settings/security') {
    return { to: '/settings/security' }
  }
  if (resolved.path === '/backups') {
    return { to: '/backups' }
  }
  if (resolved.path === '/docs') {
    return { to: '/docs' }
  }
  return { to: '/' }
}

/**
 * 控制台主导航点击目标转换器：将侧栏路径统一映射为强类型导航目标（列表页携带空 search 触发默认偏好补齐）。
 */
export function resolveConsoleNavDestination(
  to: ConsoleAllKnownPath,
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
    case '/logs':
      return { to: '/logs', search: {} }
    case '/logs/tasks':
      return ACTIVE_CONSOLE_NAV_REGISTRY.legacyLogsSubrouteActive
        ? { to: '/logs/tasks', search: {} }
        : { to: '/logs', search: { operation: 'image' } }
    case '/task-logs':
      return { to: '/task-logs', search: {} }
    case '/gallery':
      return { to: '/gallery', search: {} }
    case '/storage':
    case '/settings/storage':
      return { to: '/storage' }
    case '/storage/sync':
      return { to: '/storage/sync', search: {} }
    case '/storage/maintenance':
      return { to: '/storage/maintenance' }
    case '/debug':
      return { to: '/debug' }
    case '/settings':
    case '/settings/basic':
      return { to: '/settings/basic' }
    case '/settings/channels/chatgpt':
      return { to: '/settings/channels/chatgpt' }
    case '/settings/channels/vivify':
      return { to: '/settings/channels/vivify' }
    case '/settings/channels/igly':
      return { to: '/settings/channels/igly' }
    case '/settings/api-docs':
      return { to: '/settings/api-docs' }
    case '/settings/image-errors':
      return { to: '/settings/image-errors' }
    case '/settings/security':
      return { to: '/settings/security' }
    case '/backups':
    case '/settings/backup':
      return { to: '/backups' }
    case '/docs':
      return { to: '/docs' }
    default:
      return { to: '/' }
  }
}

/**
 * 解析根入口旧 Hash 书签（`#/...`），仅解析 hash 内部路径与查询，绝不合并外层 query。
 * 支持 F4 全部 11 条已迁路由（`/setup`、`/login`、`/`、`/monitor`、`/accounts`、`/keys`、`/proxy`、`/logs`、`/logs/tasks`、`/gallery`、`/debug`）；
 * 未迁旧路由（F5）与非法路径安全落回 `/`。
 */
export function parseLegacyHashTarget(
  rawHash: string,
  options?: Pick<
    SafeTargetOptions,
    | 'redirectBasePath'
    | 'normalizeAccountsPageSize'
    | 'normalizeKeysPageSize'
    | 'normalizeLogsPageSize'
    | 'normalizeImageTasksPageSize'
    | 'normalizeGalleryPageSize'
    | 'normalizeTaskLogsPageSize'
    | 'normalizeStorageSyncPageSize'
    | 'registry'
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
    normalizeLogsPageSize: options?.normalizeLogsPageSize,
    normalizeImageTasksPageSize: options?.normalizeImageTasksPageSize,
    normalizeGalleryPageSize: options?.normalizeGalleryPageSize,
    normalizeTaskLogsPageSize: options?.normalizeTaskLogsPageSize,
    normalizeStorageSyncPageSize: options?.normalizeStorageSyncPageSize,
    registry: options?.registry,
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
  registry?: ConsoleNavRegistry,
): LoginUrlSearch {
  if (!raw || typeof raw !== 'object') return {}
  const redirectVal = raw.redirect
  if (typeof redirectVal !== 'string' || !redirectVal) return {}
  const safe = sanitizeRedirectTarget(redirectVal, basePath, registry)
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
  normalizeLogsPageSize?: boolean
  normalizeImageTasksPageSize?: boolean
  normalizeGalleryPageSize?: boolean
  normalizeTaskLogsPageSize?: boolean
  normalizeStorageSyncPageSize?: boolean
  registry?: ConsoleNavRegistry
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
 * 3. 普通无害锚点 `#section-1` 仅在非公共已迁页保留，`/setup`、`/login` 与回落页一律剥离 hash；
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
        normalizeLogsPageSize: input.normalizeLogsPageSize,
        normalizeImageTasksPageSize: input.normalizeImageTasksPageSize,
        normalizeGalleryPageSize: input.normalizeGalleryPageSize,
        normalizeTaskLogsPageSize: input.normalizeTaskLogsPageSize,
        normalizeStorageSyncPageSize: input.normalizeStorageSyncPageSize,
        registry: input.registry,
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
      normalizeLogsPageSize: input.normalizeLogsPageSize,
      normalizeImageTasksPageSize: input.normalizeImageTasksPageSize,
      normalizeGalleryPageSize: input.normalizeGalleryPageSize,
      normalizeTaskLogsPageSize: input.normalizeTaskLogsPageSize,
      normalizeStorageSyncPageSize: input.normalizeStorageSyncPageSize,
      registry: input.registry,
    })

    // 仅非公共已迁页允许保留无害普通锚点；`/setup`、`/login` 与回落页严禁保留任何 hash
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
  /** 是否允许在首次进入裸 `/logs` 时按本地偏好补齐 `page_size`（缺省沿用 `normalizeAccountsPageSize`） */
  normalizeLogsPageSize?: boolean
  /** 是否允许在首次进入裸 `/logs/tasks` 时按本地偏好补齐 `page_size`（缺省沿用 `normalizeAccountsPageSize`） */
  normalizeImageTasksPageSize?: boolean
  /** 是否允许在首次进入裸 `/gallery` 时按本地偏好补齐 `page_size`（缺省沿用 `normalizeAccountsPageSize`） */
  normalizeGalleryPageSize?: boolean
  /** 是否允许在首次进入裸 `/task-logs` 时按本地偏好补齐 `page_size`（缺省沿用 `normalizeAccountsPageSize`） */
  normalizeTaskLogsPageSize?: boolean
  /** 是否允许在首次进入裸 `/storage/sync` 时按本地偏好补齐 `page_size`（缺省沿用 `normalizeAccountsPageSize`） */
  normalizeStorageSyncPageSize?: boolean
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
    normalizeLogsPageSize: options?.normalizeLogsPageSize,
    normalizeImageTasksPageSize: options?.normalizeImageTasksPageSize,
    normalizeGalleryPageSize: options?.normalizeGalleryPageSize,
    normalizeTaskLogsPageSize: options?.normalizeTaskLogsPageSize,
    normalizeStorageSyncPageSize: options?.normalizeStorageSyncPageSize,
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
 * - `/setup`、`/monitor`、`/proxy`、`/debug`：剥离全部 query（`/setup` 同时剥离 hash）；
 * - `/login`：仅保留经 `sanitizeRedirectTarget` 清洗的非根 `redirect`，剥离其余参数与 hash；
 * - `/accounts`、`/keys`、`/logs`、`/logs/tasks`、`/gallery`：仅保留各自白名单参数，丢弃重复歧义与敏感参数
 *   （`task_id`/`resolution_token`/`search`/`tag`/`prompt`/`key` 等），并在仅带合法省略默认列表参数时补齐默认 `page_size`；
 * - 未知或未迁旧路由（F5）：安全规范为挂载基址下的 `/`。
 */
export function sanitizeLocationHref(
  rawHref: string,
  basePath = getRouterBasePath(),
  options?: {
    normalizeAccountsPageSize?: boolean
    normalizeKeysPageSize?: boolean
    normalizeLogsPageSize?: boolean
    normalizeImageTasksPageSize?: boolean
    normalizeGalleryPageSize?: boolean
    normalizeTaskLogsPageSize?: boolean
    normalizeStorageSyncPageSize?: boolean
    registry?: ConsoleNavRegistry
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
    normalizeLogsPageSize: options?.normalizeLogsPageSize,
    normalizeImageTasksPageSize: options?.normalizeImageTasksPageSize,
    normalizeGalleryPageSize: options?.normalizeGalleryPageSize,
    normalizeTaskLogsPageSize: options?.normalizeTaskLogsPageSize,
    normalizeStorageSyncPageSize: options?.normalizeStorageSyncPageSize,
    registry: options?.registry,
  }).targetUrl
}
