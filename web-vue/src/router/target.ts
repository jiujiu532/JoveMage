/**
 * 安全站内目标解析、登录回跳校验、旧 Hash 书签迁移与启动前 History 预清洗。
 *
 * 纯函数核心不依赖 Vue Router 实例，确保在 `createWebHistory()` 调用前即完成地址与 `history.state` 清洗。
 */

import {
  isReservedBackendPath,
  joinMountBase,
  normalizeMountBase,
  stripMountBase,
} from '../lib/runtimePaths.ts'
import {
  getPageByName,
  getPageBySettingsTab,
  PAGE_BY_PATH,
  PATH_ALIASES,
  type AppRouteName,
  type PageDefinition,
  type SettingsTabId,
} from './pages.ts'
import {
  isRawQueryIdentical,
  parseListQuery,
  searchParamsToRawQuery,
  serializeListQuery,
  stringifyCanonicalQuery,
  type AccountsListQueryState,
  type GalleryListQueryState,
  type ImageTasksListQueryState,
  type KeysListQueryState,
  type LogsListQueryState,
  type RawQueryRecord,
} from './query.ts'

const CONTROL_CHAR_RE = /[\u0000-\u001F\u007F]/
const ENCODED_DANGEROUS_PATH_RE = /%(?:2f|5c|2e|0[0-9a-f]|1[0-9a-f]|7f)/i
const URL_SCHEME_RE = /^[a-z][a-z0-9+.-]*:/i
const SAFE_ANCHOR_RE = /^#[A-Za-z0-9_-]{1,64}$/

/** 校验是否为无害站内普通锚点（排除 #/...、含 =/? 等参数或超长片段） */
export function isSafeHashAnchor(hash: string | null | undefined): boolean {
  const raw = String(hash ?? '')
  return Boolean(raw) && !raw.startsWith('#/') && SAFE_ANCHOR_RE.test(raw)
}

export interface SafeTargetResult {
  readonly valid: boolean
  readonly name: AppRouteName
  readonly path: string
  readonly query: Record<string, string>
  readonly fullPath: string
  /** 原始输入存在被规范化、剥离或重定向的差异（如旧别名 /settings、多余/敏感参数、非法值） */
  readonly normalized: boolean
}

export interface SafeTargetOptions {
  /** 是否允许命中公共页（/setup、/login）；默认 false（登录回跳禁止指向公共页） */
  allowPublicRoutes?: boolean
  /** 内部嵌套深度保护，阻止 login?redirect=/login?... 递归 */
  depth?: number
}

const FALLBACK_DASHBOARD: SafeTargetResult = {
  valid: false,
  name: 'dashboard',
  path: '/',
  query: {},
  fullPath: '/',
  normalized: true,
}

const FALLBACK_SETTINGS_BASIC: SafeTargetResult = {
  valid: false,
  name: 'settings-basic',
  path: '/settings/basic',
  query: {},
  fullPath: '/settings/basic',
  normalized: true,
}

/**
 * 校验冷启动/旧书签中的非法 `/settings/<invalid>` 是否属于安全的设置子路径（无协议、反斜杠、点段或编码穿越）。
 * 仅用于冷启动路径回正至 `/settings/basic` 以与应用内路由保持一致，绝不放宽登录 `redirect` 白名单。
 */
function isFallbackableInvalidSettingsPath(raw: unknown): boolean {
  if (typeof raw !== 'string' || !raw || CONTROL_CHAR_RE.test(raw)) return false
  if (!raw.startsWith('/') || raw.startsWith('//') || raw.includes('#')) return false
  if (URL_SCHEME_RE.test(raw)) return false

  const queryIdx = raw.indexOf('?')
  const rawPath = queryIdx >= 0 ? raw.slice(0, queryIdx) : raw
  if (!rawPath || rawPath !== rawPath.trim()) return false
  if (
    !rawPath.startsWith('/')
    || rawPath.includes('//')
    || rawPath.includes('\\')
    || ENCODED_DANGEROUS_PATH_RE.test(rawPath)
  ) {
    return false
  }
  const rawSegments = rawPath.split('/').slice(1)
  if (rawSegments.some((seg) => seg === '.' || seg === '..')) {
    return false
  }
  const lookupPath = rawPath.length > 1 && rawPath.endsWith('/')
    ? rawPath.slice(0, -1)
    : rawPath
  if (isReservedBackendPath(lookupPath)) return false
  return lookupPath.startsWith('/settings/')
}

