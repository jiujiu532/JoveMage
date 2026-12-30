import { beforeEach, describe, expect, it, vi } from 'vitest'
import {
  ALLOWED_KEYS_PAGE_SIZES,
  DEFAULT_KEYS_PAGE_SIZE,
  DEFAULT_MONITOR_REFRESH_INTERVAL_SECS,
  MAX_MONITOR_REFRESH_INTERVAL_SECS,
  MIN_MONITOR_REFRESH_INTERVAL_SECS,
  parseAccountsViewPreference,
  parseKeysPageSize,
  parseMonitorRefreshInterval,
  readAccountsPageSizePreference,
  readAccountsViewPreference,
  readKeysPageSizePreference,
  readMonitorRefreshIntervalPreference,
  readSidebarCollapsedPreference,
  readThemePreference,
  writeAccountsPageSizePreference,
  writeKeysPageSizePreference,
  writeMonitorRefreshIntervalPreference,
  writeThemePreference,
} from './preferences'
import {
  F1_CONSOLE_ROUTES,
  F2_CONSOLE_ROUTES,
  F3_CONSOLE_ROUTES,
  MAX_INT32,
  UNMIGRATED_CONSOLE_ROUTES,
  buildAccountsSearch,
  buildKeysSearch,
  computeInitialSanitizedLocation,
  getRouterBasePath,
  getUnmigratedRouteMeta,
  isSafeHashAnchor,
  isSafePageForSize,
  parseAccountsSearch,
  parseKeysSearch,
  parseLegacyHashTarget,
  parseLoginSearch,
  resolveConsoleNavDestination,
  resolveNormalizedAccountsSearch,
  resolveNormalizedKeysSearch,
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

  it('兼容旧键只读识别且写入仅落在 jm-f0 隔离前缀，不改写旧键', () => {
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

    // 主动切换主题仅写 jm-f0:theme-mode，保留原 theme-mode 不变
    writeThemePreference('light')
    expect(readThemePreference()).toBe('light')
    expect(window.localStorage.getItem('theme-mode')).toBe('mono-dark')
    expect(window.localStorage.getItem('jm-f0:theme-mode')).toBe('light')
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

    // 5. 未迁旧书签 /#/settings/basic 安全回落 /
    const unmigratedHash = computeInitialSanitizedLocation({
      pathname: '/',
      search: '',
      hash: '#/settings/basic?token=SECRET',
      historyState: null,
      mountBase: '/',
    })
    expect(unmigratedHash.migratedFromLegacyHash).toBe(true)
    expect(unmigratedHash.target.valid).toBe(false)
    expect(unmigratedHash.target.unmigrated?.phase).toBe('F5')
    expect(unmigratedHash.targetUrl).toBe('/')
    expect(JSON.stringify(unmigratedHash)).not.toContain('SECRET')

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

    for (const pathname of ['/login', '/setup', '/settings/basic', '/unknown']) {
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

    // /login 上的嵌套 redirect 与 /setup redirect 均剥离
    for (const badSearch of [
      '?redirect=%2Flogin%3Fredirect%3D%2Faccounts',
      '?redirect=/setup',
      '?redirect=https%3A%2F%2Fevil.test',
      '?redirect=%2F%2Fevil.test',
      '?redirect=%2Fapi%2Faccounts',
      '?redirect=%2Fsettings%2Fbasic',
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

  it('UNMIGRATED_CONSOLE_ROUTES 完整保留剩余 15 条 F4/F5 未迁旧路由归属，并将 /monitor、/keys、/proxy 纳入 F3 已迁路由支持直达与旧 Hash 迁移', () => {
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

    const expectedPhases: Record<string, 'F4' | 'F5'> = {
      '/logs': 'F4',
      '/logs/tasks': 'F4',
      '/gallery': 'F4',
      '/debug': 'F4',
      '/docs': 'F5',
      '/settings': 'F5',
      '/settings/basic': 'F5',
      '/settings/channels/chatgpt': 'F5',
      '/settings/channels/vivify': 'F5',
      '/settings/channels/igly': 'F5',
      '/settings/api-docs': 'F5',
      '/settings/image-errors': 'F5',
      '/settings/storage': 'F5',
      '/settings/backup': 'F5',
      '/settings/security': 'F5',
    }

    const unmigratedPaths = Object.keys(UNMIGRATED_CONSOLE_ROUTES)
    // F3 7 条 + 未迁 15 条 = 旧控制台全部 22 条，互斥无交叠
    expect(unmigratedPaths).toHaveLength(15)
    expect(F3_CONSOLE_ROUTES.length + unmigratedPaths.length).toBe(22)
    for (const f3Path of F3_CONSOLE_ROUTES) {
      expect(unmigratedPaths).not.toContain(f3Path)
    }

    // /monitor、/keys、/proxy 不再属于未迁路由
    expect(getUnmigratedRouteMeta('/monitor')).toBeNull()
    expect(getUnmigratedRouteMeta('/keys')).toBeNull()
    expect(getUnmigratedRouteMeta('/proxy')).toBeNull()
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

    for (const [routePath, expectedPhase] of Object.entries(expectedPhases)) {
      const meta = getUnmigratedRouteMeta(routePath)
      expect(meta?.phase, `${routePath} 归属阶段`).toBe(expectedPhase)
      expect(meta?.fallback).toBe('/')
      // 尾斜杠归一查询兼容
      expect(getUnmigratedRouteMeta(`${routePath}/`)?.phase).toBe(expectedPhase)

      // 作为登录 redirect 一律落回 /
      expect(sanitizeRedirectTarget(`${routePath}?secret=1`)).toBe('/')

      // 冷启动直达一律安全落回 / 且不泄露敏感参数
      const direct = computeInitialSanitizedLocation({
        pathname: routePath,
        search: '?token=SECRET',
        hash: '#section-1',
        historyState: null,
        mountBase: '/',
      })
      expect(direct.needsReplace).toBe(true)
      expect(direct.target.valid).toBe(false)
      expect(direct.target.unmigrated?.phase).toBe(expectedPhase)
      expect(direct.targetUrl).toBe('/')
      expect(JSON.stringify(direct)).not.toContain('SECRET')

      // 旧 Hash 书签同样落回 /
      const legacy = computeInitialSanitizedLocation({
        pathname: '/jovemage/',
        search: '',
        hash: `#${routePath}?token=SECRET`,
        historyState: null,
        mountBase: '/jovemage/',
      })
      expect(legacy.migratedFromLegacyHash).toBe(true)
      expect(legacy.targetUrl).toBe('/jovemage/')
      expect(JSON.stringify(legacy)).not.toContain('SECRET')
    }

    // 危险路径穿越即使带有未迁前缀也直接归为非法拒绝，不匹配未迁元数据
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
      window.localStorage.getItem('jm-f0:monitor-refresh-interval-secs'),
    ).toBeNull()

    // 旧键为坏值时回退 5
    window.localStorage.setItem('jovemage_monitor_refresh_interval_secs', 'bad')
    expect(readMonitorRefreshIntervalPreference()).toBe(5)

    // 写入仅落入隔离前缀键，绝不改写旧 Vue 键
    window.localStorage.setItem('jovemage_monitor_refresh_interval_secs', '20')
    writeMonitorRefreshIntervalPreference(42.4)
    expect(readMonitorRefreshIntervalPreference()).toBe(42)
    expect(
      window.localStorage.getItem('jm-f0:monitor-refresh-interval-secs'),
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

    // 四项历史偏好键原封不动，且未意外写入 jm-f0:* 隔离键
    expect(window.localStorage.getItem('accounts-page-size')).toBe('50')
    expect(window.localStorage.getItem('accounts-view-mode')).toBe('single')
    expect(window.localStorage.getItem('theme-mode')).toBe('mono-dark')
    expect(window.localStorage.getItem('sidebar-collapsed')).toBe('1')
    expect(window.localStorage.getItem('jm-f0:accounts-page-size')).toBeNull()
    expect(window.localStorage.getItem('jm-f0:accounts-view-mode')).toBeNull()
    expect(window.localStorage.getItem('jm-f0:theme-mode')).toBeNull()
    expect(window.localStorage.getItem('jm-f0:sidebar-collapsed')).toBeNull()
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
    expect(window.localStorage.getItem('jm-f0:keys-page-size')).toBeNull()

    // 旧键非法时安全回退 10
    window.localStorage.setItem('keys-page-size', '100')
    expect(readKeysPageSizePreference()).toBe(10)

    // 写入仅落入隔离前缀键 jm-f0:keys-page-size，不改旧 keys-page-size 或 accounts-page-size
    window.localStorage.setItem('keys-page-size', '20')
    writeKeysPageSizePreference(50)
    expect(readKeysPageSizePreference()).toBe(50)
    expect(window.localStorage.getItem('jm-f0:keys-page-size')).toBe('50')
    expect(window.localStorage.getItem('keys-page-size')).toBe('20')
    expect(window.localStorage.getItem('jm-f0:accounts-page-size')).toBe('50')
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
    expect(window.localStorage.getItem('jm-f0:keys-page-size')).toBeNull()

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
    expect(window.localStorage.getItem('jm-f0:keys-page-size')).toBeNull()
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

    // 公共页、外链、双前缀与未迁路由统一落回 '/'
    for (const bad of [
      '/login?redirect=/keys',
      '/setup',
      'https://evil.example/keys',
      '/settings/basic',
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
