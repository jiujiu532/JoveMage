/**
 * 控制台偏好读写层：
 * - 统一写入 `jm-console:*` 命名空间，绝不改写原 Vue 控制台的存储键；
 * - 读取时按「当前前缀键 → 历史兼容键（只读）」回退，用于平滑兼容既有用户偏好而不破坏原值。
 */

const PREVIEW_PREFIX = 'jm-console:'

export type ThemeMode = 'dark' | 'light' | 'system'
export type AccountsViewMode = 'compact' | 'cards'
export type CardDensity = 'single' | 'double'
export type AccountsPageSize = 20 | 50 | 100
export type KeysPageSize = 10 | 20 | 50
export type SystemLogsPageSize = 20 | 50 | 100 | 200 | 500
export type RuntimeLogsLimit = 100 | 300 | 500 | 1000 | 2000
export type ImageTasksPageSize = 20 | 50 | 100 | 200 | 500
export type GalleryPageSize = 24 | 48 | 96
export type PendingVerificationsPageSize = 20 | 50 | 100 | 200 | 500
export type TaskLogsPageSize = 50 | 200 | 500
export type CallsPageSize = 50 | 200 | 500
export type StorageSyncJobsPageSize = 50 | 100 | 200

export interface ResolvedAccountsViewPref {
  view: AccountsViewMode
  cardDensity: CardDensity
  /** 记录来源是否来自历史 single/double，供验证不自动改写 */
  rawValue: string | null
}

function safeGetStorage(key: string): string | null {
  try {
    return window.localStorage.getItem(key)
  } catch {
    return null
  }
}

function safeSetStorage(key: string, value: string): void {
  try {
    window.localStorage.setItem(key, value)
  } catch {
    // 隐私模式或存储受限时静默忽略
  }
}

function readCompatPref(legacyKey: string): string | null {
  const previewVal = safeGetStorage(`${PREVIEW_PREFIX}${legacyKey}`)
  if (previewVal !== null) return previewVal
  return safeGetStorage(legacyKey)
}

function writePreviewPref(legacyKey: string, value: string): void {
  safeSetStorage(`${PREVIEW_PREFIX}${legacyKey}`, value)
}

export function normalizeThemeMode(raw: string | null | undefined): ThemeMode {
  if (!raw) return 'dark'
  if (raw === 'mono-dark' || raw === 'dark') return 'dark'
  if (raw === 'light') return 'light'
  if (raw === 'system') return 'system'
  return 'dark'
}

export function readThemePreference(): ThemeMode {
  return normalizeThemeMode(readCompatPref('theme-mode'))
}

export function writeThemePreference(mode: ThemeMode): void {
  writePreviewPref('theme-mode', mode)
}

export function readSidebarCollapsedPreference(): boolean {
  const raw = readCompatPref('sidebar-collapsed')
  return raw === 'true' || raw === '1'
}

export function writeSidebarCollapsedPreference(collapsed: boolean): void {
  writePreviewPref('sidebar-collapsed', collapsed ? 'true' : 'false')
}

export function parseAccountsViewPreference(
  raw: string | null | undefined,
): ResolvedAccountsViewPref {
  if (raw === 'single') {
    return { view: 'cards', cardDensity: 'single', rawValue: raw }
  }
  if (raw === 'double') {
    return { view: 'cards', cardDensity: 'double', rawValue: raw }
  }
  if (raw === 'cards') {
    return { view: 'cards', cardDensity: 'double', rawValue: raw }
  }
  if (raw === 'list' || raw === 'compact') {
    return { view: 'compact', cardDensity: 'double', rawValue: raw }
  }
  return { view: 'compact', cardDensity: 'double', rawValue: raw ?? null }
}

export function readAccountsViewPreference(): ResolvedAccountsViewPref {
  return parseAccountsViewPreference(readCompatPref('accounts-view-mode'))
}

export function writeAccountsViewPreference(view: AccountsViewMode): void {
  writePreviewPref('accounts-view-mode', view)
}

export const ALLOWED_ACCOUNT_PAGE_SIZES: readonly AccountsPageSize[] = [
  20, 50, 100,
] as const

export function parseAccountsPageSize(
  raw: string | number | null | undefined,
): AccountsPageSize | null {
  const num = typeof raw === 'number' ? raw : Number(raw)
  if (num === 20 || num === 50 || num === 100) return num
  return null
}

