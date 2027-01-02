import { beforeEach, describe, expect, it, vi } from 'vitest'
import {
  ALLOWED_CALLS_PAGE_SIZES,
  ALLOWED_KEYS_PAGE_SIZES,
  DEFAULT_CALLS_PAGE_SIZE,
  DEFAULT_GALLERY_PAGE_SIZE,
  DEFAULT_IMAGE_TASKS_PAGE_SIZE,
  DEFAULT_KEYS_PAGE_SIZE,
  DEFAULT_MONITOR_REFRESH_INTERVAL_SECS,
  DEFAULT_SYSTEM_LOGS_PAGE_SIZE,
  MAX_MONITOR_REFRESH_INTERVAL_SECS,
  MIN_MONITOR_REFRESH_INTERVAL_SECS,
  parseAccountsViewPreference,
  parseKeysPageSize,
  parseMonitorRefreshInterval,
  readAccountsPageSizePreference,
  readAccountsViewPreference,
  readCallsPageSizePreference,
  readGalleryPageSizePreference,
  readImageTasksPageSizePreference,
  readKeysPageSizePreference,
  readMonitorRefreshIntervalPreference,
  readSidebarCollapsedPreference,
  readStorageSyncJobsPageSizePreference,
  readSystemLogsPageSizePreference,
  readTaskLogsPageSizePreference,
  readThemePreference,
  writeAccountsPageSizePreference,
  writeCallsPageSizePreference,
  writeGalleryPageSizePreference,
  writeImageTasksPageSizePreference,
  writeKeysPageSizePreference,
  writeMonitorRefreshIntervalPreference,
  writeStorageSyncJobsPageSizePreference,
  writeTaskLogsPageSizePreference,
  writeThemePreference,
} from './preferences'
import {
  ALLOWED_TASK_LOGS_MODULES,
  TASK_LOGS_MODULE_OPTIONS,
  TASK_LOGS_STATUS_FILTER_VALUES,
  formatAdminScopeKeyLabel,
} from './adminOperationLabels'
import { TASK_LOGS_STATUS_OPTIONS } from '@/features/task-logs/taskLogFormatters'
import {
  LEGACY_22_PATH_MAPPINGS,
  createFullV1ConsoleNavRegistry,
} from './navRegistry'
import {
  F1_CONSOLE_ROUTES,
  F2_CONSOLE_ROUTES,
  F3_CONSOLE_ROUTES,
  F4_CONSOLE_ROUTES,
  MAX_INT32,
  UNMIGRATED_CONSOLE_ROUTES,
  buildAccountsSearch,
  buildCallsUrlSearch,
  buildGalleryUrlSearch,
  buildImageTasksUrlSearch,
  buildKeysSearch,
  buildLogsUrlSearch,
  buildStorageSyncUrlSearch,
  buildTaskLogsUrlSearch,
  computeInitialSanitizedLocation,
  getRouterBasePath,
  getUnmigratedRouteMeta,
  isSafeHashAnchor,
  isSafePageForSize,
  mapLegacyImageTasksSearchToCalls,
  parseAccountsSearch,
  parseCallsUrlSearch,
  parseGalleryUrlSearch,
  parseImageTasksUrlSearch,
  parseKeysSearch,
  parseLegacyHashTarget,
  parseLoginSearch,
  parseLogsUrlSearch,
  parseStorageSyncUrlSearch,
  parseTaskLogsUrlSearch,
  resolveConsoleNavDestination,
  resolveNormalizedAccountsSearch,
  resolveNormalizedCallsSearch,
  resolveNormalizedGallerySearch,
  resolveNormalizedImageTasksSearch,
  resolveNormalizedKeysSearch,
  resolveNormalizedLogsSearch,
  resolveNormalizedStorageSyncSearch,
  resolveNormalizedTaskLogsSearch,
  resolveTrustedRouterTarget,
  safeTarget,
  sanitizeBrowserLocationBeforeRouter,
  sanitizeHistoryState,
  sanitizeLocationHref,
  sanitizeRedirectTarget,
} from './routes'

describe('F0 路由白名单与历史偏好兼容', () => {
  beforeEach(() => {
    window.localStorage.clear()
  })

  it('安全回跳仅接受受控内部路由并剔除敏感参数与重复基址前缀', () => {
    expect(sanitizeRedirectTarget('https://evil.example/accounts')).toBe('/')
    expect(sanitizeRedirectTarget('//evil.example/accounts')).toBe('/')
    expect(sanitizeRedirectTarget('javascript:alert(1)')).toBe('/')
    expect(sanitizeRedirectTarget('/login?redirect=/accounts')).toBe('/')
    expect(
      sanitizeRedirectTarget(
        '/accounts?channel=vivify&status=limited&q=secret&group=g1&password=123',
      ),
    ).toBe('/accounts?channel=vivify&status=limited')
    expect(
      sanitizeRedirectTarget(
        '/jovemage/accounts?channel=chatgpt&page=2&page_size=50',
        '/jovemage',
      ),
    ).toBe('/accounts?channel=chatgpt&page=2&page_size=50')
    expect(getRouterBasePath('/')).toBe('/')
    expect(getRouterBasePath('/jovemage/')).toBe('/jovemage')
  })

  it('账号 URL 规范化区分裸列表页长偏好与分享链接默认值', () => {
    window.localStorage.setItem('accounts-page-size', '50')

    // 裸列表读偏好 50
    const bare = resolveNormalizedAccountsSearch(parseAccountsSearch({}))
    expect(bare.needsReplace).toBe(true)
    expect(bare.normalized.page_size).toBe(50)

    // 带条件链接不改偏好，补表默认 20
    const drilled = resolveNormalizedAccountsSearch(
      parseAccountsSearch({ channel: 'vivify', status: 'limited' }),
    )
    expect(drilled.needsReplace).toBe(true)
    expect(drilled.normalized).toEqual({
      channel: 'vivify',
      status: 'limited',
      page_size: 20,
    })
    expect(readAccountsPageSizePreference()).toBe(50)
  })

  it('兼容旧键只读识别且写入仅落在 jm-console 隔离前缀，不改写旧键', () => {
    // 新访客默认暗色
    expect(readThemePreference()).toBe('dark')

    // 预置旧键 mono-dark / single / sidebar-collapsed
    window.localStorage.setItem('theme-mode', 'mono-dark')
    window.localStorage.setItem('accounts-view-mode', 'single')
    window.localStorage.setItem('sidebar-collapsed', '1')

    expect(readThemePreference()).toBe('dark')
    expect(readSidebarCollapsedPreference()).toBe(true)
    expect(readAccountsViewPreference()).toEqual({
      view: 'cards',
      cardDensity: 'single',
      rawValue: 'single',
    })
    expect(parseAccountsViewPreference('list').view).toBe('compact')
    expect(parseAccountsViewPreference('double')).toEqual({
      view: 'cards',
      cardDensity: 'double',
      rawValue: 'double',
    })

    // 主动切换主题仅写 jm-console:theme-mode，保留原 theme-mode 不变
    writeThemePreference('light')
    expect(readThemePreference()).toBe('light')
    expect(window.localStorage.getItem('theme-mode')).toBe('mono-dark')
    expect(window.localStorage.getItem('jm-console:theme-mode')).toBe('light')
    expect(window.localStorage.getItem('accounts-view-mode')).toBe('single')
  })
})

