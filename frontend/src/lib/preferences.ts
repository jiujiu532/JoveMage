/**
 * 控制台偏好读写层：
 * - 演示模式写入 `jm-f0:*`，真实候选模式写入 `jm-console:*`，互相隔离且绝不改写原 Vue 控制台的存储键；
 * - 读取时按「当前模式键 → 历史兼容键（只读）」回退，用于验证历史偏好兼容而不破坏原值。
 */

const PREVIEW_PREFIX = __DEMO_MODE__ ? 'jm-f0:' : 'jm-console:'

export type ThemeMode = 'dark' | 'light' | 'system'
export type AccountsViewMode = 'compact' | 'cards'
export type CardDensity = 'single' | 'double'
export type AccountsPageSize = 20 | 50 | 100
export type KeysPageSize = 10 | 20 | 50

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