export function readAccountsPageSizePreference(): AccountsPageSize {
  return parseAccountsPageSize(readCompatPref('accounts-page-size')) ?? 20
}

export function writeAccountsPageSizePreference(size: AccountsPageSize): void {
  writePreviewPref('accounts-page-size', String(size))
}

export const ALLOWED_KEYS_PAGE_SIZES: readonly KeysPageSize[] = [
  10, 20, 50,
] as const

export const DEFAULT_KEYS_PAGE_SIZE: KeysPageSize = 10

export function parseKeysPageSize(
  raw: string | number | null | undefined,
): KeysPageSize | null {
  if (typeof raw === 'number') {
    if (raw === 10 || raw === 20 || raw === 50) return raw
    return null
  }
  if (typeof raw === 'string') {
    if (raw === '10') return 10
    if (raw === '20') return 20
    if (raw === '50') return 50
    return null
  }
  return null
}

export function readKeysPageSizePreference(): KeysPageSize {
  return (
    parseKeysPageSize(readCompatPref('keys-page-size')) ??
    DEFAULT_KEYS_PAGE_SIZE
  )
}

export function writeKeysPageSizePreference(size: KeysPageSize): void {
  writePreviewPref('keys-page-size', String(size))
}

export const DEFAULT_MONITOR_REFRESH_INTERVAL_SECS = 5
export const MIN_MONITOR_REFRESH_INTERVAL_SECS = 1
export const MAX_MONITOR_REFRESH_INTERVAL_SECS = 300

const LEGACY_MONITOR_REFRESH_INTERVAL_KEY =
  'jovemage_monitor_refresh_interval_secs'

export function parseMonitorRefreshInterval(
  raw: string | number | null | undefined,
): number {
  if (raw === null || raw === undefined) {
    return DEFAULT_MONITOR_REFRESH_INTERVAL_SECS
  }
  if (typeof raw === 'string' && raw.trim() === '') {
    return DEFAULT_MONITOR_REFRESH_INTERVAL_SECS
  }
  const num = typeof raw === 'number' ? raw : Number(raw.trim())
  if (!Number.isFinite(num)) {
    return DEFAULT_MONITOR_REFRESH_INTERVAL_SECS
  }
  const rounded = Math.round(num)
  return Math.min(
    MAX_MONITOR_REFRESH_INTERVAL_SECS,
    Math.max(MIN_MONITOR_REFRESH_INTERVAL_SECS, rounded),
  )
}

export function readMonitorRefreshIntervalPreference(): number {
  const previewVal = safeGetStorage(
    `${PREVIEW_PREFIX}monitor-refresh-interval-secs`,
  )
  if (previewVal !== null) {
    return parseMonitorRefreshInterval(previewVal)
  }
  const legacyVal = safeGetStorage(LEGACY_MONITOR_REFRESH_INTERVAL_KEY)
  if (legacyVal !== null) {
    return parseMonitorRefreshInterval(legacyVal)
  }
  return DEFAULT_MONITOR_REFRESH_INTERVAL_SECS
}

export function writeMonitorRefreshIntervalPreference(secs: number): void {
  writePreviewPref(
    'monitor-refresh-interval-secs',
    String(parseMonitorRefreshInterval(secs)),
  )
}

function parseStrictAllowedNumber<T extends number>(
  raw: string | number | null | undefined,
  allowed: readonly T[],
): T | null {
  if (typeof raw === 'number') {
    return Number.isSafeInteger(raw) && allowed.includes(raw as T)
      ? (raw as T)
      : null
  }
  if (typeof raw === 'string') {
    if (!/^[1-9]\d*$/.test(raw)) return null
    const num = Number(raw)
    return Number.isSafeInteger(num) && allowed.includes(num as T)
      ? (num as T)
      : null
  }
  return null
}

// ---------------------------------------------------------------------------
// F4 独立偏好（系统日志页长 / 运行日志窗口上限 / 图片任务页长 / 图库页长 / 待核验页长）
// ---------------------------------------------------------------------------

export const ALLOWED_SYSTEM_LOGS_PAGE_SIZES: readonly SystemLogsPageSize[] = [
  20, 50, 100, 200, 500,
] as const
export const DEFAULT_SYSTEM_LOGS_PAGE_SIZE: SystemLogsPageSize = 20