describe('F1 / P5 路由安全清洗、旧 Hash 迁移与 History State 防护', () => {
  beforeEach(() => {
    window.localStorage.clear()
  })

  it('根路径与 /jovemage/ 双基址直达四条已迁路由并严格规范化 /setup、/login、/ 与 /accounts', () => {
    expect(F1_CONSOLE_ROUTES).toEqual(['/setup', '/login', '/', '/accounts'])
    expect(getRouterBasePath('https://evil.test/x')).toBe('/')
    expect(getRouterBasePath('/jovemage/../etc')).toBe('/')

    // 1. /setup 剥离一切 query 与 hash
    for (const mountBase of ['/', '/jovemage/']) {
      const prefix = mountBase === '/' ? '' : '/jovemage'
      const setupDirty = computeInitialSanitizedLocation({
        pathname: `${prefix}/setup`,
        search: '?redirect=/accounts&password=123',
        hash: '#token-123',
        historyState: null,
        mountBase,
      })
      expect(setupDirty.needsReplace).toBe(true)
      expect(setupDirty.target.valid).toBe(true)
      expect(setupDirty.target.name).toBe('setup')
      expect(setupDirty.appFullPath).toBe('/setup')
      expect(setupDirty.targetUrl).toBe(`${prefix}/setup`)
      expect(JSON.stringify(setupDirty)).not.toContain('password')
      expect(JSON.stringify(setupDirty)).not.toContain('token-123')
    }

    // 2. /login 仅保留清洗后的非根 redirect，剥离其余敏感参数与 hash
    const loginCleanRoot = computeInitialSanitizedLocation({
      pathname: '/login',
      search:
        '?redirect=%2Faccounts%3Fchannel%3Dvivify%26q%3Dsecret&password=123&token=abc&foo=bar',
      hash: '#sk-secret',
      historyState: null,
      mountBase: '/',
    })
    expect(loginCleanRoot.needsReplace).toBe(true)
    expect(loginCleanRoot.target.name).toBe('login')
    expect(loginCleanRoot.target.query).toEqual({
      redirect: '/accounts?channel=vivify',
    })
    expect(loginCleanRoot.targetUrl).toBe(
      '/login?redirect=%2Faccounts%3Fchannel%3Dvivify',
    )
    expect(JSON.stringify(loginCleanRoot)).not.toContain('secret')
    expect(JSON.stringify(loginCleanRoot)).not.toContain('password')

    // 3. /jovemage/ 基址下无尾斜杠 /jovemage 补齐为 /jovemage/；/jovemage/ 刷新不冗余 replace
    const barePrefix = computeInitialSanitizedLocation({
      pathname: '/jovemage',
      search: '',
      hash: '',
      historyState: null,
      mountBase: '/jovemage/',
    })
    expect(barePrefix.needsReplace).toBe(true)
    expect(barePrefix.appFullPath).toBe('/')
    expect(barePrefix.targetUrl).toBe('/jovemage/')

    const canonicalPrefix = computeInitialSanitizedLocation({
      pathname: '/jovemage/',
      search: '',
      hash: '',
      historyState: null,
      mountBase: '/jovemage/',
    })
    expect(canonicalPrefix.needsReplace).toBe(false)
    expect(canonicalPrefix.targetUrl).toBe('/jovemage/')

    // 4. /jovemage/ 下 /login?redirect 带单次前缀剥离，双前缀剥离后拒绝
    const loginPrefixedRedirect = computeInitialSanitizedLocation({
      pathname: '/jovemage/login',
      search: '?redirect=%2Fjovemage%2Faccounts%3Fchannel%3Digly',
      hash: '',
      historyState: null,
      mountBase: '/jovemage/',
    })
    expect(loginPrefixedRedirect.targetUrl).toBe(
      '/jovemage/login?redirect=%2Faccounts%3Fchannel%3Digly',
    )

    const loginDoublePrefixRedirect = computeInitialSanitizedLocation({
      pathname: '/jovemage/login',
      search: '?redirect=%2Fjovemage%2Fjovemage%2Faccounts',
      hash: '',
      historyState: null,
      mountBase: '/jovemage/',
    })
    expect(loginDoublePrefixRedirect.targetUrl).toBe('/jovemage/login')

    // 5. /jovemage/jovemage/accounts 直达拒绝并落回 /jovemage/
    const directDoublePrefix = computeInitialSanitizedLocation({
      pathname: '/jovemage/jovemage/accounts',
      search: '?channel=chatgpt',
      hash: '',
      historyState: null,
      mountBase: '/jovemage/',
    })
    expect(directDoublePrefix.needsReplace).toBe(true)
    expect(directDoublePrefix.target.valid).toBe(false)
    expect(directDoublePrefix.targetUrl).toBe('/jovemage/')
    expect(
      sanitizeLocationHref('/jovemage/jovemage/accounts', '/jovemage'),
    ).toBe('/jovemage/')

    // 6. /index.html 归并至 /
    const indexEntry = computeInitialSanitizedLocation({
      pathname: '/index.html',
      search: '?foo=bar',
      hash: '',
      historyState: null,
      mountBase: '/',
    })
    expect(indexEntry.needsReplace).toBe(true)
    expect(indexEntry.targetUrl).toBe('/')
  })

  it('旧 Hash 书签仅在根入口单次迁移，绝不合并外层 query，绝不覆盖有效 History 路径', () => {
    // 1. /#/ -> /
    const rootHash = computeInitialSanitizedLocation({
      pathname: '/',
      search: '',
      hash: '#/',
      historyState: null,
      mountBase: '/',
    })
    expect(rootHash.migratedFromLegacyHash).toBe(true)
    expect(rootHash.needsReplace).toBe(true)
    expect(rootHash.targetUrl).toBe('/')

    // 2. /#/accounts?channel=vivify&status=limited&q=secret
    const accountsHash = computeInitialSanitizedLocation({
      pathname: '/',
      search: '',
      hash: '#/accounts?channel=vivify&status=limited&q=secret',
      historyState: null,
      mountBase: '/',
    })
    expect(accountsHash.migratedFromLegacyHash).toBe(true)
    expect(accountsHash.needsReplace).toBe(true)
    expect(accountsHash.targetUrl).toBe(
      '/accounts?channel=vivify&status=limited',
    )
    expect(JSON.stringify(accountsHash)).not.toContain('secret')

    // 3. /#/setup 与 /#/login?redirect=/accounts
    const setupHash = computeInitialSanitizedLocation({
      pathname: '/',
      search: '?outer=LEAK',
      hash: '#/setup?extra=bad',
      historyState: null,
      mountBase: '/',
    })
    expect(setupHash.migratedFromLegacyHash).toBe(true)
    expect(setupHash.targetUrl).toBe('/setup')
    expect(JSON.stringify(setupHash)).not.toContain('LEAK')

    const loginHash = computeInitialSanitizedLocation({
      pathname: '/',
      search: '',
      hash: '#/login?redirect=/accounts&password=bad',
      historyState: null,
      mountBase: '/',
    })
    expect(loginHash.migratedFromLegacyHash).toBe(true)
    expect(loginHash.targetUrl).toBe('/login?redirect=%2Faccounts')
    expect(JSON.stringify(loginHash)).not.toContain('password')

    // 4. 子路径 /jovemage/#/accounts?channel=igly 及 /jovemage/index.html#/setup
    const prefixedHash = computeInitialSanitizedLocation({
      pathname: '/jovemage/',
      search: '',
      hash: '#/accounts?channel=igly',
      historyState: null,
      mountBase: '/jovemage/',
    })
    expect(prefixedHash.migratedFromLegacyHash).toBe(true)
    expect(prefixedHash.appFullPath).toBe('/accounts?channel=igly')
    expect(prefixedHash.targetUrl).toBe('/jovemage/accounts?channel=igly')

    const prefixedIndexHash = computeInitialSanitizedLocation({
      pathname: '/jovemage/index.html',
      search: '',
      hash: '#/setup',
      historyState: null,
      mountBase: '/jovemage/',
    })
    expect(prefixedIndexHash.migratedFromLegacyHash).toBe(true)
    expect(prefixedIndexHash.targetUrl).toBe('/jovemage/setup')

    // 5. 旧书签 /#/docs 在 C08 正式迁移并剥离敏感 query；未知旧书签安全回落 /
    const migratedDocsHash = computeInitialSanitizedLocation({
      pathname: '/',
      search: '',
      hash: '#/docs?token=SECRET',
      historyState: null,
      mountBase: '/',
    })
    expect(migratedDocsHash.migratedFromLegacyHash).toBe(true)
    expect(migratedDocsHash.target.valid).toBe(true)
    expect(migratedDocsHash.target.path).toBe('/docs')
    expect(migratedDocsHash.targetUrl).toBe('/docs')
    expect(JSON.stringify(migratedDocsHash)).not.toContain('SECRET')

    const unknownHash = computeInitialSanitizedLocation({
      pathname: '/',
      search: '',
      hash: '#/unknown-legacy?token=SECRET',
      historyState: null,
      mountBase: '/',
    })
    expect(unknownHash.migratedFromLegacyHash).toBe(true)
    expect(unknownHash.target.valid).toBe(false)
    expect(unknownHash.targetUrl).toBe('/')
    expect(JSON.stringify(unknownHash)).not.toContain('SECRET')

    // 6. 外层 query 绝不合并到旧 Hash 目标
    const outerQueryIgnored = computeInitialSanitizedLocation({
      pathname: '/',
      search: '?secret=1&channel=chatgpt&status=abnormal',
      hash: '#/accounts?channel=igly',
      historyState: null,
      mountBase: '/',
    })
    expect(outerQueryIgnored.migratedFromLegacyHash).toBe(true)
    expect(outerQueryIgnored.targetUrl).toBe('/accounts?channel=igly')
    expect(JSON.stringify(outerQueryIgnored)).not.toContain('secret')
    expect(JSON.stringify(outerQueryIgnored)).not.toContain('abnormal')

    const outerSecretOnly = computeInitialSanitizedLocation({
      pathname: '/',
      search: '?secret=1',
      hash: '#/accounts',
      historyState: null,
      mountBase: '/',
    })
    expect(outerSecretOnly.targetUrl).toBe('/accounts')
    expect(JSON.stringify(outerSecretOnly)).not.toContain('secret')

    // 7. 非根路径 /accounts#/login 不被 hash 覆盖，保持 /accounts 并剥离危险 hash
    const nonRootHash = computeInitialSanitizedLocation({
      pathname: '/accounts',
      search: '?channel=vivify',
      hash: '#/login?redirect=/setup',
      historyState: null,
      mountBase: '/',
    })
    expect(nonRootHash.migratedFromLegacyHash).toBe(false)
    expect(nonRootHash.needsReplace).toBe(true)
    expect(nonRootHash.targetUrl).toBe('/accounts?channel=vivify')
    expect(nonRootHash.targetUrl).not.toContain('#')

    // 8. 普通无害锚点仅保留于非公共已迁页，/setup、/login、未知页与非法片段一律剥离
    expect(isSafeHashAnchor('#section-1')).toBe(true)
    expect(isSafeHashAnchor('#/accounts')).toBe(false)
    expect(isSafeHashAnchor('#secret=1')).toBe(false)

    const safeAnchorOnAccounts = computeInitialSanitizedLocation({
      pathname: '/accounts',
      search: '',
      hash: '#section-1',
      historyState: null,
      mountBase: '/',
    })
    expect(safeAnchorOnAccounts.needsReplace).toBe(false)
    expect(safeAnchorOnAccounts.targetUrl).toBe('/accounts#section-1')

    const dirtyAnchorOnAccounts = computeInitialSanitizedLocation({
      pathname: '/accounts',
      search: '',
      hash: '#secret=1',
      historyState: null,
      mountBase: '/',
    })
    expect(dirtyAnchorOnAccounts.needsReplace).toBe(true)
    expect(dirtyAnchorOnAccounts.targetUrl).toBe('/accounts')

    for (const pathname of ['/login', '/setup', '/unknown']) {
      const stripped = computeInitialSanitizedLocation({
        pathname,
        search: '',
        hash: '#section-1',
        historyState: null,
        mountBase: '/',
      })
      expect(stripped.needsReplace, `应剥离 ${pathname} 的 hash`).toBe(true)
      expect(stripped.targetUrl).not.toContain('#')
    }

    // /docs 保留安全章节锚点，剥离非法 hash
    const safeAnchorOnDocs = computeInitialSanitizedLocation({
      pathname: '/docs',
      search: '',
      hash: '#section-1',
      historyState: null,
      mountBase: '/',
    })
    expect(safeAnchorOnDocs.needsReplace).toBe(false)
    expect(safeAnchorOnDocs.targetUrl).toBe('/docs#section-1')

    const dirtyAnchorOnDocs = computeInitialSanitizedLocation({
      pathname: '/docs',
      search: '',
      hash: '#secret=1',
      historyState: null,
      mountBase: '/',
    })
    expect(dirtyAnchorOnDocs.needsReplace).toBe(true)
    expect(dirtyAnchorOnDocs.targetUrl).toBe('/docs')
  })

  it('重复歧义查询参数按无效丢弃，禁止取首值走私，并校验 int32 页码边界', () => {
    // URL 中重复参数全部丢弃
    expect(
      sanitizeRedirectTarget('/accounts?channel=chatgpt&channel=vivify'),
    ).toBe('/accounts')
    expect(
      sanitizeRedirectTarget('/accounts?channel=chatgpt&channel=chatgpt'),
    ).toBe('/accounts')
    expect(
      sanitizeRedirectTarget('/accounts?status=normal&status=limited'),
    ).toBe('/accounts')
    expect(sanitizeRedirectTarget('/accounts?page=2&page=3')).toBe('/accounts')
    expect(sanitizeRedirectTarget('/accounts?page_size=20&page_size=50')).toBe(
      '/accounts',
    )
    expect(sanitizeRedirectTarget('/accounts?page_size=50&page_size=100')).toBe(
      '/accounts',
    )

    // 混合有效单值与重复歧义键：仅丢弃歧义键，保留其他合法单值键
    expect(
      sanitizeRedirectTarget(
        '/accounts?channel=chatgpt&channel=vivify&status=limited&page=2&page_size=20&page_size=50',
      ),
    ).toBe('/accounts?status=limited&page=2')

    // /login?redirect=/accounts&redirect=/ 重复 redirect 一律丢弃
    const dupLogin = computeInitialSanitizedLocation({
      pathname: '/login',
      search: '?redirect=/accounts&redirect=/',
      hash: '',
      historyState: null,
      mountBase: '/',
    })
    expect(dupLogin.needsReplace).toBe(true)
    expect(dupLogin.targetUrl).toBe('/login')
    expect(dupLogin.target.query).toEqual({})

    const dupLoginSame = computeInitialSanitizedLocation({
      pathname: '/login',
      search: '?redirect=%2Faccounts&redirect=%2Faccounts',
      hash: '',
      historyState: null,
      mountBase: '/',
    })
    expect(dupLoginSame.targetUrl).toBe('/login')

    // parseAccountsSearch / parseLoginSearch 直接入参数组、非法数字、前导零与 int32 溢出校验
    expect(
      parseAccountsSearch({
        channel: ['chatgpt', 'vivify'],
        status: ['normal', 'limited'],
        page: ['2', '3'],
        page_size: ['20', '50'],
      }),
    ).toEqual({})
    expect(parseAccountsSearch({ page: '02', page_size: '020' })).toEqual({})
    expect(parseAccountsSearch({ page: '1.5', page_size: ' 20 ' })).toEqual({})
    expect(parseLoginSearch({ redirect: ['/accounts', '/'] })).toEqual({})

    const maxPageFor100 = Math.floor(MAX_INT32 / 100)
    expect(isSafePageForSize(maxPageFor100, 100)).toBe(true)
    expect(isSafePageForSize(maxPageFor100 + 1, 100)).toBe(false)
    expect(
      parseAccountsSearch({ page: String(maxPageFor100), page_size: '100' }),
    ).toEqual({
      page: maxPageFor100,
      page_size: 100,
    })
    expect(
      parseAccountsSearch({
        page: String(maxPageFor100 + 1),
        page_size: '100',
      }),
    ).toEqual({
      page_size: 100,
    })
    expect(
      sanitizeRedirectTarget(
        `/accounts?page=${maxPageFor100 + 1}&page_size=100`,
      ),
    ).toBe('/accounts?page_size=100')

    // buildAccountsSearch 保持兼容
    expect(
      buildAccountsSearch({
        channel: 'all',
        status: 'limited',
        page: 1,
        pageSize: 50,
      }),
    ).toEqual({
      status: 'limited',
      page_size: 50,
    })
  })

  it('严格拒绝嵌套 redirect、公共页、外链、反斜杠、穿越、编码分隔符、双前缀与后端保留命名空间', () => {
    const rejectedTargets = [
      '',
      ' /accounts',
      '/accounts ',
      '/setup',
      '/setup?foo=1',
      '/login',
      '/login?redirect=/accounts',
      '/login?redirect=%2Flogin%3Fredirect%3D%2Faccounts',
      'https://evil.test/accounts',
      'http://evil.test/',
      'javascript:alert(1)',
      'data:text/html,<script>alert(1)</script>',
      '//evil.test/accounts',
      '/\\evil.test/accounts',
      '/accounts\\..\\api',
      '/accounts/../api/accounts',
      '/accounts/./',
      '/accounts//',
      '/accounts%2fsettings',
      '/accounts%2Fsettings',
      '/accounts%5csettings',
      '/accounts%2e%2e/api',
      '/accounts%00',
      '/accounts\n/evil',
      '/accounts\r\nSet-Cookie:a=b',
      '/accounts\x00',
      '/accounts#secret=1',
      // 后端保留命名空间（含大小写变体）
      '/api',
      '/api/accounts',
      '/API/setup',
      '/auth/login',
      '/v1/models',
      '/V1/images/generations',
      '/images/2026/a.png',
      '/image-thumbnails/2026/a.webp',
      '/health',
      '/public/logo.svg',
      '/version',
      // 未知路径
      '/unknown-page',
    ]

    for (const raw of rejectedTargets) {
      expect(
        sanitizeRedirectTarget(raw),
        `sanitizeRedirectTarget 应拒绝: ${JSON.stringify(raw)}`,
      ).toBe('/')
    }

    // 双前缀必须拒绝
    expect(
      sanitizeRedirectTarget('/jovemage/jovemage/accounts', '/jovemage'),
    ).toBe('/')
    expect(
      sanitizeRedirectTarget('/jovemage/jovemage/accounts', '/jovemage/'),
    ).toBe('/')
    expect(sanitizeRedirectTarget('/jovemage2/accounts', '/jovemage')).toBe('/')

    // /login 上的嵌套 redirect 与 /setup redirect 及未知路径均剥离
    for (const badSearch of [
      '?redirect=%2Flogin%3Fredirect%3D%2Faccounts',
      '?redirect=/setup',
      '?redirect=https%3A%2F%2Fevil.test',
      '?redirect=%2F%2Fevil.test',
      '?redirect=%2Fapi%2Faccounts',
      '?redirect=%2Funknown-legacy',
    ]) {
      const res = computeInitialSanitizedLocation({
        pathname: '/login',
        search: badSearch,
        hash: '',
        historyState: null,
        mountBase: '/',
      })
      expect(res.targetUrl, `应剥离非法 redirect: ${badSearch}`).toBe('/login')
    }

    // /login?redirect=/docs 保留已开放的 /docs 并剥离敏感 query
    const docsRedirect = computeInitialSanitizedLocation({
      pathname: '/login',
      search: '?redirect=%2Fdocs%3Ftoken%3DLEAK',
      hash: '',
      historyState: null,
      mountBase: '/',
    })
    expect(docsRedirect.targetUrl).toBe('/login?redirect=%2Fdocs')
    expect(JSON.stringify(docsRedirect)).not.toContain('LEAK')

    // 查询参数偶含反斜杠不误伤主路径，且敏感参数被剥离（P5 C-1 回归）
    expect(
      sanitizeRedirectTarget('/accounts?channel=chatgpt&token=a\\b'),
    ).toBe('/accounts?channel=chatgpt')

    // 显式 ?page=1 深链保留非裸列表语义（固定补 page_size=20，不读取本地 50 偏好）
    window.localStorage.setItem('accounts-page-size', '50')
    expect(sanitizeRedirectTarget('/accounts?page=1')).toBe(
      '/accounts?page_size=20',
    )
    expect(
      computeInitialSanitizedLocation({
        pathname: '/accounts',
        search: '?page=1',
        hash: '',
        historyState: null,
        mountBase: '/',
      }).targetUrl,
    ).toBe('/accounts?page_size=20')
    expect(
      sanitizeLocationHref('/accounts?page=1', '/', {
        normalizeAccountsPageSize: true,
      }),
    ).toBe('/accounts?page_size=20')
    expect(window.localStorage.getItem('accounts-page-size')).toBe('50')
  })

  it('清洗 history.state：拒绝未知键、旧 Vue Router 字段与敏感信息，绝不复制原始目标', () => {
    // 1. 干净的空状态或最小 TanStack Router 状态刷新保持不变
    expect(sanitizeHistoryState(null, false)).toEqual({
      state: null,
      stateChanged: false,
    })

    const cleanTsr = {
      __TSR_index: 2,
      key: 'a1b2c3d4',
      __TSR_key: 'a1b2c3d4',
    }
    expect(sanitizeHistoryState(cleanTsr, false)).toEqual({
      state: cleanTsr,
      stateChanged: false,
    })
    // URL 发生重写时也重置为 null，避免保留旧路由状态
    expect(sanitizeHistoryState(cleanTsr, true)).toEqual({
      state: null,
      stateChanged: true,
    })

    // 2. 含旧 Vue Router 字段、敏感键值、未知字段或损坏类型的 state 必须彻底重建为 null
    const taintedStates: unknown[] = [
      {
        back: '/accounts?token=LEAK_BACK',
        current: '/accounts?password=LEAK_CURRENT',
        forward: 'https://evil.test/x',
        position: 3,
        replaced: false,
        scroll: { left: 0, top: 100 },
      },
      {
        ...cleanTsr,
        draftSecret: 'SHOULD_NOT_SURVIVE',
        rawTarget: '/accounts?q=secret',
      },
      {
        __TSR_index: -1,
        key: 'abc',
        __TSR_key: 'abc',
      },
      {
        __TSR_index: 1,
        key: '/accounts?token=LEAK',
        __TSR_key: '/accounts?token=LEAK',
      },
      {
        __TSR_index: 1,
        key: 'abc',
        __TSR_key: 'mismatch',
      },
      'raw-string-state',
      ['array-state'],
      123,
    ]

    for (const rawState of taintedStates) {
      const cleaned = sanitizeHistoryState(rawState, false)
      expect(cleaned.state).toBeNull()
      expect(cleaned.stateChanged).toBe(true)
    }

    // 3. 通过 sanitizeBrowserLocationBeforeRouter 实测单次 replaceState 且二次调用幂等
    const replaceStateSpy = vi.fn()
    let currentLocation = {
      pathname: '/',
      search: '?outer_secret=OUTER_LEAK',
      hash: '#/accounts?channel=vivify&token=HASH_LEAK',
    } as Location
    let currentHistoryState: unknown = {
      current: '/#/accounts?token=STATE_LEAK',
      back: '/login?password=123',
      secret: 'TOP_SECRET',
    }
    const mockHistory = {
      get state() {
        return currentHistoryState
      },
      replaceState(data: unknown, unused: string, url?: string | URL | null) {
        replaceStateSpy(data, unused, url)
        const next = String(url ?? '/')
        const qIdx = next.indexOf('?')
        currentLocation = {
          pathname: qIdx >= 0 ? next.slice(0, qIdx) : next,
          search: qIdx >= 0 ? next.slice(qIdx) : '',
          hash: '',
        } as Location
        currentHistoryState = data
      },
    } as History
    const mockWindow: Pick<Window, 'location' | 'history'> = {
      get location() {
        return currentLocation
      },
      get history() {
        return mockHistory
      },
    }

    const firstPass = sanitizeBrowserLocationBeforeRouter('/', {
      targetWindow: mockWindow,
    })
    expect(firstPass?.needsReplace).toBe(true)
    expect(firstPass?.migratedFromLegacyHash).toBe(true)
    expect(firstPass?.targetUrl).toBe('/accounts?channel=vivify')
    expect(firstPass?.sanitizedState).toBeNull()
    expect(replaceStateSpy).toHaveBeenCalledTimes(1)
    expect(replaceStateSpy).toHaveBeenCalledWith(
      null,
      '',
      '/accounts?channel=vivify',
    )
    expect(JSON.stringify(firstPass)).not.toContain('LEAK')
    expect(JSON.stringify(firstPass)).not.toContain('TOP_SECRET')

    // 二次执行幂等，不再调用 replaceState
    const secondPass = sanitizeBrowserLocationBeforeRouter('/', {
      targetWindow: mockWindow,
    })
    expect(secondPass?.needsReplace).toBe(false)
    expect(replaceStateSpy).toHaveBeenCalledTimes(1)

    // 4. 在真实 jsdom window 上验证默认调用路径（清洗 URL 与污染 state 后恢复根路径）
    window.history.replaceState(
      { current: '/accounts?token=JSDOM_LEAK', secret: '123' },
      '',
      '/?outer=LEAK#/accounts?channel=chatgpt&q=secret',
    )
    const jsdomPass = sanitizeBrowserLocationBeforeRouter('/')
    expect(jsdomPass?.needsReplace).toBe(true)
    expect(jsdomPass?.migratedFromLegacyHash).toBe(true)
    expect(window.location.pathname).toBe('/accounts')
    expect(window.location.search).toBe('?channel=chatgpt')
    expect(window.location.hash).toBe('')
    expect(window.history.state).toBeNull()
    window.history.replaceState(null, '', '/')
  })

  it('UNMIGRATED_CONSOLE_ROUTES 在 C08 开放 /docs 后清零（全部 13 页与 22 旧路径已迁移）', () => {
    expect(F2_CONSOLE_ROUTES).toEqual([
      '/setup',
      '/login',
      '/',
      '/monitor',
      '/accounts',
    ])
    expect(F3_CONSOLE_ROUTES).toEqual([
      '/setup',
      '/login',
      '/',
      '/monitor',
      '/accounts',
      '/keys',
      '/proxy',
    ])
    expect(F4_CONSOLE_ROUTES).toEqual([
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
    ])

    const unmigratedPaths = Object.keys(UNMIGRATED_CONSOLE_ROUTES)
    // C08 开放 /docs 后，所有历史未迁路由已清零
    expect(unmigratedPaths).toHaveLength(0)
    for (const f4Path of F4_CONSOLE_ROUTES) {
      expect(unmigratedPaths).not.toContain(f4Path)
    }
    for (const migratedAll of [
      '/settings',
      '/settings/basic',
      '/settings/channels/chatgpt',
      '/settings/channels/vivify',
      '/settings/channels/igly',
      '/settings/api-docs',
      '/settings/image-errors',
      '/settings/security',
      '/settings/storage',
      '/settings/backup',
      '/backups',
      '/docs',
    ]) {
      expect(unmigratedPaths).not.toContain(migratedAll)
      expect(getUnmigratedRouteMeta(migratedAll)).toBeNull()
    }

    // /monitor、/keys、/proxy、/logs、/logs/tasks、/gallery、/debug 均不再属于未迁路由
    for (const migrated of [
      '/monitor',
      '/keys',
      '/proxy',
      '/logs',
      '/logs/tasks',
      '/gallery',
      '/debug',
    ]) {
      expect(getUnmigratedRouteMeta(migrated)).toBeNull()
    }
    expect(sanitizeRedirectTarget('/monitor')).toBe('/monitor')
    expect(sanitizeRedirectTarget('/monitor/?token=secret&a=1&a=2')).toBe(
      '/monitor',
    )
    expect(sanitizeRedirectTarget('/jovemage/monitor?secret=1', '/jovemage')).toBe(
      '/monitor',
    )
    expect(
      sanitizeRedirectTarget('/jovemage/jovemage/monitor', '/jovemage'),
    ).toBe('/')
    expect(parseLegacyHashTarget('#/monitor?secret=1')?.fullPath).toBe(
      '/monitor',
    )

    for (const mountBase of ['/', '/jovemage/']) {
      const prefix = mountBase === '/' ? '' : '/jovemage'
      const directMonitor = computeInitialSanitizedLocation({
        pathname: `${prefix}/monitor`,
        search: '?token=SECRET&foo=1&foo=2',
        hash: '#live-section',
        historyState: null,
        mountBase,
      })
      expect(directMonitor.target.valid).toBe(true)
      expect(directMonitor.target.name).toBe('monitor')
      expect(directMonitor.target.path).toBe('/monitor')
      expect(directMonitor.targetUrl).toBe(`${prefix}/monitor#live-section`)
      expect(JSON.stringify(directMonitor)).not.toContain('SECRET')

      const legacyMonitor = computeInitialSanitizedLocation({
        pathname: `${prefix}/`,
        search: '?outer=LEAK',
        hash: '#/monitor?token=HASH_SECRET',
        historyState: null,
        mountBase,
      })
      expect(legacyMonitor.migratedFromLegacyHash).toBe(true)
      expect(legacyMonitor.target.valid).toBe(true)
      expect(legacyMonitor.target.name).toBe('monitor')
      expect(legacyMonitor.targetUrl).toBe(`${prefix}/monitor`)
      expect(JSON.stringify(legacyMonitor)).not.toContain('LEAK')
      expect(JSON.stringify(legacyMonitor)).not.toContain('HASH_SECRET')
    }

    // 危险路径穿越一律归为非法拒绝，不匹配未迁元数据
    expect(safeTarget('/settings/../basic').unmigrated).toBeUndefined()
  })

  it('监控刷新间隔偏好支持 1..300 边界、四舍五入、非法回退 5 及旧 Vue 键只读兼容', () => {
    expect(DEFAULT_MONITOR_REFRESH_INTERVAL_SECS).toBe(5)
    expect(MIN_MONITOR_REFRESH_INTERVAL_SECS).toBe(1)
    expect(MAX_MONITOR_REFRESH_INTERVAL_SECS).toBe(300)

    expect(parseMonitorRefreshInterval(null)).toBe(5)
    expect(parseMonitorRefreshInterval(undefined)).toBe(5)
    expect(parseMonitorRefreshInterval('')).toBe(5)
    expect(parseMonitorRefreshInterval('   ')).toBe(5)
    expect(parseMonitorRefreshInterval('abc')).toBe(5)
    expect(parseMonitorRefreshInterval(Number.NaN)).toBe(5)
    expect(parseMonitorRefreshInterval(Number.POSITIVE_INFINITY)).toBe(5)
    expect(parseMonitorRefreshInterval('0')).toBe(1)
    expect(parseMonitorRefreshInterval(-10)).toBe(1)
    expect(parseMonitorRefreshInterval(0.4)).toBe(1)
    expect(parseMonitorRefreshInterval('12.6')).toBe(13)
    expect(parseMonitorRefreshInterval(999)).toBe(300)

    // 缺省返回 5
    expect(readMonitorRefreshIntervalPreference()).toBe(5)

    // 只读兼容旧 Vue 键 jovemage_monitor_refresh_interval_secs，不改写旧键
    window.localStorage.setItem('jovemage_monitor_refresh_interval_secs', '15')
    expect(readMonitorRefreshIntervalPreference()).toBe(15)
    expect(
      window.localStorage.getItem('jm-console:monitor-refresh-interval-secs'),
    ).toBeNull()

    // 旧键为坏值时回退 5
    window.localStorage.setItem('jovemage_monitor_refresh_interval_secs', 'bad')
    expect(readMonitorRefreshIntervalPreference()).toBe(5)

    // 写入仅落入隔离前缀键，绝不改写旧 Vue 键
    window.localStorage.setItem('jovemage_monitor_refresh_interval_secs', '20')
    writeMonitorRefreshIntervalPreference(42.4)
    expect(readMonitorRefreshIntervalPreference()).toBe(42)
    expect(
      window.localStorage.getItem('jm-console:monitor-refresh-interval-secs'),
    ).toBe('42')
    expect(
      window.localStorage.getItem('jovemage_monitor_refresh_interval_secs'),
    ).toBe('20')
  })

  it('分享链接与路由清洗绝不覆写四项历史偏好键', () => {
    window.localStorage.setItem('accounts-page-size', '50')
    window.localStorage.setItem('accounts-view-mode', 'single')
    window.localStorage.setItem('theme-mode', 'mono-dark')
    window.localStorage.setItem('sidebar-collapsed', '1')

    // 依次执行多种路由清洗（含 ?page=1、筛选链接、重复参数、旧 Hash、裸列表规范化）
    expect(sanitizeRedirectTarget('/accounts?page=1')).toBe(
      '/accounts?page_size=20',
    )
    expect(
      sanitizeLocationHref('/accounts?channel=vivify&page_size=100', '/', {
        normalizeAccountsPageSize: true,
      }),
    ).toBe('/accounts?channel=vivify&page_size=100')
    expect(
      sanitizeLocationHref('/accounts?channel=chatgpt&channel=vivify', '/', {
        normalizeAccountsPageSize: true,
      }),
    ).toBe('/accounts?page_size=20')
    expect(
      sanitizeLocationHref('/accounts', '/', {
        normalizeAccountsPageSize: true,
      }),
    ).toBe('/accounts?page_size=50')
    expect(
      computeInitialSanitizedLocation({
        pathname: '/',
        search: '',
        hash: '#/accounts?channel=igly&page_size=100',
        historyState: null,
        mountBase: '/',
        normalizeAccountsPageSize: true,
      }).targetUrl,
    ).toBe('/accounts?channel=igly&page_size=100')

    // 四项历史偏好键原封不动，且未意外写入 jm-console:* 隔离键
    expect(window.localStorage.getItem('accounts-page-size')).toBe('50')
    expect(window.localStorage.getItem('accounts-view-mode')).toBe('single')
    expect(window.localStorage.getItem('theme-mode')).toBe('mono-dark')
    expect(window.localStorage.getItem('sidebar-collapsed')).toBe('1')
    expect(window.localStorage.getItem('jm-console:accounts-page-size')).toBeNull()
    expect(window.localStorage.getItem('jm-console:accounts-view-mode')).toBeNull()
    expect(window.localStorage.getItem('jm-console:theme-mode')).toBeNull()
    expect(window.localStorage.getItem('jm-console:sidebar-collapsed')).toBeNull()
  })
})