function buildFullPath(path: string, query: Record<string, string>): string {
  const qs = stringifyCanonicalQuery(query)
  return qs ? `${path}?${qs}` : path
}

/**
 * 将任意用户输入解析并重建为已注册的规范站内命名目标。
 *
 * 安全不变量（design.md §2.2 / T3）：
 * - 仅接受单个应用相对路径（不含挂载前缀）；
 * - 拒绝外部协议、`//`、反斜杠、点段、编码分隔符、控制字符、fragment、后端保留命名空间及未知路径；
 * - 不对路径执行二次解码，不透传原始 fullPath 字符串，一律按注册表和白名单 query 重建。
 */
export function safeTarget(raw: unknown, options?: SafeTargetOptions): SafeTargetResult {
  if (typeof raw !== 'string') return FALLBACK_DASHBOARD
  if (!raw || CONTROL_CHAR_RE.test(raw)) return FALLBACK_DASHBOARD
  if (raw !== raw.trim()) return FALLBACK_DASHBOARD
  if (!raw.startsWith('/') || raw.startsWith('//') || raw.includes('#')) {
    return FALLBACK_DASHBOARD
  }
  if (URL_SCHEME_RE.test(raw)) return FALLBACK_DASHBOARD

  const queryIdx = raw.indexOf('?')
  const rawPath = queryIdx >= 0 ? raw.slice(0, queryIdx) : raw
  const rawSearch = queryIdx >= 0 ? raw.slice(queryIdx + 1) : ''

  // 反斜杠拦截仅作用于路径部分，避免查询参数偶含反斜杠时导致冷启动整页跌落 `/`
  if (
    !rawPath.startsWith('/')
    || rawPath.includes('//')
    || rawPath.includes('\\')
    || ENCODED_DANGEROUS_PATH_RE.test(rawPath)
  ) {
    return FALLBACK_DASHBOARD
  }

  // 严格拒绝点段（. / ..）
  const rawSegments = rawPath.split('/').slice(1)
  if (rawSegments.some((seg) => seg === '.' || seg === '..')) {
    return FALLBACK_DASHBOARD
  }

  // 允许非根路径的单个尾斜杠归一（如 /settings/ → /settings），拒绝其余任意路径
  const lookupPath = rawPath.length > 1 && rawPath.endsWith('/')
    ? rawPath.slice(0, -1)
    : rawPath

  if (isReservedBackendPath(lookupPath)) {
    return FALLBACK_DASHBOARD
  }

  let matchedPage: PageDefinition | undefined = PAGE_BY_PATH.get(lookupPath)
  let aliased = lookupPath !== rawPath

  if (!matchedPage) {
    const aliasName = PATH_ALIASES.get(lookupPath)
    if (aliasName) {
      matchedPage = getPageByName(aliasName)
      aliased = true
    }
  }

  if (!matchedPage) {
    return FALLBACK_DASHBOARD
  }

  // `/settings` 父记录自身规范化到 `settings-basic`
  if (matchedPage.name === 'settings') {
    matchedPage = getPageByName('settings-basic')!
    aliased = true
  }

  const allowPublic = Boolean(options?.allowPublicRoutes)
  if (!allowPublic && !matchedPage.allowAsRedirect) {
    return FALLBACK_DASHBOARD
  }

  const rawQuery: RawQueryRecord = rawSearch ? searchParamsToRawQuery(new URLSearchParams(rawSearch)) : {}
  const rawQueryKeys = Object.keys(rawQuery)

  let sanitizedQuery: Record<string, string> = {}
  let queryNormalized = false

  if (matchedPage.queryPolicy) {
    const parsed = parseListQuery(matchedPage.queryPolicy, rawQuery)
    // 若原始 query 显式带了有效 page_size，或仅含列表默认参数（如 ?page=1）需保留非裸入口语义时保留 page_size；
    // 含筛选条件或 page>1 的深链接保持简洁，入页后再由列表控制器以 replace 固定 page_size。
    const hasRemainingFilterOrPage = Object.keys(
      serializeListQuery(matchedPage.queryPolicy, parsed.state, {
        pageSizeMode: 'preserve-explicit',
        includeExplicitPageSize: false,
      }),
    ).length > 0
    const includeExplicitPageSize = parsed.hasExplicitPageSize
      || (parsed.hasAnyListParam && !hasRemainingFilterOrPage)

    sanitizedQuery = serializeListQuery(matchedPage.queryPolicy, parsed.state, {
      pageSizeMode: 'preserve-explicit',
      includeExplicitPageSize,
    })
    queryNormalized = parsed.hadNormalizedOrDropped
      || (rawSearch !== stringifyCanonicalQuery(sanitizedQuery))
  } else if (matchedPage.name === 'login' && allowPublic) {
    const depth = options?.depth ?? 0
    const redirectEntry = rawQuery.redirect
    if (
      depth === 0
      && typeof redirectEntry === 'string'
      && redirectEntry
    ) {
      const inner = safeTarget(redirectEntry, { allowPublicRoutes: false, depth: 1 })
      if (inner.valid && inner.fullPath !== '/') {
        sanitizedQuery = { redirect: inner.fullPath }
      }
    }
    queryNormalized = rawQueryKeys.length > 0 && (
      rawQueryKeys.length !== Object.keys(sanitizedQuery).length
      || rawSearch !== stringifyCanonicalQuery(sanitizedQuery)
    )
  } else if (rawQueryKeys.length > 0) {
    // 其余页面不接受任何查询参数，全部剥离
    queryNormalized = true
  }

  const fullPath = buildFullPath(matchedPage.canonicalPath, sanitizedQuery)
  return {
    valid: true,
    name: matchedPage.name,
    path: matchedPage.canonicalPath,
    query: sanitizedQuery,
    fullPath,
    normalized: aliased || queryNormalized || fullPath !== raw,
  }
}