export function parseSystemLogsPageSize(
  raw: string | number | null | undefined,
): SystemLogsPageSize | null {
  return parseStrictAllowedNumber(raw, ALLOWED_SYSTEM_LOGS_PAGE_SIZES)
}

export function readSystemLogsPageSizePreference(): SystemLogsPageSize {
  return (
    parseSystemLogsPageSize(readCompatPref('system-log-limit')) ??
    DEFAULT_SYSTEM_LOGS_PAGE_SIZE
  )
}

export function writeSystemLogsPageSizePreference(
  size: SystemLogsPageSize,
): void {
  writePreviewPref('system-log-limit', String(size))
}

export const ALLOWED_RUNTIME_LOGS_LIMITS: readonly RuntimeLogsLimit[] = [
  100, 300, 500, 1000, 2000,
] as const
export const DEFAULT_RUNTIME_LOGS_LIMIT: RuntimeLogsLimit = 500

export function parseRuntimeLogsLimit(
  raw: string | number | null | undefined,
): RuntimeLogsLimit | null {
  return parseStrictAllowedNumber(raw, ALLOWED_RUNTIME_LOGS_LIMITS)
}

export function readRuntimeLogsLimitPreference(): RuntimeLogsLimit {
  return (
    parseRuntimeLogsLimit(readCompatPref('runtime-log-limit')) ??
    DEFAULT_RUNTIME_LOGS_LIMIT
  )
}

export function writeRuntimeLogsLimitPreference(limit: RuntimeLogsLimit): void {
  writePreviewPref('runtime-log-limit', String(limit))
}

export const ALLOWED_IMAGE_TASKS_PAGE_SIZES: readonly ImageTasksPageSize[] = [
  20, 50, 100, 200, 500,
] as const
export const DEFAULT_IMAGE_TASKS_PAGE_SIZE: ImageTasksPageSize = 20

export function parseImageTasksPageSize(
  raw: string | number | null | undefined,
): ImageTasksPageSize | null {
  return parseStrictAllowedNumber(raw, ALLOWED_IMAGE_TASKS_PAGE_SIZES)
}

export function readImageTasksPageSizePreference(): ImageTasksPageSize {
  return (
    parseImageTasksPageSize(readCompatPref('image-tasks-page-size')) ??
    DEFAULT_IMAGE_TASKS_PAGE_SIZE
  )
}

export function writeImageTasksPageSizePreference(
  size: ImageTasksPageSize,
): void {
  writePreviewPref('image-tasks-page-size', String(size))
}

export const ALLOWED_GALLERY_PAGE_SIZES: readonly GalleryPageSize[] = [
  24, 48, 96,
] as const
export const DEFAULT_GALLERY_PAGE_SIZE: GalleryPageSize = 24

export function parseGalleryPageSize(
  raw: string | number | null | undefined,
): GalleryPageSize | null {
  return parseStrictAllowedNumber(raw, ALLOWED_GALLERY_PAGE_SIZES)
}

export function readGalleryPageSizePreference(): GalleryPageSize {
  return (
    parseGalleryPageSize(readCompatPref('gallery-page-size')) ??
    DEFAULT_GALLERY_PAGE_SIZE
  )
}

export function writeGalleryPageSizePreference(size: GalleryPageSize): void {
  writePreviewPref('gallery-page-size', String(size))
}

export const ALLOWED_PENDING_VERIFICATIONS_PAGE_SIZES: readonly PendingVerificationsPageSize[] =
  [20, 50, 100, 200, 500] as const
export const DEFAULT_PENDING_VERIFICATIONS_PAGE_SIZE: PendingVerificationsPageSize = 50

export function parsePendingVerificationsPageSize(
  raw: string | number | null | undefined,
): PendingVerificationsPageSize | null {
  return parseStrictAllowedNumber(raw, ALLOWED_PENDING_VERIFICATIONS_PAGE_SIZES)
}

export function readPendingVerificationsPageSizePreference(): PendingVerificationsPageSize {
  return (
    parsePendingVerificationsPageSize(
      readCompatPref('pending-verifications-page-size'),
    ) ?? DEFAULT_PENDING_VERIFICATIONS_PAGE_SIZE
  )
}

export function writePendingVerificationsPageSizePreference(
  size: PendingVerificationsPageSize,
): void {
  writePreviewPref('pending-verifications-page-size', String(size))
}