describe('F3 /keys 与 /proxy 路由、密钥页长偏好及集中目标解析器', () => {
  beforeEach(() => {
    window.localStorage.clear()
  })

  it('keys-page-size 严格支持 10/20/50、只读兼容旧键且与 accounts-page-size 彻底隔离', () => {
    expect(ALLOWED_KEYS_PAGE_SIZES).toEqual([10, 20, 50])
    expect(DEFAULT_KEYS_PAGE_SIZE).toBe(10)

    // 严格数字与字符串解析
    expect(parseKeysPageSize(10)).toBe(10)
    expect(parseKeysPageSize(20)).toBe(20)
    expect(parseKeysPageSize(50)).toBe(50)
    expect(parseKeysPageSize('10')).toBe(10)
    expect(parseKeysPageSize('20')).toBe(20)
    expect(parseKeysPageSize('50')).toBe(50)
    for (const invalid of [
      null,
      undefined,
      '',
      ' 10 ',
      '010',
      '10.0',
      '1e1',
      0,
      15,
      25,
      100,
      '100',
      Number.NaN,
      Number.POSITIVE_INFINITY,
    ]) {
      expect(
        parseKeysPageSize(invalid as string | number | null | undefined),
        `应拒绝非法页长: ${String(invalid)}`,
      ).toBeNull()
    }

    // 缺省默认 10，不受 accounts-page-size 影响
    window.localStorage.setItem('accounts-page-size', '100')
    writeAccountsPageSizePreference(50)
    expect(readKeysPageSizePreference()).toBe(10)

    // 只读兼容旧 Vue 键 keys-page-size，不写隔离键
    window.localStorage.setItem('keys-page-size', '20')
    expect(readKeysPageSizePreference()).toBe(20)
    expect(window.localStorage.getItem('jm-console:keys-page-size')).toBeNull()

    // 旧键非法时安全回退 10
    window.localStorage.setItem('keys-page-size', '100')
    expect(readKeysPageSizePreference()).toBe(10)

    // 写入仅落入隔离前缀键 jm-console:keys-page-size，不改旧 keys-page-size 或 accounts-page-size
    window.localStorage.setItem('keys-page-size', '20')
    writeKeysPageSizePreference(50)
    expect(readKeysPageSizePreference()).toBe(50)
    expect(window.localStorage.getItem('jm-console:keys-page-size')).toBe('50')
    expect(window.localStorage.getItem('keys-page-size')).toBe('20')
    expect(window.localStorage.getItem('jm-console:accounts-page-size')).toBe('50')
    expect(window.localStorage.getItem('accounts-page-size')).toBe('100')
  })

  it('/keys 查询编解码严格白名单化，剥离 search/q/key/token/secret 与重复参数，并保留 ?page=1 / ?status=all 非裸语义', () => {
    window.localStorage.setItem('keys-page-size', '50')

    // 1. 裸 /keys 读偏好 50；带筛选或页码的分享链补默认 10 且不改偏好
    const bare = resolveNormalizedKeysSearch(parseKeysSearch({}))
    expect(bare).toEqual({ normalized: { page_size: 50 }, needsReplace: true })

    const filtered = resolveNormalizedKeysSearch(
      parseKeysSearch({ status: 'disabled', search: 'secret', q: 'sk-abc' }),
    )
    expect(filtered).toEqual({
      normalized: { status: 'disabled', page_size: 10 },
      needsReplace: true,
    })

    const paged = resolveNormalizedKeysSearch(parseKeysSearch({ page: '2' }))
    expect(paged).toEqual({
      normalized: { page: 2, page_size: 10 },
      needsReplace: true,
    })

    const explicitSize = resolveNormalizedKeysSearch(
      parseKeysSearch({ status: 'enabled', page: 3, page_size: 20 }),
    )
    expect(explicitSize).toEqual({
      normalized: { status: 'enabled', page: 3, page_size: 20 },
      needsReplace: false,
    })
    expect(readKeysPageSizePreference()).toBe(50)
    expect(window.localStorage.getItem('jm-console:keys-page-size')).toBeNull()

    // 2. buildKeysSearch 省略默认值
    expect(
      buildKeysSearch({ status: 'all', page: 1, pageSize: 20 }),
    ).toEqual({ page_size: 20 })
    expect(
      buildKeysSearch({ status: 'enabled', page: 2, pageSize: 50 }),
    ).toEqual({ status: 'enabled', page: 2, page_size: 50 })

    // 3. 剥离私有/敏感参数、非法值、前导零、重复参数与 int32 溢出页码
    expect(
      sanitizeRedirectTarget(
        '/keys?status=enabled&page=2&page_size=20&search=prod&q=sk-live&key=sk-123&token=abc&secret=xyz',
      ),
    ).toBe('/keys?status=enabled&page=2&page_size=20')

    expect(
      sanitizeRedirectTarget('/keys?status=enabled&status=disabled'),
    ).toBe('/keys')
    expect(sanitizeRedirectTarget('/keys?page=2&page=3')).toBe('/keys')
    expect(sanitizeRedirectTarget('/keys?page_size=10&page_size=20')).toBe(
      '/keys',
    )
    expect(
      sanitizeRedirectTarget('/keys?page_size=100&status=unknown&page=02'),
    ).toBe('/keys')

    const maxPageFor50 = Math.floor(MAX_INT32 / 50)
    expect(
      parseKeysSearch({ page: String(maxPageFor50), page_size: '50' }),
    ).toEqual({ page: maxPageFor50, page_size: 50 })
    expect(
      parseKeysSearch({ page: String(maxPageFor50 + 1), page_size: '50' }),
    ).toEqual({ page_size: 50 })
    expect(
      sanitizeRedirectTarget(`/keys?page=${maxPageFor50 + 1}&page_size=50`),
    ).toBe('/keys?page_size=50')
    expect(
      parseKeysSearch({
        status: ['enabled', 'disabled'],
        page: ['2', '3'],
        page_size: ['10', '20'],
      }),
    ).toEqual({})

    // 4. 显式 ?page=1 与 ?status=all 分享链保留非裸列表语义（固定补 page_size=10，不读偏好 50）
    expect(sanitizeRedirectTarget('/keys?page=1')).toBe('/keys?page_size=10')
    expect(sanitizeRedirectTarget('/keys?status=all')).toBe(
      '/keys?page_size=10',
    )
    expect(
      computeInitialSanitizedLocation({
        pathname: '/keys',
        search: '?page=1&search=leak',
        hash: '',
        historyState: null,
        mountBase: '/',
      }).targetUrl,
    ).toBe('/keys?page_size=10')
    expect(
      sanitizeLocationHref('/keys?status=all', '/', {
        normalizeKeysPageSize: true,
      }),
    ).toBe('/keys?page_size=10')
    expect(
      sanitizeLocationHref('/keys', '/', { normalizeKeysPageSize: true }),
    ).toBe('/keys?page_size=50')
    expect(window.localStorage.getItem('keys-page-size')).toBe('50')
    expect(window.localStorage.getItem('jm-console:keys-page-size')).toBeNull()
  })

  it('/proxy 严格剥离全部查询参数，并验证双基址、旧 Hash 与无害锚点', () => {
    expect(
      sanitizeRedirectTarget(
        '/proxy?config=1&node=n1&url=http://user:pass@1.2.3.4:8080&search=hk&q=1&token=abc',
      ),
    ).toBe('/proxy')
    expect(sanitizeRedirectTarget('/proxy/')).toBe('/proxy')
    expect(
      sanitizeRedirectTarget('/jovemage/proxy?node=1&secret=1', '/jovemage'),
    ).toBe('/proxy')
    expect(
      sanitizeRedirectTarget('/jovemage/jovemage/proxy', '/jovemage'),
    ).toBe('/')
    expect(
      sanitizeRedirectTarget(
        '/jovemage/keys?status=disabled&page=2&search=leak',
        '/jovemage',
      ),
    ).toBe('/keys?status=disabled&page=2')
    expect(
      sanitizeRedirectTarget('/jovemage/jovemage/keys?status=enabled', '/jovemage'),
    ).toBe('/')

    for (const mountBase of ['/', '/jovemage/']) {
      const prefix = mountBase === '/' ? '' : '/jovemage'

      // 1. /keys 直达 + 安全锚点 + 剥离敏感查询
      const directKeys = computeInitialSanitizedLocation({
        pathname: `${prefix}/keys`,
        search: '?status=enabled&page=2&page_size=20&key=sk-secret&search=foo',
        hash: '#keys-section',
        historyState: null,
        mountBase,
      })
      expect(directKeys.target.valid).toBe(true)
      expect(directKeys.target.name).toBe('keys')
      expect(directKeys.target.path).toBe('/keys')
      expect(directKeys.targetUrl).toBe(
        `${prefix}/keys?status=enabled&page=2&page_size=20#keys-section`,
      )
      expect(JSON.stringify(directKeys)).not.toContain('sk-secret')

      // 2. /proxy 直达 + 安全锚点 + 剥离全部查询
      const directProxy = computeInitialSanitizedLocation({
        pathname: `${prefix}/proxy`,
        search: '?group=g1&url=http://u:p@host:8080&search=x',
        hash: '#proxy-groups',
        historyState: null,
        mountBase,
      })
      expect(directProxy.target.valid).toBe(true)
      expect(directProxy.target.name).toBe('proxy')
      expect(directProxy.target.path).toBe('/proxy')
      expect(directProxy.targetUrl).toBe(`${prefix}/proxy#proxy-groups`)
      expect(JSON.stringify(directProxy)).not.toContain('host:8080')

      // 3. 危险 hash 片段在 /keys 和 /proxy 上被剥离
      for (const path of ['/keys', '/proxy']) {
        const dirtyHash = computeInitialSanitizedLocation({
          pathname: `${prefix}${path}`,
          search: '',
          hash: '#token=LEAK',
          historyState: null,
          mountBase,
        })
        expect(dirtyHash.needsReplace).toBe(true)
        expect(dirtyHash.targetUrl).toBe(`${prefix}${path}`)
      }

      // 4. 旧 Hash 书签 #/keys?... 与 #/proxy?... 忽略外层 query
      const legacyKeys = computeInitialSanitizedLocation({
        pathname: `${prefix}/`,
        search: '?outer=OUTER_LEAK&status=disabled',
        hash: '#/keys?status=enabled&page=3&search=INNER_LEAK',
        historyState: null,
        mountBase,
      })
      expect(legacyKeys.migratedFromLegacyHash).toBe(true)
      expect(legacyKeys.target.valid).toBe(true)
      expect(legacyKeys.target.name).toBe('keys')
      expect(legacyKeys.targetUrl).toBe(`${prefix}/keys?status=enabled&page=3`)
      expect(JSON.stringify(legacyKeys)).not.toContain('LEAK')

      const legacyProxy = computeInitialSanitizedLocation({
        pathname: `${prefix}/`,
        search: '?outer=OUTER_LEAK',
        hash: '#/proxy?node=1&secret=INNER_LEAK',
        historyState: null,
        mountBase,
      })
      expect(legacyProxy.migratedFromLegacyHash).toBe(true)
      expect(legacyProxy.target.valid).toBe(true)
      expect(legacyProxy.target.name).toBe('proxy')
      expect(legacyProxy.targetUrl).toBe(`${prefix}/proxy`)
      expect(JSON.stringify(legacyProxy)).not.toContain('LEAK')
    }
  })

  it('resolveTrustedRouterTarget 与 resolveConsoleNavDestination 统一解析五类可信目标并阻断非法回跳', () => {
    expect(resolveTrustedRouterTarget('/')).toEqual({ to: '/' })
    expect(resolveTrustedRouterTarget(null)).toEqual({ to: '/' })
    expect(resolveTrustedRouterTarget(undefined)).toEqual({ to: '/' })
    expect(resolveTrustedRouterTarget('/monitor?foo=bar')).toEqual({
      to: '/monitor',
    })
    expect(
      resolveTrustedRouterTarget(
        '/accounts?channel=vivify&status=limited&page=2&page_size=50&q=secret',
      ),
    ).toEqual({
      to: '/accounts',
      search: {
        channel: 'vivify',
        status: 'limited',
        page: 2,
        page_size: 50,
      },
    })
    expect(
      resolveTrustedRouterTarget(
        '/keys?status=enabled&page=2&page_size=20&search=secret&key=sk-123',
      ),
    ).toEqual({
      to: '/keys',
      search: { status: 'enabled', page: 2, page_size: 20 },
    })
    expect(resolveTrustedRouterTarget('/keys?page=1')).toEqual({
      to: '/keys',
      search: { page_size: 10 },
    })
    expect(
      resolveTrustedRouterTarget('/jovemage/keys?status=disabled', '/jovemage'),
    ).toEqual({
      to: '/keys',
      search: { status: 'disabled' },
    })
    expect(
      resolveTrustedRouterTarget(
        '/jovemage/proxy?node=1&secret=abc',
        '/jovemage',
      ),
    ).toEqual({ to: '/proxy' })

    // 公共页、外链、双前缀与未知路由统一落回 '/'
    for (const bad of [
      '/login?redirect=/keys',
      '/setup',
      'https://evil.example/keys',
      '/unknown-route',
      '/api/keys',
      '/jovemage/jovemage/keys',
    ]) {
      expect(resolveTrustedRouterTarget(bad, '/jovemage')).toEqual({ to: '/' })
    }

    // 导航目标映射
    expect(resolveConsoleNavDestination('/')).toEqual({ to: '/' })
    expect(resolveConsoleNavDestination('/monitor')).toEqual({ to: '/monitor' })
    expect(resolveConsoleNavDestination('/accounts')).toEqual({
      to: '/accounts',
      search: {},
    })
    expect(resolveConsoleNavDestination('/keys')).toEqual({
      to: '/keys',
      search: {},
    })
    expect(resolveConsoleNavDestination('/proxy')).toEqual({ to: '/proxy' })
  })
})