/**
 * 专门用于登录回跳（`/login?redirect=...` 与登录后消费）：仅接受合法管理控制台页面，非法回落概览。
 */
export function resolveSafeLoginRedirect(raw: unknown): SafeTargetResult {
  return safeTarget(raw, { allowPublicRoutes: false })
}

export interface VueRouterHistoryState {
  back: string | null
  current: string
  forward: string | null
  position: number
  replaced: boolean
  scroll: { left: number; top: number } | null
}

const ALLOWED_HISTORY_STATE_KEYS = new Set([
  'back',
  'current',
  'forward',
  'position',
  'replaced',
  'scroll',
])

function isSafeCanonicalHistoryLocation(value: unknown): value is string {
  if (typeof value !== 'string' || !value) return false
  const hashIdx = value.indexOf('#')
  const basePart = hashIdx >= 0 ? value.slice(0, hashIdx) : value
  const hashPart = hashIdx >= 0 ? value.slice(hashIdx) : ''
  const checked = safeTarget(basePart, { allowPublicRoutes: true })
  if (!checked.valid) return false

  if (hashPart) {
    // 公共页（/login、/setup）绝不允许保留任何 hash；其余合法页仅允许安全普通锚点
    if (checked.name === 'login' || checked.name === 'setup' || !isSafeHashAnchor(hashPart)) {
      return false
    }
  }

  // 与 Vue Router 4 的 encodeQueryValue（不编码 / ? =）兼容：按解码后的规范路径与键值字典核对，
  // 既保留合法 /login?redirect=/accounts?...，又严格拒绝多余/重复/非法/含敏感参数的 query。
  const queryIdx = basePart.indexOf('?')
  const rawPath = queryIdx >= 0 ? basePart.slice(0, queryIdx) : basePart
  const rawSearch = queryIdx >= 0 ? basePart.slice(queryIdx + 1) : ''
  if (rawPath !== checked.path) return false
  const rawQuery = rawSearch ? searchParamsToRawQuery(new URLSearchParams(rawSearch)) : {}
  return isRawQueryIdentical(rawQuery, checked.query)
}