// ---------------------------------------------------------------------------
// C03 任务日志独立页长偏好（严格遵循 DawmUI v4.4 50 / 200 / 500 页长规范）
// ---------------------------------------------------------------------------

export const ALLOWED_TASK_LOGS_PAGE_SIZES: readonly TaskLogsPageSize[] = [
  50, 200, 500,
] as const
export const DEFAULT_TASK_LOGS_PAGE_SIZE: TaskLogsPageSize = 50

export function parseTaskLogsPageSize(
  raw: string | number | null | undefined,
): TaskLogsPageSize | null {
  return parseStrictAllowedNumber(raw, ALLOWED_TASK_LOGS_PAGE_SIZES)
}

export function readTaskLogsPageSizePreference(): TaskLogsPageSize {
  return (
    parseTaskLogsPageSize(readCompatPref('task-logs-page-size')) ??
    DEFAULT_TASK_LOGS_PAGE_SIZE
  )
}

export function writeTaskLogsPageSizePreference(size: TaskLogsPageSize): void {
  writePreviewPref('task-logs-page-size', String(size))
}

// ---------------------------------------------------------------------------
// C04 调用日志独立页长偏好（严格遵循 DawmUI v4.4 50 / 200 / 500 页长规范，
// 只读兼容旧 system-log-limit 并把 20 -> 50、100 -> 200 温和归一）
// ---------------------------------------------------------------------------

export const ALLOWED_CALLS_PAGE_SIZES: readonly CallsPageSize[] = [
  50, 200, 500,
] as const
export const DEFAULT_CALLS_PAGE_SIZE: CallsPageSize = 50

export function parseCallsPageSize(
  raw: string | number | null | undefined,
): CallsPageSize | null {
  return parseStrictAllowedNumber(raw, ALLOWED_CALLS_PAGE_SIZES)
}

/**
 * 兼容旧系统日志/图片任务合法页长（20 / 50 / 100 / 200 / 500）并归一至 50 / 200 / 500。
 */
export function normalizeLegacyCallsPageSize(
  raw: string | number | null | undefined,
): { value: CallsPageSize; normalized: boolean } | null {
  const direct = parseCallsPageSize(raw)
  if (direct !== null) {
    return { value: direct, normalized: false }
  }
  const num =
    typeof raw === 'number'
      ? Number.isSafeInteger(raw)
        ? raw
        : NaN
      : typeof raw === 'string' && /^[1-9]\d*$/.test(raw)
        ? Number(raw)
        : NaN
  if (num === 20) return { value: 50, normalized: true }
  if (num === 100) return { value: 200, normalized: true }
  return null
}

export function readCallsPageSizePreference(): CallsPageSize {
  const direct = parseCallsPageSize(readCompatPref('calls-page-size'))
  if (direct !== null) return direct
  const legacy = normalizeLegacyCallsPageSize(readCompatPref('system-log-limit'))
  if (legacy !== null) return legacy.value
  return DEFAULT_CALLS_PAGE_SIZE
}

export function writeCallsPageSizePreference(size: CallsPageSize): void {
  writePreviewPref('calls-page-size', String(size))
}

// ---------------------------------------------------------------------------
// C05 存储同步队列独立页长偏好（50 / 100 / 200，突破旧 50 条截断）
// ---------------------------------------------------------------------------

export const ALLOWED_STORAGE_SYNC_JOBS_PAGE_SIZES: readonly StorageSyncJobsPageSize[] =
  [50, 100, 200] as const
export const DEFAULT_STORAGE_SYNC_JOBS_PAGE_SIZE: StorageSyncJobsPageSize = 50

export function parseStorageSyncJobsPageSize(
  raw: string | number | null | undefined,
): StorageSyncJobsPageSize | null {
  return parseStrictAllowedNumber(raw, ALLOWED_STORAGE_SYNC_JOBS_PAGE_SIZES)
}

export function readStorageSyncJobsPageSizePreference(): StorageSyncJobsPageSize {
  return (
    parseStorageSyncJobsPageSize(readCompatPref('storage-sync-jobs-page-size')) ??
    DEFAULT_STORAGE_SYNC_JOBS_PAGE_SIZE
  )
}

export function writeStorageSyncJobsPageSizePreference(
  size: StorageSyncJobsPageSize,
): void {
  writePreviewPref('storage-sync-jobs-page-size', String(size))
}