describe('F4 /logs、/logs/tasks、/gallery 与 /debug 路由白名单及查询清洗', () => {
  beforeEach(() => {
    window.localStorage.clear()
  })

  it('/logs 查询编解码与偏好归一化：兼容旧 limit/startDate/endDate，省略 type=call 且保留 type=all/account', () => {
    expect(DEFAULT_SYSTEM_LOGS_PAGE_SIZE).toBe(20)
    // 只读兼容旧键 system-log-limit，不覆写旧键
    window.localStorage.setItem('system-log-limit', '100')

    // 1. 裸 /logs 读偏好 100
    const bare = resolveNormalizedLogsSearch(parseLogsUrlSearch({}))
    expect(bare).toEqual({ normalized: { page_size: 100 }, needsReplace: true })

    // 2. 带参分享链补默认 20，不读取也不覆写偏好
    const withTypeAll = resolveNormalizedLogsSearch(
      parseLogsUrlSearch({ type: 'all', channel: 'chatgpt', q: 'secret' }),
    )
    expect(withTypeAll).toEqual({
      normalized: { type: 'all', channel: 'chatgpt', page_size: 20 },
      needsReplace: true,
    })

    const withTypeAccount = resolveNormalizedLogsSearch(
      parseLogsUrlSearch({ type: 'account', status: 'limited' }),
    )
    expect(withTypeAccount).toEqual({
      normalized: { type: 'account', status: 'limited', page_size: 20 },
      needsReplace: true,
    })

    // 3. 兼容旧 limit / startDate / endDate；显式 page_size 无需 replace
    const legacyParsed = parseLogsUrlSearch({
      limit: '50',
      startDate: '2026-12-01',
      endDate: '2026-12-05',
      type: 'call',
      q: 'secret',
    })
    expect(legacyParsed).toEqual({
      start_date: '2026-12-01',
      end_date: '2026-12-05',
      page_size: 50,
    })
    expect(resolveNormalizedLogsSearch(legacyParsed)).toEqual({
      normalized: legacyParsed,
      needsReplace: false,
    })

    // 规范键优先于旧别名
    expect(
      parseLogsUrlSearch({
        start_date: '2026-12-02',
        startDate: '2026-11-01',
        end_date: '2026-12-06',
        endDate: '2026-12-20',
        page_size: '200',
        limit: '50',
      }),
    ).toEqual({
      start_date: '2026-12-02',
      end_date: '2026-12-06',
      page_size: 200,
    })

    // 4. buildLogsUrlSearch：省略 type=call/all/page=1，保留 type=all/account，拦截非法与逆序日期
    expect(
      buildLogsUrlSearch({
        type: 'call',
        channel: 'all',
        status: 'all',
        page: 1,
        pageSize: 50,
      }),
    ).toEqual({ page_size: 50 })
    expect(
      buildLogsUrlSearch({
        type: 'all',
        channel: 'vivify',
        status: 'failed',
        startDate: '2026-12-01',
        endDate: '2026-12-05',
        page: 2,
        pageSize: 100,
      }),
    ).toEqual({
      type: 'all',
      channel: 'vivify',
      status: 'failed',
      start_date: '2026-12-01',
      end_date: '2026-12-05',
      page: 2,
      page_size: 100,
    })
    expect(
      buildLogsUrlSearch({
        type: 'account',
        startDate: '2026-12-10',
        endDate: '2026-12-01',
      }),
    ).toEqual({ type: 'account' })
    expect(
      buildLogsUrlSearch({
        startDate: '2026-02-30',
        endDate: '2026-12-05',
      }),
    ).toEqual({ end_date: '2026-12-05' })

    // 5. 偏好未被改写
    expect(readSystemLogsPageSizePreference()).toBe(100)
    expect(window.localStorage.getItem('system-log-limit')).toBe('100')
    expect(window.localStorage.getItem('jm-console:system-log-limit')).toBeNull()
  })

  it('/logs/tasks 与 /gallery 查询编解码与偏好归一化：严禁 task_id / resolution_token / status / search / tag 泄露', () => {
    expect(DEFAULT_IMAGE_TASKS_PAGE_SIZE).toBe(20)
    expect(DEFAULT_GALLERY_PAGE_SIZE).toBe(24)

    writeImageTasksPageSizePreference(100)
    window.localStorage.setItem('gallery-page-size', '96')

    // 1. /logs/tasks 裸列表读偏好 100，分享链补默认 20 且剔除敏感键与旧日志别名
    expect(
      resolveNormalizedImageTasksSearch(parseImageTasksUrlSearch({})),
    ).toEqual({
      normalized: { page_size: 100 },
      needsReplace: true,
    })

    const parsedTaskSearch = parseImageTasksUrlSearch({
      channel: 'igly',
      status: 'pending_verification',
      start_date: '2026-12-01',
      end_date: '2026-12-05',
      task_id: 'imgtask_SECRET_01',
      resolution_token: 'tok_SECRET_02',
      limit: '50',
      startDate: '2026-11-01',
    })
    expect(parsedTaskSearch).toEqual({
      channel: 'igly',
      status: 'pending_verification',
      start_date: '2026-12-01',
      end_date: '2026-12-05',
    })
    expect('task_id' in parsedTaskSearch).toBe(false)
    expect('resolution_token' in parsedTaskSearch).toBe(false)

    expect(resolveNormalizedImageTasksSearch(parsedTaskSearch)).toEqual({
      normalized: {
        channel: 'igly',
        status: 'pending_verification',
        start_date: '2026-12-01',
        end_date: '2026-12-05',
        page_size: 20,
      },
      needsReplace: true,
    })

    expect(
      buildImageTasksUrlSearch({
        channel: 'chatgpt',
        status: 'result_saved',
        startDate: '2024-02-29',
        endDate: '2024-02-29',
        page: 3,
        pageSize: 50,
      }),
    ).toEqual({
      channel: 'chatgpt',
      status: 'result_saved',
      start_date: '2024-02-29',
      end_date: '2024-02-29',
      page: 3,
      page_size: 50,
    })

    // 2. /gallery 裸列表读旧键偏好 96，分享链补默认 24 且彻底剔除 status/search/tag/task_id
    expect(resolveNormalizedGallerySearch(parseGalleryUrlSearch({}))).toEqual({
      normalized: { page_size: 96 },
      needsReplace: true,
    })

    const parsedGallerySearch = parseGalleryUrlSearch({
      channel: 'chatgpt',
      status: 'failed',
      search: 'secret-prompt',
      tag: 'private-tag',
      task_id: 'imgtask_SECRET',
      start_date: '2026-12-01',
      end_date: '2026-12-05',
    })
    expect(parsedGallerySearch).toEqual({
      channel: 'chatgpt',
      start_date: '2026-12-01',
      end_date: '2026-12-05',
    })
    expect('status' in parsedGallerySearch).toBe(false)
    expect('search' in parsedGallerySearch).toBe(false)
    expect('tag' in parsedGallerySearch).toBe(false)
    expect('task_id' in parsedGallerySearch).toBe(false)

    expect(resolveNormalizedGallerySearch(parsedGallerySearch)).toEqual({
      normalized: {
        channel: 'chatgpt',
        start_date: '2026-12-01',
        end_date: '2026-12-05',
        page_size: 24,
      },
      needsReplace: true,
    })

    expect(
      buildGalleryUrlSearch({
        channel: 'vivify',
        startDate: '2026-12-01',
        endDate: '2026-12-08',
        page: 2,
        pageSize: 48,
      }),
    ).toEqual({
      channel: 'vivify',
      start_date: '2026-12-01',
      end_date: '2026-12-08',
      page: 2,
      page_size: 48,
    })

    // 偏好均未被分享链覆写
    expect(readImageTasksPageSizePreference()).toBe(100)
    expect(readGalleryPageSizePreference()).toBe(96)
    expect(window.localStorage.getItem('gallery-page-size')).toBe('96')
    expect(window.localStorage.getItem('jm-console:gallery-page-size')).toBeNull()
  })

  it('重复键冲突、无效公历日期、逆序日期区间与 int32 页码溢出严格拦截', () => {
    // 1. 重复键冲突全部丢弃，禁止首值走私
    expect(
      sanitizeRedirectTarget('/logs?channel=chatgpt&channel=vivify'),
    ).toBe('/logs')
    expect(sanitizeRedirectTarget('/logs?operation=models&operation=image')).toBe(
      '/logs',
    )
    expect(sanitizeRedirectTarget('/logs?status=failed&status=limited')).toBe(
      '/logs',
    )
    expect(sanitizeRedirectTarget('/logs?page=2&page=3')).toBe('/logs')
    expect(sanitizeRedirectTarget('/logs?page_size=50&page_size=200')).toBe(
      '/logs',
    )
    expect(sanitizeRedirectTarget('/logs?limit=50&limit=200')).toBe('/logs')
    expect(
      sanitizeRedirectTarget(
        '/logs?start_date=2026-12-01&start_date=2026-12-02',
      ),
    ).toBe('/logs')
    // C04 生效后 /logs/tasks 统一归一至 /logs?operation=image（保留有效 channel，丢弃冲突 status）
    expect(
      sanitizeRedirectTarget(
        '/logs/tasks?status=failed&status=succeeded&channel=chatgpt',
      ),
    ).toBe('/logs?operation=image&channel=chatgpt')
    expect(
      sanitizeRedirectTarget('/gallery?channel=chatgpt&channel=igly&page=2'),
    ).toBe('/gallery?page=2')

    // 2. 无效公历日期（2026-02-30、平年 2025-02-29）与逆序区间清空整段
    expect(
      sanitizeRedirectTarget(
        '/logs?start_date=2026-02-30&end_date=2026-12-05',
      ),
    ).toBe('/logs?end_date=2026-12-05')
    expect(
      sanitizeRedirectTarget(
        '/logs/tasks?start_date=2025-02-29&end_date=2025-03-01',
      ),
    ).toBe('/logs?operation=image&end_date=2025-03-01')
    expect(
      sanitizeRedirectTarget(
        '/logs?start_date=2026-12-10&end_date=2026-12-01&channel=chatgpt',
      ),
    ).toBe('/logs?channel=chatgpt')
    expect(
      sanitizeRedirectTarget(
        '/logs/tasks?start_date=2026-12-10&end_date=2026-12-01',
      ),
    ).toBe('/logs?operation=image')
    expect(
      sanitizeRedirectTarget(
        '/gallery?start_date=2026-12-10&end_date=2026-12-01&channel=vivify',
      ),
    ).toBe('/gallery?channel=vivify')
    // 合法闰年与同日区间放行
    expect(
      sanitizeRedirectTarget(
        '/gallery?start_date=2024-02-29&end_date=2024-02-29',
      ),
    ).toBe('/gallery?start_date=2024-02-29&end_date=2024-02-29')

    // 3. int32 页码溢出校验（覆盖 logs 500 / /logs/tasks 兼容归一 100→200 / gallery 96）
    const maxLogsPage = Math.floor(MAX_INT32 / 500)
    expect(
      sanitizeRedirectTarget(`/logs?page=${maxLogsPage}&limit=500`),
    ).toBe(`/logs?page=${maxLogsPage}&page_size=500`)
    expect(
      sanitizeRedirectTarget(`/logs?page=${maxLogsPage + 1}&limit=500`),
    ).toBe('/logs?page_size=500')

    const maxMappedTasksPage = Math.floor(MAX_INT32 / 200)
    expect(
      sanitizeRedirectTarget(
        `/logs/tasks?page=${maxMappedTasksPage}&page_size=100`,
      ),
    ).toBe(`/logs?operation=image&page=${maxMappedTasksPage}&page_size=200`)
    expect(
      sanitizeRedirectTarget(
        `/logs/tasks?page=${maxMappedTasksPage + 1}&page_size=100`,
      ),
    ).toBe('/logs?operation=image&page_size=200')

    const maxGalleryPage = Math.floor(MAX_INT32 / 96)
    expect(
      sanitizeRedirectTarget(`/gallery?page=${maxGalleryPage}&page_size=96`),
    ).toBe(`/gallery?page=${maxGalleryPage}&page_size=96`)
    expect(
      sanitizeRedirectTarget(
        `/gallery?page=${maxGalleryPage + 1}&page_size=96`,
      ),
    ).toBe('/gallery?page_size=96')
  })

  it('显式仅带默认列表参数保留非裸列表语义（补默认 page_size 且不误读个人偏好）', () => {
    writeCallsPageSizePreference(200)
    writeImageTasksPageSizePreference(100)
    writeGalleryPageSizePreference(96)

    // 1. sanitizeRedirectTarget 补齐默认 page_size（C04 /logs 与 /logs/tasks 默认 50，/gallery 默认 24）
    expect(sanitizeRedirectTarget('/logs?operation=all')).toBe(
      '/logs?page_size=50',
    )
    expect(sanitizeRedirectTarget('/logs?page=1')).toBe('/logs?page_size=50')
    expect(sanitizeRedirectTarget('/logs?channel=all')).toBe(
      '/logs?page_size=50',
    )
    expect(sanitizeRedirectTarget('/logs?status=all')).toBe(
      '/logs?page_size=50',
    )
    expect(sanitizeRedirectTarget('/logs/tasks?status=all')).toBe(
      '/logs?operation=image&page_size=50',
    )
    expect(sanitizeRedirectTarget('/logs/tasks?channel=all')).toBe(
      '/logs?operation=image&page_size=50',
    )
    expect(sanitizeRedirectTarget('/logs/tasks?page=1')).toBe(
      '/logs?operation=image&page_size=50',
    )
    expect(sanitizeRedirectTarget('/gallery?channel=all')).toBe(
      '/gallery?page_size=24',
    )
    expect(sanitizeRedirectTarget('/gallery?page=1')).toBe(
      '/gallery?page_size=24',
    )

    // 2. 开启 normalize*PageSize 时：裸列表读个人偏好，带默认或冲突受管参数的深链固定读默认页长
    expect(
      sanitizeLocationHref('/logs', '/', { normalizeLogsPageSize: true }),
    ).toBe('/logs?page_size=200')
    expect(
      sanitizeLocationHref('/logs?operation=all', '/', {
        normalizeLogsPageSize: true,
      }),
    ).toBe('/logs?page_size=50')
    expect(
      sanitizeLocationHref('/logs?channel=chatgpt&channel=vivify', '/', {
        normalizeLogsPageSize: true,
      }),
    ).toBe('/logs?page_size=50')
    expect(
      sanitizeLocationHref('/logs?q=secret', '/', {
        normalizeLogsPageSize: true,
      }),
    ).toBe('/logs?page_size=200')

    // 裸 /logs/tasks 映射至 /logs?operation=image 并尊重本地调用日志页长偏好 200
    expect(
      sanitizeLocationHref('/logs/tasks', '/', {
        normalizeLogsPageSize: true,
      }),
    ).toBe('/logs?operation=image&page_size=200')
    expect(
      sanitizeLocationHref('/logs/tasks?status=all&task_id=SECRET', '/', {
        normalizeLogsPageSize: true,
      }),
    ).toBe('/logs?operation=image&page_size=50')

    expect(
      sanitizeLocationHref('/gallery', '/', { normalizeGalleryPageSize: true }),
    ).toBe('/gallery?page_size=96')
    expect(
      sanitizeLocationHref('/gallery?channel=all&search=cat&tag=v1', '/', {
        normalizeGalleryPageSize: true,
      }),
    ).toBe('/gallery?page_size=24')

    // 3. 复用 normalizeAccountsPageSize 总开关（router.ts 透传契约）
    expect(
      sanitizeLocationHref('/logs', '/', { normalizeAccountsPageSize: true }),
    ).toBe('/logs?page_size=200')
    expect(
      sanitizeLocationHref('/logs/tasks', '/', {
        normalizeAccountsPageSize: true,
      }),
    ).toBe('/logs?operation=image&page_size=200')
    expect(
      sanitizeLocationHref('/gallery', '/', {
        normalizeAccountsPageSize: true,
      }),
    ).toBe('/gallery?page_size=96')

    // 偏好完好无损
    expect(readCallsPageSizePreference()).toBe(200)
    expect(readImageTasksPageSizePreference()).toBe(100)
    expect(readGalleryPageSizePreference()).toBe(96)
  })

  it('支持根路径、单段前缀 /jovemage/ 与多段前缀 /ops/jovemage/ 直达、旧 Hash 迁移与双前缀拒绝', () => {
    const mountBases = ['/', '/jovemage/', '/ops/jovemage/'] as const

    for (const mountBase of mountBases) {
      const prefix = mountBase === '/' ? '' : mountBase.slice(0, -1)

      // 1. /logs 直达 + 旧参数迁移 + 安全锚点 + 剥离敏感参数
      const directLogs = computeInitialSanitizedLocation({
        pathname: `${prefix}/logs`,
        search:
          '?limit=50&startDate=2026-12-01&endDate=2026-12-05&q=SECRET_Q&task_id=SECRET_TID&call_id=SECRET_CID',
        hash: '#logs-panel',
        historyState: null,
        mountBase,
      })
      expect(directLogs.target.valid).toBe(true)
      expect(directLogs.target.name).toBe('logs')
      expect(directLogs.target.path).toBe('/logs')
      expect(directLogs.targetUrl).toBe(
        `${prefix}/logs?start_date=2026-12-01&end_date=2026-12-05&page_size=50#logs-panel`,
      )
      expect(JSON.stringify(directLogs)).not.toContain('SECRET_')

      // 2. /logs/tasks 直达（含尾斜杠归一）自动映射至 /logs?operation=image 并剥离 task_id/resolution_token
      const directTasks = computeInitialSanitizedLocation({
        pathname: `${prefix}/logs/tasks/`,
        search:
          '?status=pending_verification&task_id=task-secret&resolution_token=res-tok',
        hash: '#task-list',
        historyState: null,
        mountBase,
      })
      expect(directTasks.target.valid).toBe(true)
      expect(directTasks.target.name).toBe('logs')
      expect(directTasks.target.path).toBe('/logs')
      expect(directTasks.target.aliasedFrom).toBe('/logs/tasks')
      expect(directTasks.targetUrl).toBe(
        `${prefix}/logs?operation=image&status=pending_verification#task-list`,
      )
      expect(JSON.stringify(directTasks)).not.toContain('task-secret')
      expect(JSON.stringify(directTasks)).not.toContain('res-tok')

      // 3. /gallery 直达 + 剥离 status/tag/search/task_id
      const directGallery = computeInitialSanitizedLocation({
        pathname: `${prefix}/gallery`,
        search:
          '?channel=chatgpt&status=failed&tag=secret-tag&search=secret-q&task_id=t-secret',
        hash: '#gallery-grid',
        historyState: null,
        mountBase,
      })
      expect(directGallery.target.valid).toBe(true)
      expect(directGallery.target.name).toBe('gallery')
      expect(directGallery.target.path).toBe('/gallery')
      expect(directGallery.targetUrl).toBe(
        `${prefix}/gallery?channel=chatgpt#gallery-grid`,
      )
      expect(JSON.stringify(directGallery)).not.toContain('secret')
      expect(JSON.stringify(directGallery)).not.toContain('failed')

      // 4. /debug 零查询参数，彻底剥离 task_id/resolution_token/prompt/key
      const directDebug = computeInitialSanitizedLocation({
        pathname: `${prefix}/debug/`,
        search:
          '?task_id=t1&resolution_token=tok-secret&prompt=cat-secret&key=sk-secret',
        hash: '#diag-panel',
        historyState: null,
        mountBase,
      })
      expect(directDebug.target.valid).toBe(true)
      expect(directDebug.target.name).toBe('debug')
      expect(directDebug.target.path).toBe('/debug')
      expect(directDebug.targetUrl).toBe(`${prefix}/debug#diag-panel`)
      expect(JSON.stringify(directDebug)).not.toContain('secret')
      expect(JSON.stringify(directDebug)).not.toContain('resolution_token')

      // 5. 四条旧 Hash 书签在根入口单次迁移，绝不合并外层 query
      const legacyLogs = computeInitialSanitizedLocation({
        pathname: `${prefix}/`,
        search: '?task_id=OUTER_SECRET&channel=igly',
        hash: '#/logs?limit=50&startDate=2026-12-01&endDate=2026-12-05&q=INNER_SECRET',
        historyState: null,
        mountBase,
      })
      expect(legacyLogs.migratedFromLegacyHash).toBe(true)
      expect(legacyLogs.targetUrl).toBe(
        `${prefix}/logs?start_date=2026-12-01&end_date=2026-12-05&page_size=50`,
      )
      expect(JSON.stringify(legacyLogs)).not.toContain('SECRET')

      const legacyTasks = computeInitialSanitizedLocation({
        pathname: `${prefix}/`,
        search: '?outer=OUTER_SECRET',
        hash: '#/logs/tasks?status=pending_verification&task_id=task-secret',
        historyState: null,
        mountBase,
      })
      expect(legacyTasks.migratedFromLegacyHash).toBe(true)
      expect(legacyTasks.targetUrl).toBe(
        `${prefix}/logs?operation=image&status=pending_verification`,
      )
      expect(JSON.stringify(legacyTasks)).not.toContain('secret')
      expect(JSON.stringify(legacyTasks)).not.toContain('SECRET')

      const legacyGallery = computeInitialSanitizedLocation({
        pathname: `${prefix}/`,
        search: '?outer=OUTER_SECRET',
        hash: '#/gallery?channel=chatgpt&status=failed&tag=secret&search=abc',
        historyState: null,
        mountBase,
      })
      expect(legacyGallery.migratedFromLegacyHash).toBe(true)
      expect(legacyGallery.targetUrl).toBe(`${prefix}/gallery?channel=chatgpt`)
      expect(JSON.stringify(legacyGallery)).not.toContain('secret')
      expect(JSON.stringify(legacyGallery)).not.toContain('SECRET')

      const legacyDebug = computeInitialSanitizedLocation({
        pathname: `${prefix}/`,
        search: '?prompt=OUTER_PROMPT',
        hash: '#/debug?task_id=t1&resolution_token=tok&prompt=INNER_PROMPT&key=sk-1',
        historyState: null,
        mountBase,
      })
      expect(legacyDebug.migratedFromLegacyHash).toBe(true)
      expect(legacyDebug.targetUrl).toBe(`${prefix}/debug`)
      expect(JSON.stringify(legacyDebug)).not.toContain('PROMPT')
      expect(JSON.stringify(legacyDebug)).not.toContain('resolution_token')

      // 6. 非根路径上的旧 Hash 不覆盖 History 路径，危险 hash 被剥离
      const nonRootTasksHash = computeInitialSanitizedLocation({
        pathname: `${prefix}/logs/tasks`,
        search: '?status=failed',
        hash: '#/login?redirect=/debug',
        historyState: null,
        mountBase,
      })
      expect(nonRootTasksHash.migratedFromLegacyHash).toBe(false)
      expect(nonRootTasksHash.targetUrl).toBe(
        `${prefix}/logs?operation=image&status=failed`,
      )

      // 7. 反代前缀场景下拒绝双前缀直达与双前缀登录回跳
      if (prefix) {
        for (const routePath of ['/logs', '/logs/tasks', '/gallery', '/debug']) {
          const doubleDirect = computeInitialSanitizedLocation({
            pathname: `${prefix}${prefix}${routePath}`,
            search: '?channel=chatgpt',
            hash: '',
            historyState: null,
            mountBase,
          })
          expect(doubleDirect.target.valid).toBe(false)
          expect(doubleDirect.targetUrl).toBe(`${prefix}/`)

          expect(
            sanitizeRedirectTarget(`${prefix}${routePath}`, mountBase),
          ).toBe(routePath === '/logs/tasks' ? '/logs?operation=image' : routePath)
          expect(
            sanitizeRedirectTarget(`${prefix}${prefix}${routePath}`, mountBase),
          ).toBe('/')

          const loginDoubleRedirect = computeInitialSanitizedLocation({
            pathname: `${prefix}/login`,
            search: `?redirect=${encodeURIComponent(`${prefix}${prefix}${routePath}`)}`,
            hash: '',
            historyState: null,
            mountBase,
          })
          expect(loginDoubleRedirect.targetUrl).toBe(`${prefix}/login`)
        }
      }
    }
  })

  it('登录回跳、集中目标解析器与 history.state 清洗覆盖全部 F4 路由且零敏感残留', () => {
    // 1. /login?redirect 清洗 F4 路由（/logs/tasks 同步归一至 /logs?operation=image）并剥离敏感参数
    const loginToTasks = computeInitialSanitizedLocation({
      pathname: '/ops/jovemage/login',
      search: `?redirect=${encodeURIComponent('/ops/jovemage/logs/tasks?status=pending_verification&task_id=SECRET_TID&resolution_token=SECRET_TOK')}`,
      hash: '#task_id=HASH_SECRET',
      historyState: null,
      mountBase: '/ops/jovemage/',
    })
    expect(loginToTasks.target.name).toBe('login')
    expect(loginToTasks.target.query).toEqual({
      redirect: '/logs?operation=image&status=pending_verification',
    })
    expect(loginToTasks.targetUrl).toBe(
      '/ops/jovemage/login?redirect=%2Flogs%3Foperation%3Dimage%26status%3Dpending_verification',
    )
    expect(JSON.stringify(loginToTasks)).not.toContain('SECRET')

    expect(
      parseLoginSearch(
        {
          redirect:
            '/jovemage/debug?task_id=t1&resolution_token=tok&prompt=secret&key=sk-1',
        },
        '/jovemage',
      ),
    ).toEqual({ redirect: '/debug' })

    // 2. resolveTrustedRouterTarget 覆盖全部 F4 / C04 路由
    expect(
      resolveTrustedRouterTarget(
        '/logs?operation=image&channel=chatgpt&line=codex&limit=200&startDate=2026-12-01&endDate=2026-12-05&q=secret&call_id=secret-call',
      ),
    ).toEqual({
      to: '/logs',
      search: {
        operation: 'image',
        channel: 'chatgpt',
        line: 'codex',
        start_date: '2026-12-01',
        end_date: '2026-12-05',
        page_size: 200,
      },
    })
    expect(resolveTrustedRouterTarget('/logs?operation=all')).toEqual({
      to: '/logs',
      search: { page_size: 50 },
    })
    expect(
      resolveTrustedRouterTarget(
        '/jovemage/logs/tasks?status=pending_verification&task_id=secret&resolution_token=tok',
        '/jovemage',
      ),
    ).toEqual({
      to: '/logs',
      search: { operation: 'image', status: 'pending_verification' },
    })
    expect(resolveTrustedRouterTarget('/logs/tasks?status=all')).toEqual({
      to: '/logs',
      search: { operation: 'image', page_size: 50 },
    })
    expect(
      resolveTrustedRouterTarget(
        '/ops/jovemage/gallery?channel=chatgpt&status=failed&tag=secret&search=abc&page=2&page_size=48',
        '/ops/jovemage/',
      ),
    ).toEqual({
      to: '/gallery',
      search: { channel: 'chatgpt', page: 2, page_size: 48 },
    })
    expect(resolveTrustedRouterTarget('/gallery?channel=all')).toEqual({
      to: '/gallery',
      search: { page_size: 24 },
    })
    expect(
      resolveTrustedRouterTarget(
        '/debug?task_id=t1&resolution_token=tok&prompt=secret&key=sk-1',
      ),
    ).toEqual({ to: '/debug' })

    // 3. resolveConsoleNavDestination 映射全部 F4 / C04 导航项（/logs/tasks 归一至 /logs）
    expect(resolveConsoleNavDestination('/logs')).toEqual({
      to: '/logs',
      search: {},
    })
    expect(resolveConsoleNavDestination('/logs/tasks')).toEqual({
      to: '/logs',
      search: { operation: 'image' },
    })
    expect(resolveConsoleNavDestination('/gallery')).toEqual({
      to: '/gallery',
      search: {},
    })
    expect(resolveConsoleNavDestination('/debug')).toEqual({ to: '/debug' })

    // 4. 浏览器启动预清洗：/logs/tasks 归一至 /logs?operation=image&...，确保敏感参数不残留于 URL 与 history.state
    window.history.replaceState(
      {
        task_id: 'STATE_TASK_SECRET',
        resolution_token: 'STATE_TOKEN_SECRET',
        search: 'STATE_SEARCH_SECRET',
        tag: 'STATE_TAG_SECRET',
        prompt: 'STATE_PROMPT_SECRET',
        current: '/debug?task_id=OLD_SECRET',
      },
      '',
      '/logs/tasks?status=pending_verification&task_id=URL_TASK_SECRET&resolution_token=URL_TOKEN_SECRET#prompt=HASH_PROMPT_SECRET',
    )
    const cleaned = sanitizeBrowserLocationBeforeRouter('/')
    expect(cleaned?.needsReplace).toBe(true)
    expect(window.location.pathname).toBe('/logs')
    expect(window.location.search).toBe(
      '?operation=image&status=pending_verification',
    )
    expect(window.location.hash).toBe('')
    expect(window.history.state).toBeNull()
    expect(JSON.stringify(cleaned)).not.toContain('SECRET')

    // 二次幂等
    const second = sanitizeBrowserLocationBeforeRouter('/')
    expect(second?.needsReplace).toBe(false)
    window.history.replaceState(null, '', '/')

    // 5. 拒绝 F4 子路径穿越、编码分隔符与未注册子路径
    for (const badPath of [
      '/logs/tasks/extra',
      '/logs/./tasks',
      '/logs/../api/logs',
      '/logs%2ftasks',
      '/gallery/item-1',
      '/debug/extra',
    ]) {
      expect(
        sanitizeRedirectTarget(badPath),
        `应拒绝非法 F4 变体路径: ${badPath}`,
      ).toBe('/')
    }
  })

  it('A02：双基址（/ 与 /jovemage/）完整验证旧 22 路径、新增子路由、别名归一化、/logs/tasks 映射与安全拒绝', () => {
    const fullRegistry = createFullV1ConsoleNavRegistry()

    for (const mountBase of ['/', '/jovemage/']) {
      const prefix = mountBase === '/' ? '' : '/jovemage'

      // 1. 全开放态下旧 22 条路径与新增子路由全部按矩阵落点且无前缀丢失或叠加
      for (const mapping of LEGACY_22_PATH_MAPPINGS) {
        const res = computeInitialSanitizedLocation({
          pathname:
            mapping.legacyPath === '/'
              ? `${prefix}/`
              : `${prefix}${mapping.legacyPath}`,
          search: '',
          hash: '',
          historyState: null,
          mountBase,
          registry: fullRegistry,
        })
        expect(
          res.target.valid,
          `${mountBase} 下 ${mapping.legacyPath} 应合法`,
        ).toBe(true)
        expect(res.target.path).toBe(mapping.targetPath)
        const expectedUrl =
          mapping.legacyPath === '/logs/tasks'
            ? `${prefix}/logs?operation=image`
            : mapping.targetPath === '/'
              ? `${prefix}/`
              : `${prefix}${mapping.targetPath}`
        expect(res.targetUrl).toBe(expectedUrl)
        expect(res.targetUrl).not.toContain('/jovemage/jovemage')
      }

      // 2. 新增子路由 /storage/sync、/storage/maintenance、/task-logs、/backups、/docs 均剥离敏感参数
      for (const newPath of [
        '/storage',
        '/storage/sync',
        '/storage/maintenance',
        '/task-logs',
        '/backups',
        '/docs',
      ]) {
        const clean = sanitizeLocationHref(
          `${prefix}${newPath}?token=SECRET&task_id=t1&password=123`,
          mountBase,
          { registry: fullRegistry },
        )
        expect(clean).toBe(`${prefix}${newPath}`)
        expect(clean).not.toContain('SECRET')
        expect(clean).not.toContain('task_id')
      }

      // 3. C04 切换后 `/logs/tasks` 仅映射至 `/logs` 并归一化状态/日期/旧页长（20→50、100→200），绝不映射到 `/task-logs`
      const mappedSucceeded = safeTarget(
        `${prefix}/logs/tasks?channel=chatgpt&status=succeeded&start_date=2026-12-01&end_date=2026-12-30&page=2&page_size=100&task_id=SECRET`,
        {
          basePath: mountBase,
          registry: fullRegistry,
        },
      )
      expect(mappedSucceeded.valid).toBe(true)
      expect(mappedSucceeded.path).toBe('/logs')
      expect(mappedSucceeded.path).not.toBe('/task-logs')
      expect(mappedSucceeded.aliasedFrom).toBe('/logs/tasks')
      expect(mappedSucceeded.query).toEqual({
        operation: 'image',
        channel: 'chatgpt',
        status: 'succeeded',
        start_date: '2026-12-01',
        end_date: '2026-12-30',
        page: '2',
        page_size: '200',
      })
      expect(mappedSucceeded.unmappedParams).toBeUndefined()
      expect(mappedSucceeded.normalizedNotes).toEqual([
        '每页条数已从 100 归一为 200',
      ])
      expect(mappedSucceeded.strippedSensitiveCount).toBe(1)
      expect(mappedSucceeded.fullPath).not.toContain('SECRET')

      // pending_verification 在 C04 调用日志中原生支持，直接映射且保留 operation=image
      const mappedPending = safeTarget(
        `${prefix}/logs/tasks?channel=vivify&status=pending_verification&page=1`,
        {
          basePath: mountBase,
          registry: fullRegistry,
        },
      )
      expect(mappedPending.valid).toBe(true)
      expect(mappedPending.path).toBe('/logs')
      expect(mappedPending.query).toEqual({
        operation: 'image',
        channel: 'vivify',
        status: 'pending_verification',
        page_size: '50',
      })
      expect(mappedPending.unmappedParams).toBeUndefined()

      // 不可映射执行状态（如 submitting）与非法页长（如 25）显式记录提示并安全归一，补默认 page_size=50，且绝不回显原始页长数值
      const mappedOnlyUnmapped = safeTarget(
        `${prefix}/logs/tasks?status=submitting&page_size=25`,
        {
          basePath: mountBase,
          registry: fullRegistry,
        },
      )
      expect(mappedOnlyUnmapped.valid).toBe(true)
      expect(mappedOnlyUnmapped.path).toBe('/logs')
      expect(mappedOnlyUnmapped.query).toEqual({
        operation: 'image',
        page_size: '50',
      })
      expect(mappedOnlyUnmapped.unmappedParams).toEqual([
        'status:submitting',
        'page_size:invalid',
      ])
      expect(mappedOnlyUnmapped.normalizedNotes).toContain(
        '旧链接中的每页条数不在支持范围，已回落为默认 50',
      )
      expect(JSON.stringify(mappedOnlyUnmapped)).not.toContain('25')

      // 裸 /logs/tasks 启用 normalizeLogsPageSize 时尊重本地日志页长偏好（只读兼容旧 system-log-limit）
      window.localStorage.setItem('jm-console:system-log-limit', '200')
      const mappedBarePref = safeTarget(`${prefix}/logs/tasks`, {
        basePath: mountBase,
        registry: fullRegistry,
        normalizeLogsPageSize: true,
      })
      expect(mappedBarePref.valid).toBe(true)
      expect(mappedBarePref.path).toBe('/logs')
      expect(mappedBarePref.query).toEqual({
        operation: 'image',
        page_size: '200',
      })
      window.localStorage.clear()

      // 4. 非法外链、双前缀、点段、编码分隔符与重复键一律安全拒绝或剥离
      for (const dangerous of [
        'https://evil.example/settings/basic',
        '//evil.example/storage',
        `${prefix}/settings/../api/settings`,
        `${prefix}/storage%2fsync`,
        `${prefix}/settings%5cbackup`,
        '/jovemage/jovemage/backups',
      ]) {
        expect(
          sanitizeRedirectTarget(dangerous, mountBase, fullRegistry),
          `应拒绝危险目标: ${dangerous}`,
        ).toBe('/')
      }
    }
  })

  it('C04：/logs 调用日志 URL 白名单、50/200/500 页长偏好兼容与 /logs/tasks 映射严格防泄密', () => {
    window.localStorage.clear()
    expect(ALLOWED_CALLS_PAGE_SIZES).toEqual([50, 200, 500])
    expect(DEFAULT_CALLS_PAGE_SIZE).toBe(50)

    // 旧 system-log-limit 只读迁移：20 -> 50，100 -> 200，500 -> 500
    window.localStorage.setItem('jm-console:system-log-limit', '100')
    expect(readCallsPageSizePreference()).toBe(200)
    expect(window.localStorage.getItem('jm-console:calls-page-size')).toBeNull()
    writeCallsPageSizePreference(500)
    expect(readCallsPageSizePreference()).toBe(500)
    expect(window.localStorage.getItem('jm-console:system-log-limit')).toBe('100')

    // 裸 /logs 采纳偏好 500；带筛选分享链默认 50 不覆盖偏好
    const bare = resolveNormalizedCallsSearch(parseCallsUrlSearch({}))
    expect(bare.needsReplace).toBe(true)
    expect(bare.normalized.page_size).toBe(500)

    const filtered = resolveNormalizedCallsSearch(
      parseCallsUrlSearch({ operation: 'image', status: 'failed' }),
    )
    expect(filtered.needsReplace).toBe(true)
    expect(filtered.normalized).toEqual({
      operation: 'image',
      status: 'failed',
      page_size: 50,
    })

    // 白名单编解码：严格剥离 call_id / request_id / trace_id / task_id / api_key_id / account_id / q
    const parsed = parseCallsUrlSearch({
      operation: 'edit',
      channel: 'chatgpt',
      line: 'codex',
      status: 'pending_verification',
      http_status: '504',
      min_duration_ms: '15000',
      start_date: '2026-12-01',
      end_date: '2026-12-10',
      page: '3',
      page_size: '200',
      call_id: 'call-secret',
      request_id: 'req-secret',
      trace_id: 'trace-secret',
      task_id: 'task-secret',
      api_key_id: 'key-secret',
      account_id: 'acct-secret',
      q: 'prompt-secret',
    })
    expect(parsed).toEqual({
      operation: 'edit',
      channel: 'chatgpt',
      line: 'codex',
      status: 'pending_verification',
      http_status: 504,
      min_duration_ms: 15000,
      start_date: '2026-12-01',
      end_date: '2026-12-10',
      page: 3,
      page_size: 200,
    })
    expect(JSON.stringify(parsed)).not.toContain('secret')

    // 非 chatgpt 渠道不放行 line 参数
    expect(
      buildCallsUrlSearch({
        channel: 'vivify',
        line: 'codex',
        pageSize: 50,
      }),
    ).toEqual({
      channel: 'vivify',
      page_size: 50,
    })

    // mapLegacyImageTasksSearchToCalls：20->50、unmapped 记录不含敏感值
    const mapped = mapLegacyImageTasksSearchToCalls(
      '?status=submitting&page_size=20&channel=igly&task_id=SECRET_T&resolution_token=SECRET_R',
    )
    expect(mapped.query).toEqual({
      operation: 'image',
      channel: 'igly',
      page_size: '50',
    })
    expect(mapped.unmappedParams).toEqual(['status:submitting'])
    expect(mapped.normalizedNotes).toEqual([
      '旧任务状态 submitting 无一一对应调用结果，已放宽为全部图片结果',
      '每页条数已从 20 归一为 50',
    ])
    expect(mapped.strippedSensitiveCount).toBe(2)
    expect(JSON.stringify(mapped)).not.toContain('SECRET')

    // W6：任意非法/非数字/超大/重复 page_size 均记录 page_size:invalid 与固定安全文案，绝不回显原始值
    for (const rawQs of [
      '?page_size=not_a_number_secret',
      '?page_size=999999999',
      '?page_size=25',
      '?page_size=-10',
      '?page_size=50&page_size=200',
    ]) {
      const res = mapLegacyImageTasksSearchToCalls(rawQs)
      expect(res.unmappedParams).toEqual(['page_size:invalid'])
      expect(res.normalizedNotes).toEqual([
        '旧链接中的每页条数不在支持范围，已回落为默认 50',
      ])
      expect(JSON.stringify(res)).not.toContain('not_a_number_secret')
      expect(JSON.stringify(res)).not.toContain('999999999')
      expect(JSON.stringify(res)).not.toContain('25')
    }
  })

  it('C03：/task-logs URL 白名单严格放行安全筛选与 50/200/500 页长，严禁 operation_id / target_id / q / idempotency_key 入 URL', () => {
    window.localStorage.clear()
    expect(readTaskLogsPageSizePreference()).toBe(50)
    writeTaskLogsPageSizePreference(200)
    expect(readTaskLogsPageSizePreference()).toBe(200)

    // 裸 /task-logs 采纳本地页长偏好 200；携带过滤参数且无显式 page_size 时补默认 50 不覆盖偏好
    const bare = resolveNormalizedTaskLogsSearch(parseTaskLogsUrlSearch({}))
    expect(bare.needsReplace).toBe(true)
    expect(bare.normalized.page_size).toBe(200)

    const filtered = resolveNormalizedTaskLogsSearch(
      parseTaskLogsUrlSearch({
        module: 'keys',
        status: 'active',
        actor_type: 'admin',
        start_date: '2026-12-01',
        end_date: '2026-12-30',
        operation_id: 'op_secret_123',
        target_id: 'key_secret_456',
        target_type: 'api_key',
        q: 'keyword_secret',
        idempotency_key: 'idem_secret',
      }),
    )
    expect(filtered.needsReplace).toBe(true)
    expect(filtered.normalized).toEqual({
      module: 'keys',
      status: 'active',
      actor_type: 'admin',
      start_date: '2026-12-01',
      end_date: '2026-12-30',
      page_size: 50,
    })
    expect(readTaskLogsPageSizePreference()).toBe(200)

    // 反序日期清空整段区间，非 50/200/500 页长丢弃
    expect(
      parseTaskLogsUrlSearch({
        start_date: '2026-12-31',
        end_date: '2026-12-01',
        page_size: '25',
      }),
    ).toEqual({})

    expect(
      buildTaskLogsUrlSearch({
        module: 'auth',
        status: 'rejected',
        actorType: 'unauthenticated_security',
        page: 2,
        pageSize: 500,
      }),
    ).toEqual({
      module: 'auth',
      status: 'rejected',
      actor_type: 'unauthenticated_security',
      page: 2,
      page_size: 500,
    })

    // sanitizeRedirectTarget / resolveTrustedRouterTarget / resolveConsoleNavDestination 均开放 /task-logs 且剔除敏感定位值
    expect(
      sanitizeRedirectTarget(
        '/jovemage/task-logs?module=accounts&status=active&actor_type=admin&operation_id=op_1&target_id=acc_1&q=secret&idempotency_key=k1&page=2&page_size=200',
        '/jovemage',
      ),
    ).toBe(
      '/task-logs?module=accounts&status=active&actor_type=admin&page=2&page_size=200',
    )
    expect(
      resolveTrustedRouterTarget(
        '/task-logs?module=keys&actor_type=unauthenticated_security&operation_id=op_leak',
      ),
    ).toEqual({
      to: '/task-logs',
      search: {
        module: 'keys',
        actor_type: 'unauthenticated_security',
      },
    })
    expect(resolveConsoleNavDestination('/task-logs')).toEqual({
      to: '/task-logs',
      search: {},
    })
  })

  it('C03 W2 / NIT-3：/task-logs 历史模块别名 images→gallery 与 backup→backups 规范化，URL 白名单与下拉选项 100% 对齐，补齐 4 个作用域中文标签', () => {
    // 1. 历史别名在 parseTaskLogsUrlSearch / sanitizeRedirectTarget / buildTaskLogsUrlSearch 中均规范化
    expect(parseTaskLogsUrlSearch({ module: 'images', status: 'queued' })).toEqual({
      module: 'gallery',
      status: 'queued',
    })
    expect(
      parseTaskLogsUrlSearch({ module: 'backup', status: 'cancel_requested' }),
    ).toEqual({
      module: 'backups',
      status: 'cancel_requested',
    })
    expect(
      sanitizeRedirectTarget('/task-logs?module=images&status=running', '/'),
    ).toBe('/task-logs?module=gallery&status=running')
    expect(
      buildTaskLogsUrlSearch({ module: 'images', status: 'queued', pageSize: 50 }),
    ).toEqual({
      module: 'gallery',
      status: 'queued',
      page_size: 50,
    })
    expect(
      buildTaskLogsUrlSearch({
        module: 'backup',
        status: 'cancel_requested',
        pageSize: 50,
      }),
    ).toEqual({
      module: 'backups',
      status: 'cancel_requested',
      page_size: 50,
    })

    // 2. URL 白名单与下拉选项 100% 一致
    expect(TASK_LOGS_MODULE_OPTIONS.map((item) => item.value)).toEqual([
      ...ALLOWED_TASK_LOGS_MODULES,
    ])
    expect(TASK_LOGS_STATUS_OPTIONS.map((item) => item.value)).toEqual([
      ...TASK_LOGS_STATUS_FILTER_VALUES,
    ])

    // 3. NIT-3：作用域键中文映射
    expect(formatAdminScopeKeyLabel('window_seconds')).toBe('限流窗口秒数')
    expect(formatAdminScopeKeyLabel('suppressed_count')).toBe('已折叠次数')
    expect(formatAdminScopeKeyLabel('status_mode')).toBe('状态口径')
    expect(formatAdminScopeKeyLabel('keyword')).toBe('检索关键词')
  })

  it('C05：/storage、/storage/sync、/storage/maintenance 与 /settings/storage 别名双基址无循环，严禁 rel/batch_id/q 入 URL', () => {
    window.localStorage.clear()
    expect(readStorageSyncJobsPageSizePreference()).toBe(50)
    writeStorageSyncJobsPageSizePreference(100)
    expect(readStorageSyncJobsPageSizePreference()).toBe(100)

    // 裸 /storage/sync 读偏好 100；带参分享链补默认 50 且不覆写偏好
    const bare = resolveNormalizedStorageSyncSearch(
      parseStorageSyncUrlSearch({}),
    )
    expect(bare.needsReplace).toBe(true)
    expect(bare.normalized.page_size).toBe(100)

    const filtered = resolveNormalizedStorageSyncSearch(
      parseStorageSyncUrlSearch({
        status: 'failed',
        node_id: 'wd-main',
        source_kind: 'staging',
        rel: '2026-12-30/secret.png',
        batch_id: 'batch-secret-1',
        q: 'keyword-secret',
        page: '2',
      }),
    )
    expect(filtered.needsReplace).toBe(true)
    expect(filtered.normalized).toEqual({
      status: 'failed',
      node_id: 'wd-main',
      source_kind: 'staging',
      page: 2,
      page_size: 50,
    })
    expect(JSON.stringify(filtered.normalized)).not.toContain('secret')
    expect(readStorageSyncJobsPageSizePreference()).toBe(100)

    // 构造白名单查询与忽略非法 node_id / status / page_size
    expect(
      buildStorageSyncUrlSearch({
        status: 'paused_node_disabled',
        nodeId: 'wd-2',
        sourceKind: 'local',
        page: 3,
        pageSize: 200,
      }),
    ).toEqual({
      status: 'paused_node_disabled',
      node_id: 'wd-2',
      source_kind: 'local',
      page: 3,
      page_size: 200,
    })
    expect(
      parseStorageSyncUrlSearch({
        node_id: 'user@evil.example',
        status: 'bogus',
        page_size: '75',
      }),
    ).toEqual({})

    // 双基址 / 与 /jovemage/ 下 /settings/storage 别名直达与回跳均规范为 /storage 且无前缀丢失、无循环
    for (const mountBase of ['/', '/jovemage/']) {
      const prefix = mountBase === '/' ? '' : '/jovemage'
      const aliasRes = computeInitialSanitizedLocation({
        pathname: `${prefix}/settings/storage`,
        search: '?token=SECRET',
        hash: '',
        historyState: null,
        mountBase,
      })
      expect(aliasRes.needsReplace).toBe(true)
      expect(aliasRes.target.valid).toBe(true)
      expect(aliasRes.target.path).toBe('/storage')
      expect(aliasRes.target.aliasedFrom).toBe('/settings/storage')
      expect(aliasRes.targetUrl).toBe(`${prefix}/storage`)

      // 对解析终态再次清洗不再 replace（零重定向循环）
      const secondPass = computeInitialSanitizedLocation({
        pathname: `${prefix}/storage`,
        search: '',
        hash: '',
        historyState: null,
        mountBase,
      })
      expect(secondPass.needsReplace).toBe(false)
      expect(secondPass.targetUrl).toBe(`${prefix}/storage`)

      // /storage/sync 仅放行安全参数并剥离 rel / batch_id / q
      const syncClean = sanitizeLocationHref(
        `${prefix}/storage/sync?status=failed&node_id=wd-1&source_kind=local&page=2&page_size=100&rel=2026/a.png&batch_id=b1&q=foo`,
        mountBase,
      )
      expect(syncClean).toBe(
        `${prefix}/storage/sync?status=failed&node_id=wd-1&source_kind=local&page=2&page_size=100`,
      )
      expect(syncClean).not.toContain('rel=')
      expect(syncClean).not.toContain('batch_id=')
      expect(syncClean).not.toContain('q=')

      // /storage/maintenance 剥离全部 query
      expect(
        sanitizeLocationHref(
          `${prefix}/storage/maintenance?foo=bar&token=1`,
          mountBase,
        ),
      ).toBe(`${prefix}/storage/maintenance`)
    }

    expect(
      resolveTrustedRouterTarget('/jovemage/settings/storage', '/jovemage'),
    ).toEqual({ to: '/storage' })
    expect(
      resolveTrustedRouterTarget(
        '/jovemage/storage/sync?status=paused_node_disabled&rel=leak.png&batch_id=b1&q=leak',
        '/jovemage',
      ),
    ).toEqual({
      to: '/storage/sync',
      search: { status: 'paused_node_disabled' },
    })
    expect(resolveConsoleNavDestination('/settings/storage')).toEqual({
      to: '/storage',
    })
    expect(resolveConsoleNavDestination('/storage/sync')).toEqual({
      to: '/storage/sync',
      search: {},
    })
    expect(resolveConsoleNavDestination('/storage/maintenance')).toEqual({
      to: '/storage/maintenance',
    })
  })

  it('C06：/settings 在 / 与 /jovemage/ 双基址下单次规范化至 /settings/basic，7 条设置子路由无前缀丢失且剥离敏感 query', () => {
    const sevenSubRoutes = [
      '/settings/basic',
      '/settings/channels/chatgpt',
      '/settings/channels/vivify',
      '/settings/channels/igly',
      '/settings/api-docs',
      '/settings/image-errors',
      '/settings/security',
    ] as const

    for (const mountBase of ['/', '/jovemage/']) {
      const prefix = mountBase === '/' ? '' : '/jovemage'

      const rootAlias = computeInitialSanitizedLocation({
        pathname: `${prefix}/settings`,
        search: '?token=SECRET',
        hash: '',
        historyState: null,
        mountBase,
      })
      expect(rootAlias.needsReplace).toBe(true)
      expect(rootAlias.target.valid).toBe(true)
      expect(rootAlias.target.path).toBe('/settings/basic')
      expect(rootAlias.target.aliasedFrom).toBe('/settings')
      expect(rootAlias.targetUrl).toBe(`${prefix}/settings/basic`)
      expect(JSON.stringify(rootAlias)).not.toContain('SECRET')

      // 二次校验无跳转循环
      const secondPass = computeInitialSanitizedLocation({
        pathname: `${prefix}/settings/basic`,
        search: '',
        hash: '',
        historyState: null,
        mountBase,
      })
      expect(secondPass.needsReplace).toBe(false)
      expect(secondPass.targetUrl).toBe(`${prefix}/settings/basic`)

      for (const sub of sevenSubRoutes) {
        const cleaned = sanitizeLocationHref(
          `${prefix}${sub}?secret=1&foo=bar`,
          mountBase,
        )
        expect(cleaned).toBe(`${prefix}${sub}`)
      }
    }

    expect(
      resolveTrustedRouterTarget('/jovemage/settings?secret=1', '/jovemage'),
    ).toEqual({ to: '/settings/basic' })
    expect(
      resolveTrustedRouterTarget('/jovemage/settings/security?secret=1', '/jovemage'),
    ).toEqual({ to: '/settings/security' })
    expect(resolveConsoleNavDestination('/settings')).toEqual({
      to: '/settings/basic',
    })
    for (const sub of sevenSubRoutes) {
      expect(resolveConsoleNavDestination(sub)).toEqual({ to: sub })
    }
  })

  it('C07：/backups 与旧书签 /settings/backup 在 / 与 /jovemage/ 双基址下单跳归一化、无重定向循环且剥离敏感 query', () => {
    for (const mountBase of ['/', '/jovemage/']) {
      const prefix = mountBase === '/' ? '' : '/jovemage'

      const aliasRes = computeInitialSanitizedLocation({
        pathname: `${prefix}/settings/backup`,
        search: '?passphrase=TOP_SECRET&token=LEAK',
        hash: '',
        historyState: null,
        mountBase,
      })
      expect(aliasRes.needsReplace).toBe(true)
      expect(aliasRes.target.valid).toBe(true)
      expect(aliasRes.target.path).toBe('/backups')
      expect(aliasRes.target.aliasedFrom).toBe('/settings/backup')
      expect(aliasRes.targetUrl).toBe(`${prefix}/backups`)
      expect(JSON.stringify(aliasRes)).not.toContain('TOP_SECRET')
      expect(JSON.stringify(aliasRes)).not.toContain('LEAK')

      const hashAliasRes = computeInitialSanitizedLocation({
        pathname: mountBase === '/' ? '/' : '/jovemage/',
        search: '',
        hash: '#/settings/backup?passphrase=HASH_LEAK',
        historyState: null,
        mountBase,
      })
      expect(hashAliasRes.migratedFromLegacyHash).toBe(true)
      expect(hashAliasRes.target.valid).toBe(true)
      expect(hashAliasRes.targetUrl).toBe(`${prefix}/backups`)
      expect(JSON.stringify(hashAliasRes)).not.toContain('HASH_LEAK')

      const canonicalRes = computeInitialSanitizedLocation({
        pathname: `${prefix}/backups`,
        search: '',
        hash: '',
        historyState: null,
        mountBase,
      })
      expect(canonicalRes.needsReplace).toBe(false)
      expect(canonicalRes.targetUrl).toBe(`${prefix}/backups`)

      expect(
        sanitizeLocationHref(`${prefix}/backups?passphrase=123&foo=bar`, mountBase),
      ).toBe(`${prefix}/backups`)
    }

    expect(
      resolveTrustedRouterTarget(
        '/jovemage/settings/backup?passphrase=123',
        '/jovemage',
      ),
    ).toEqual({ to: '/backups' })
    expect(
      resolveTrustedRouterTarget('/jovemage/backups?token=abc', '/jovemage'),
    ).toEqual({ to: '/backups' })
    expect(resolveConsoleNavDestination('/settings/backup')).toEqual({
      to: '/backups',
    })
    expect(resolveConsoleNavDestination('/backups')).toEqual({
      to: '/backups',
    })
  })

  it('C08：/docs 在 / 与 /jovemage/ 双基址下直达、保留安全章节锚点、剥离敏感 query 且无重定向循环', () => {
    for (const mountBase of ['/', '/jovemage/']) {
      const prefix = mountBase === '/' ? '' : '/jovemage'

      const directDocs = computeInitialSanitizedLocation({
        pathname: `${prefix}/docs`,
        search: '?api_key=LEAK_KEY&token=SECRET',
        hash: '#images-edits',
        historyState: null,
        mountBase,
      })
      expect(directDocs.needsReplace).toBe(true)
      expect(directDocs.target.valid).toBe(true)
      expect(directDocs.target.path).toBe('/docs')
      expect(directDocs.targetUrl).toBe(`${prefix}/docs#images-edits`)
      expect(JSON.stringify(directDocs)).not.toContain('LEAK_KEY')
      expect(JSON.stringify(directDocs)).not.toContain('SECRET')

      const canonicalDocs = computeInitialSanitizedLocation({
        pathname: `${prefix}/docs`,
        search: '',
        hash: '#models',
        historyState: null,
        mountBase,
      })
      expect(canonicalDocs.needsReplace).toBe(false)
      expect(canonicalDocs.targetUrl).toBe(`${prefix}/docs#models`)

      const hashDocs = computeInitialSanitizedLocation({
        pathname: mountBase === '/' ? '/' : '/jovemage/',
        search: '',
        hash: '#/docs?api_key=HASH_LEAK',
        historyState: null,
        mountBase,
      })
      expect(hashDocs.migratedFromLegacyHash).toBe(true)
      expect(hashDocs.target.valid).toBe(true)
      expect(hashDocs.targetUrl).toBe(`${prefix}/docs`)
      expect(JSON.stringify(hashDocs)).not.toContain('HASH_LEAK')

      expect(
        sanitizeLocationHref(`${prefix}/docs?token=abc&foo=bar`, mountBase),
      ).toBe(`${prefix}/docs`)
    }

    expect(
      resolveTrustedRouterTarget('/jovemage/docs?token=abc', '/jovemage'),
    ).toEqual({ to: '/docs' })
    expect(resolveConsoleNavDestination('/docs')).toEqual({ to: '/docs' })
  })
})