function sanitizeScroll(value: unknown): { left: number; top: number } | null {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return null
  const record = value as Record<string, unknown>
  const left = record.left
  const top = record.top
  if (typeof left === 'number' && Number.isFinite(left) && typeof top === 'number' && Number.isFinite(top)) {
    return { left, top }
  }
  return null
}

function hasOnlyAllowedStateKeys(record: Record<string, unknown>): boolean {
  return Object.keys(record).every((key) => ALLOWED_HISTORY_STATE_KEYS.has(key))
}

/**
 * 核对并重建浏览器 `history.state`（design.md §2.1 / T3）：
 * - 刷新已有安全状态时保留合法 `position` 与已校验的 `back`/`forward`/`scroll`；
 * - 凡检测到不可信字段、非法/含敏感参数的 `current`/`back`/`forward` 或损坏结构，一律清洗重建，绝不复制不可信属性。
 */
export function sanitizeHistoryState(
  rawState: unknown,
  canonicalCurrent: string,
  historyLength: number,
  urlChanged: boolean,
): { state: VueRouterHistoryState; stateChanged: boolean } {
  const defaultPosition = Math.max(0, Number.isFinite(historyLength) ? Math.trunc(historyLength) - 1 : 0)
  const freshState: VueRouterHistoryState = {
    back: null,
    current: canonicalCurrent,
    forward: null,
    position: defaultPosition,
    replaced: true,
    scroll: null,
  }

  if (!rawState || typeof rawState !== 'object' || Array.isArray(rawState)) {
    return { state: freshState, stateChanged: rawState !== null && rawState !== undefined }
  }

  const record = rawState as Record<string, unknown>
  const rawPosition = record.position
  const positionValid = typeof rawPosition === 'number' && Number.isInteger(rawPosition) && rawPosition >= 0
  if (!positionValid) {
    return { state: freshState, stateChanged: true }
  }

  const rawCurrentOk = isSafeCanonicalHistoryLocation(record.current) && (() => {
    if (record.current === canonicalCurrent) return true
    const recHashIdx = record.current.indexOf('#')
    const curHashIdx = canonicalCurrent.indexOf('#')
    const recHash = recHashIdx >= 0 ? record.current.slice(recHashIdx) : ''
    const curHash = curHashIdx >= 0 ? canonicalCurrent.slice(curHashIdx) : ''
    if (recHash !== curHash) return false
    const recBase = recHashIdx >= 0 ? record.current.slice(0, recHashIdx) : record.current
    const curBase = curHashIdx >= 0 ? canonicalCurrent.slice(0, curHashIdx) : canonicalCurrent
    const recSafe = safeTarget(recBase, { allowPublicRoutes: true })
    const curSafe = safeTarget(curBase, { allowPublicRoutes: true })
    return recSafe.valid && curSafe.valid && recSafe.fullPath === curSafe.fullPath
  })()
  const rawBackOk = record.back === null || isSafeCanonicalHistoryLocation(record.back)
  const rawForwardOk = record.forward === null || isSafeCanonicalHistoryLocation(record.forward)
  const rawReplaced = typeof record.replaced === 'boolean' ? record.replaced : true
  const sanitizedScroll = sanitizeScroll(record.scroll)
  const scrollOk = record.scroll === null || sanitizedScroll !== null
  const keysOk = hasOnlyAllowedStateKeys(record)

  // 若旧 state 的 current 不安全或 URL 发生了清洗/旧书签迁移，则不信任原 state 的额外字段，
  // 仅在 back/forward 逐项核验通过时保留合法导航位置。
  const nextBack = rawBackOk ? (record.back as string | null) : null
  const nextForward = rawForwardOk ? (record.forward as string | null) : null
  const nextState: VueRouterHistoryState = {
    back: nextBack,
    current: canonicalCurrent,
    forward: nextForward,
    position: rawPosition,
    replaced: urlChanged ? true : rawReplaced,
    scroll: urlChanged ? null : sanitizedScroll,
  }

  const unchanged = !urlChanged
    && keysOk
    && rawCurrentOk
    && rawBackOk
    && rawForwardOk
    && typeof record.replaced === 'boolean'
    && scrollOk

  return { state: nextState, stateChanged: !unchanged }
}

export interface InitialLocationInput {
  pathname: string
  search: string
  hash: string
  historyState: unknown
  historyLength?: number
  mountBase?: string
}

export interface InitialSanitizedLocationResult {
  readonly needsReplace: boolean
  readonly targetUrl: string
  readonly appFullPath: string
  readonly target: SafeTargetResult
  readonly migratedFromLegacyHash: boolean
  readonly sanitizedState: VueRouterHistoryState
}

/**
 * 在调用 `createWebHistory(BASE_URL)` 之前执行的纯函数启动预清洗器。
 *
 * 规则（design.md §2.1）：
 * 1. 先按可信 `mountBase` 剥离挂载点；
 * 2. 仅应用根入口（`/` 或 `/index.html`）识别 `#/...` 旧书签，不合并外层 query，不把普通 `#anchor` 当路由，
 *    不允许任何 hash 片段覆盖有效的 History 路径；
 * 3. 非法路径、敏感参数、非安全 hash 与损坏的 `history.state` 均在首次 `replaceState` 前清洗完毕。
 */
export function computeInitialSanitizedLocation(
  input: InitialLocationInput,
): InitialSanitizedLocationResult {
  const mountBase = normalizeMountBase(input.mountBase || '/')
  const rawPathname = String(input.pathname || '/')
  const rawSearch = String(input.search || '')
  const rawHash = String(input.hash || '')
  const historyLength = input.historyLength ?? 1

  const stripped = stripMountBase(rawPathname, mountBase)
  const isAtRootEntry = stripped.matched && (stripped.appPath === '/' || stripped.appPath === '/index.html')

  let target: SafeTargetResult
  let migratedFromLegacyHash = false
  let keptAnchor = ''

  if (isAtRootEntry && rawHash.startsWith('#/')) {
    // 旧 Hash 书签单次迁移：仅解析 hash 内部路径与查询，绝不合并外层 query
    migratedFromLegacyHash = true
    const legacyCandidate = rawHash.slice(1)
    const hashFragmentIdx = legacyCandidate.indexOf('#')
    const cleanedCandidate = hashFragmentIdx >= 0 ? legacyCandidate.slice(0, hashFragmentIdx) : legacyCandidate
    target = safeTarget(cleanedCandidate, { allowPublicRoutes: true })
    if (!target.valid && isFallbackableInvalidSettingsPath(cleanedCandidate)) {
      target = FALLBACK_SETTINGS_BASIC
    }
  } else if (!stripped.matched) {
    target = FALLBACK_DASHBOARD
  } else {
    const appPathForLookup = stripped.appPath === '/index.html' ? '/' : stripped.appPath
    const candidate = `${appPathForLookup}${rawSearch}`
    target = safeTarget(candidate, { allowPublicRoutes: true })
    if (!target.valid && isFallbackableInvalidSettingsPath(candidate)) {
      target = FALLBACK_SETTINGS_BASIC
    }
    // 仅对已注册且非公共页（排除未知回落页、/login、/setup）保留无害普通锚点（如 #section-1），
    // 其余页面一律在 createWebHistory 前剥离任何 hash，杜绝敏感片段写入 history.state。
    if (
      target.valid
      && target.name !== 'login'
      && target.name !== 'setup'
      && isSafeHashAnchor(rawHash)
    ) {
      keptAnchor = rawHash
    }
  }

  const appFullPath = `${target.fullPath}${keptAnchor}`
  const targetUrl = joinMountBase(appFullPath, mountBase)
  const currentBrowserUrl = `${rawPathname}${rawSearch}${rawHash}`
  // 若当前地址本身已是规范安全位置（含 Vue Router 未编码 /?= 的合法 /login?redirect=...，
  // 且浏览器路径与带挂载基址的规范路径一致，如无尾斜杠 /jovemage 必须单次补齐至 /jovemage/），
  // 则避免刷新时触发冗余 replaceState。
  const currentAppUrl = stripped.matched
    ? `${stripped.appPath === '/index.html' ? '/' : stripped.appPath}${rawSearch}${rawHash}`
    : ''
  const alreadyCanonicalSameTarget = !migratedFromLegacyHash
    && stripped.matched
    && stripped.appPath !== '/index.html'
    && rawPathname === joinMountBase(target.path, mountBase)
    && isSafeCanonicalHistoryLocation(currentAppUrl)
    && (() => {
      const hIdx = currentAppUrl.indexOf('#')
      const cHash = hIdx >= 0 ? currentAppUrl.slice(hIdx) : ''
      const cBase = hIdx >= 0 ? currentAppUrl.slice(0, hIdx) : currentAppUrl
      return cHash === keptAnchor && safeTarget(cBase, { allowPublicRoutes: true }).fullPath === target.fullPath
    })()
  const urlChanged = !alreadyCanonicalSameTarget && targetUrl !== currentBrowserUrl

  const { state: sanitizedState, stateChanged } = sanitizeHistoryState(
    input.historyState,
    appFullPath,
    historyLength,
    urlChanged,
  )

  const needsReplace = urlChanged || stateChanged || (input.historyState === null && migratedFromLegacyHash)

  return {
    needsReplace,
    targetUrl,
    appFullPath,
    target,
    migratedFromLegacyHash,
    sanitizedState,
  }
}

/**
 * 浏览器启动前执行预清洗：若需清洗或迁移，在调用 `createWebHistory` 前单次 `history.replaceState`。
 */
export function sanitizeBrowserLocationBeforeRouter(mountBase: string): InitialSanitizedLocationResult | null {
  if (typeof window === 'undefined') return null
  const result = computeInitialSanitizedLocation({
    pathname: window.location.pathname,
    search: window.location.search,
    hash: window.location.hash,
    historyState: window.history.state,
    historyLength: window.history.length,
    mountBase,
  })
  if (result.needsReplace) {
    window.history.replaceState(result.sanitizedState, '', result.targetUrl)
  }
  return result
}

// ============================================================================
// 规范站内链接构造器（供应用内导航与 P6 运维定位复用，禁止手拼 URL）
// ============================================================================

export interface RouteLocationTarget {
  readonly name: AppRouteName
  readonly query: Record<string, string>
  readonly fullPath: string
}

export function buildAccountsTarget(
  partial?: Partial<AccountsListQueryState>,
  options?: { includePageSize?: boolean },
): RouteLocationTarget {
  const raw: RawQueryRecord = {}
  if (partial?.channel && partial.channel !== 'all') raw.channel = partial.channel
  if (partial?.status && partial.status !== 'all') raw.status = partial.status
  if (partial?.page && partial.page > 1) raw.page = String(partial.page)
  if (partial?.pageSize) raw.page_size = String(partial.pageSize)
  const parsed = parseListQuery('accounts', raw)
  const query = serializeListQuery('accounts', parsed.state, {
    pageSizeMode: options?.includePageSize ? 'always' : 'preserve-explicit',
    includeExplicitPageSize: Boolean(partial?.pageSize),
  })
  return { name: 'accounts', query, fullPath: buildFullPath('/accounts', query) }
}

export function buildKeysTarget(
  partial?: Partial<KeysListQueryState>,
  options?: { includePageSize?: boolean },
): RouteLocationTarget {
  const raw: RawQueryRecord = {}
  if (partial?.status && partial.status !== 'all') raw.status = partial.status
  if (partial?.page && partial.page > 1) raw.page = String(partial.page)
  if (partial?.pageSize) raw.page_size = String(partial.pageSize)
  const parsed = parseListQuery('keys', raw)
  const query = serializeListQuery('keys', parsed.state, {
    pageSizeMode: options?.includePageSize ? 'always' : 'preserve-explicit',
    includeExplicitPageSize: Boolean(partial?.pageSize),
  })
  return { name: 'keys', query, fullPath: buildFullPath('/keys', query) }
}

export function buildLogsTarget(
  partial?: Partial<LogsListQueryState>,
  options?: { includePageSize?: boolean },
): RouteLocationTarget {
  const raw: RawQueryRecord = {}
  if (partial?.type) raw.type = partial.type
  if (partial?.channel && partial.channel !== 'all') raw.channel = partial.channel
  if (partial?.status && partial.status !== 'all') raw.status = partial.status
  if (partial?.startDate) raw.start_date = partial.startDate
  if (partial?.endDate) raw.end_date = partial.endDate
  if (partial?.page && partial.page > 1) raw.page = String(partial.page)
  if (partial?.pageSize) raw.page_size = String(partial.pageSize)
  const parsed = parseListQuery('logs', raw)
  const query = serializeListQuery('logs', parsed.state, {
    pageSizeMode: options?.includePageSize ? 'always' : 'preserve-explicit',
    includeExplicitPageSize: Boolean(partial?.pageSize),
  })
  return { name: 'logs', query, fullPath: buildFullPath('/logs', query) }
}

export function buildImageTasksTarget(
  partial?: Partial<ImageTasksListQueryState>,
  options?: { includePageSize?: boolean },
): RouteLocationTarget {
  const raw: RawQueryRecord = {}
  if (partial?.channel && partial.channel !== 'all') raw.channel = partial.channel
  if (partial?.status && partial.status !== 'all') raw.status = partial.status
  if (partial?.startDate) raw.start_date = partial.startDate
  if (partial?.endDate) raw.end_date = partial.endDate
  if (partial?.page && partial.page > 1) raw.page = String(partial.page)
  if (partial?.pageSize) raw.page_size = String(partial.pageSize)
  const parsed = parseListQuery('imageTasks', raw)
  const query = serializeListQuery('imageTasks', parsed.state, {
    pageSizeMode: options?.includePageSize ? 'always' : 'preserve-explicit',
    includeExplicitPageSize: Boolean(partial?.pageSize),
  })
  return { name: 'logs-tasks', query, fullPath: buildFullPath('/logs/tasks', query) }
}

export function buildGalleryTarget(
  partial?: Partial<GalleryListQueryState>,
  options?: { includePageSize?: boolean },
): RouteLocationTarget {
  const raw: RawQueryRecord = {}
  if (partial?.channel && partial.channel !== 'all') raw.channel = partial.channel
  if (partial?.startDate) raw.start_date = partial.startDate
  if (partial?.endDate) raw.end_date = partial.endDate
  if (partial?.page && partial.page > 1) raw.page = String(partial.page)
  if (partial?.pageSize) raw.page_size = String(partial.pageSize)
  const parsed = parseListQuery('gallery', raw)
  const query = serializeListQuery('gallery', parsed.state, {
    pageSizeMode: options?.includePageSize ? 'always' : 'preserve-explicit',
    includeExplicitPageSize: Boolean(partial?.pageSize),
  })
  return { name: 'gallery', query, fullPath: buildFullPath('/gallery', query) }
}

export function buildSettingsTarget(tab: SettingsTabId = 'basic'): RouteLocationTarget {
  const page = getPageBySettingsTab(tab) || getPageByName('settings-basic')!
  return {
    name: page.name,
    query: {},
    fullPath: page.canonicalPath,
  }
}
