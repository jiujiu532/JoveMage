import test from 'node:test'
import assert from 'node:assert/strict'
import {
  buildAccountsTarget,
  buildGalleryTarget,
  buildKeysTarget,
  buildLogsTarget,
  buildSettingsTarget,
  computeInitialSanitizedLocation,
  resolveSafeLoginRedirect,
  safeTarget,
  sanitizeHistoryState,
} from '../../src/router/target.ts'

test('safeTarget rejects external URLs, traversal, encoded separators, control chars, backend namespaces, and unknown routes', () => {
  const maliciousInputs = [
    '',
    'https://evil.com/accounts',
    'http://evil.com/',
    'javascript:alert(1)',
    '//evil.com/accounts',
    '/\\evil.com/accounts',
    '/accounts\\..\\settings',
    '/accounts/../settings',
    '/accounts/./',
    '/accounts%2fsettings',
    '/accounts%5csettings',
    '/accounts%2e%2e/settings',
    '/accounts\n/evil',
    '/accounts\r\nSet-Cookie:a=b',
    '/accounts\x00',
    ' /accounts',
    '/accounts#secret=1',
    '/v1/models',
    '/v1/images/generations',
    '/api/accounts',
    '/auth/login',
    '/health',
    '/public/logo.svg',
    '/version',
    '/images/2026/a.png',
    '/image-thumbnails/2026/a.webp',
    '/unknown-console-page',
    '/settings/channels/firefly',
    '/settings/unknown-tab',
    '/settings/keys',
    '/login',
    '/setup',
    '/login?redirect=/accounts',
  ]

  for (const input of maliciousInputs) {
    const res = resolveSafeLoginRedirect(input)
    assert.equal(res.valid, false, `must reject redirect target: ${JSON.stringify(input)}`)
    assert.equal(res.name, 'dashboard')
    assert.equal(res.fullPath, '/')
  }
})

test('safeTarget accepts registered console routes, settings aliases, and strips sensitive query params', () => {
  const acct = resolveSafeLoginRedirect('/accounts?channel=chatgpt&status=limited&page=2&token=SENSITIVE_TOKEN&email=a@b.com')
  assert.equal(acct.valid, true)
  assert.equal(acct.name, 'accounts')
  assert.equal(acct.fullPath, '/accounts?channel=chatgpt&status=limited&page=2')
  assert.equal(acct.fullPath.includes('SENSITIVE_TOKEN'), false)
  assert.equal(acct.fullPath.includes('a@b.com'), false)

  const settingsAlias = resolveSafeLoginRedirect('/settings?password=secret')
  assert.equal(settingsAlias.valid, true)
  assert.equal(settingsAlias.name, 'settings-basic')
  assert.equal(settingsAlias.fullPath, '/settings/basic')

  const security = resolveSafeLoginRedirect('/settings/security?ip=1.2.3.4')
  assert.equal(security.valid, true)
  assert.equal(security.name, 'settings-security')
  assert.equal(security.fullPath, '/settings/security')

  const keys = resolveSafeLoginRedirect('/keys?status=enabled&page=2&page_size=20&key=sk-leak')
  assert.equal(keys.valid, true)
  assert.equal(keys.name, 'keys')
  assert.equal(keys.fullPath, '/keys?status=enabled&page=2&page_size=20')

  // 登录页自身允许单一清洗后的 redirect，拒绝嵌套 /login?redirect=/login?...
  const loginGood = safeTarget('/login?redirect=%2Faccounts%3Fchannel%3Dchatgpt%26secret%3D1&extra=bad', {
    allowPublicRoutes: true,
  })
  assert.equal(loginGood.valid, true)
  assert.equal(loginGood.name, 'login')
  assert.equal(loginGood.query.redirect, '/accounts?channel=chatgpt')
  assert.equal(loginGood.fullPath.includes('secret'), false)
  assert.equal(loginGood.fullPath.includes('extra'), false)

  const loginNested = safeTarget('/login?redirect=%2Flogin%3Fredirect%3D%2Faccounts', {
    allowPublicRoutes: true,
  })
  assert.equal(loginNested.valid, true)
  assert.equal(loginNested.name, 'login')
  assert.deepEqual(loginNested.query, {})
  assert.equal(loginNested.fullPath, '/login')
})

test('computeInitialSanitizedLocation migrates legacy #/... only at root and cleans sensitive params before Vue Router', () => {
  // 1. 根入口旧书签：不合并外层 query，单次转换且清洗敏感参数
  const legacyAccounts = computeInitialSanitizedLocation({
    pathname: '/',
    search: '?outer_secret=OUTER_LEAK&page=9',
    hash: '#/accounts?channel=chatgpt&status=limited&page=2&token=HASH_LEAK',
    historyState: null,
    historyLength: 1,
    mountBase: '/',
  })
  assert.equal(legacyAccounts.needsReplace, true)
  assert.equal(legacyAccounts.migratedFromLegacyHash, true)
  assert.equal(legacyAccounts.targetUrl, '/accounts?channel=chatgpt&status=limited&page=2')
  assert.equal(legacyAccounts.sanitizedState.current, '/accounts?channel=chatgpt&status=limited&page=2')
  assert.equal(JSON.stringify(legacyAccounts).includes('OUTER_LEAK'), false)
  assert.equal(JSON.stringify(legacyAccounts).includes('HASH_LEAK'), false)

  // 2. 旧 /#/settings 迁移至 /settings/basic
  const legacySettings = computeInitialSanitizedLocation({
    pathname: '/',
    search: '',
    hash: '#/settings',
    historyState: null,
    mountBase: '/',
  })
  assert.equal(legacySettings.needsReplace, true)
  assert.equal(legacySettings.targetUrl, '/settings/basic')

  // 3. 普通锚点 #section-1 不当成旧路由
  const plainAnchor = computeInitialSanitizedLocation({
    pathname: '/docs',
    search: '',
    hash: '#section-1',
    historyState: null,
    mountBase: '/',
  })
  assert.equal(plainAnchor.migratedFromLegacyHash, false)
  assert.equal(plainAnchor.targetUrl, '/docs#section-1')
  assert.equal(plainAnchor.needsReplace, false)

  // 4. 非根路径的 #/accounts 不得覆盖有效 History 路径 /logs，且剥离脏 hash
  const nonRootHash = computeInitialSanitizedLocation({
    pathname: '/logs',
    search: '?channel=vivify&status=failed',
    hash: '#/accounts?secret=1',
    historyState: null,
    mountBase: '/',
  })
  assert.equal(nonRootHash.migratedFromLegacyHash, false)
  assert.equal(nonRootHash.targetUrl, '/logs?channel=vivify&status=failed')
  assert.equal(nonRootHash.needsReplace, true)
  assert.equal(JSON.stringify(nonRootHash).includes('secret'), false)

  // 5. 带部署前缀 /jovemage/ 下的旧书签和直达深链
  const prefixedLegacy = computeInitialSanitizedLocation({
    pathname: '/jovemage/',
    search: '',
    hash: '#/keys?status=enabled&page=2',
    historyState: null,
    mountBase: '/jovemage/',
  })
  assert.equal(prefixedLegacy.needsReplace, true)
  assert.equal(prefixedLegacy.targetUrl, '/jovemage/keys?status=enabled&page=2')
  assert.equal(prefixedLegacy.sanitizedState.current, '/keys?status=enabled&page=2')

  const prefixedDirect = computeInitialSanitizedLocation({
    pathname: '/jovemage/settings/storage',
    search: '?token=LEAK',
    hash: '',
    historyState: null,
    mountBase: '/jovemage/',
  })
  assert.equal(prefixedDirect.needsReplace, true)
  assert.equal(prefixedDirect.targetUrl, '/jovemage/settings/storage')
  assert.equal(prefixedDirect.sanitizedState.current, '/settings/storage')
})

test('sanitizeHistoryState preserves valid navigation position and scrubs tainted back/forward or custom keys', () => {
  // 合法状态刷新保持不变
  const clean = sanitizeHistoryState(
    {
      back: '/accounts?page_size=20',
      current: '/accounts?page_size=50',
      forward: '/logs?page_size=20',
      position: 3,
      replaced: false,
      scroll: { left: 0, top: 120 },
    },
    '/accounts?page_size=50',
    5,
    false,
  )
  assert.equal(clean.stateChanged, false)
  assert.equal(clean.state.position, 3)
  assert.equal(clean.state.back, '/accounts?page_size=20')
  assert.equal(clean.state.forward, '/logs?page_size=20')

  // 含有敏感参数的历史 back/forward 或额外自定义字段必须清洗
  const tainted = sanitizeHistoryState(
    {
      back: '/accounts?token=LEAK_BACK',
      current: '/accounts?page_size=20',
      forward: 'https://evil.com/x',
      position: 2,
      replaced: false,
      scroll: null,
      draftSecret: 'SHOULD_NOT_SURVIVE',
    },
    '/accounts?page_size=20',
    4,
    false,
  )
  assert.equal(tainted.stateChanged, true)
  assert.equal(tainted.state.back, null)
  assert.equal(tainted.state.forward, null)
  assert.equal(tainted.state.position, 2)
  assert.equal('draftSecret' in tainted.state, false)
  assert.equal(JSON.stringify(tainted.state).includes('LEAK_BACK'), false)
  assert.equal(JSON.stringify(tainted.state).includes('SHOULD_NOT_SURVIVE'), false)
})

test('canonical P6 link builders emit clean named route targets', () => {
  assert.equal(buildAccountsTarget({ channel: 'chatgpt', status: 'limited', page: 2 }).fullPath, '/accounts?channel=chatgpt&status=limited&page=2')
  assert.equal(buildKeysTarget({ status: 'disabled', pageSize: 20 }).fullPath, '/keys?status=disabled&page_size=20')
  assert.equal(buildLogsTarget({ type: 'all', channel: 'vivify', status: 'failed' }).fullPath, '/logs?type=all&channel=vivify&status=failed')
  assert.equal(buildGalleryTarget({ channel: 'igly', startDate: '2026-12-01', page: 2 }).fullPath, '/gallery?channel=igly&start_date=2026-12-01&page=2')
  assert.equal(buildSettingsTarget('storage').fullPath, '/settings/storage')
  assert.equal(buildSettingsTarget('security').fullPath, '/settings/security')
})

test('review regressions: Vue Router unencoded login redirect preserved & public/unknown hash stripped before history init', () => {
  // Vue Router 4 输出的未编码 /?= redirect 不得被误判为脏状态
  const vrLoginUrl = '/login?redirect=/accounts?channel=chatgpt%26page=2'
  const loginRefresh = computeInitialSanitizedLocation({
    pathname: '/login',
    search: '?redirect=/accounts?channel=chatgpt%26page=2',
    hash: '',
    historyState: {
      back: vrLoginUrl,
      current: vrLoginUrl,
      forward: '/docs#section-1',
      position: 2,
      replaced: false,
      scroll: null,
    },
    historyLength: 3,
    mountBase: '/',
  })
  assert.equal(loginRefresh.needsReplace, false)
  assert.equal(loginRefresh.sanitizedState.back, vrLoginUrl)
  assert.equal(loginRefresh.sanitizedState.forward, '/docs#section-1')

  // /login、/setup 与未知回落页上哪怕符合锚点字符集的 token 样 hash 也必须在 createWebHistory 前剥离
  for (const [pathname, hash] of [
    ['/login', '#sk-abc123_secret'],
    ['/setup', '#token-123'],
    ['/unknown-page', '#token-123'],
  ]) {
    const res = computeInitialSanitizedLocation({
      pathname,
      search: '',
      hash,
      historyState: null,
      historyLength: 1,
      mountBase: '/',
    })
    assert.equal(res.needsReplace, true, `must strip hash on ${pathname}${hash}`)
    assert.equal(res.targetUrl.includes('#'), false)
    assert.equal(res.sanitizedState.current.includes('#'), false)
  }
})

test('C-1 & N-6 regressions: backslash in query preserves route, /jovemage adds trailing slash, and cold-start invalid /settings/* normalizes to /settings/basic', () => {
  // C-1: 反斜杠拦截仅作用于路径部分，query 中偶含反斜杠不导致整页跌落 /
  const queryBackslash = safeTarget('/accounts?channel=chatgpt&token=a\\b', { allowPublicRoutes: false })
  assert.equal(queryBackslash.valid, true)
  assert.equal(queryBackslash.name, 'accounts')
  assert.equal(queryBackslash.fullPath, '/accounts?channel=chatgpt')
  assert.equal(queryBackslash.fullPath.includes('token'), false)

  // 路径含反斜杠仍严格拒绝
  assert.equal(safeTarget('/accounts\\..\\settings', { allowPublicRoutes: false }).valid, false)
  assert.equal(safeTarget('/\\evil.com/accounts', { allowPublicRoutes: false }).valid, false)

  // N-6: 无尾斜杠 /jovemage 经单次 replaceState 规范化至 /jovemage/
  const barePrefix = computeInitialSanitizedLocation({
    pathname: '/jovemage',
    search: '',
    hash: '',
    historyState: null,
    historyLength: 1,
    mountBase: '/jovemage/',
  })
  assert.equal(barePrefix.needsReplace, true)
  assert.equal(barePrefix.targetUrl, '/jovemage/')
  assert.equal(barePrefix.appFullPath, '/')
  assert.equal(barePrefix.sanitizedState.current, '/')

  // 已有尾斜杠 /jovemage/ 且 state 安全时不冗余 replace
  const canonicalPrefix = computeInitialSanitizedLocation({
    pathname: '/jovemage/',
    search: '',
    hash: '',
    historyState: {
      back: null,
      current: '/',
      forward: null,
      position: 0,
      replaced: true,
      scroll: null,
    },
    historyLength: 1,
    mountBase: '/jovemage/',
  })
  assert.equal(canonicalPrefix.needsReplace, false)
  assert.equal(canonicalPrefix.targetUrl, '/jovemage/')

  // N-6: 冷启动直达与旧书签中的安全无效 /settings/<invalid> 统一回正至 /settings/basic
  for (const input of [
    { pathname: '/settings/unknown', search: '?token=SECRET', hash: '#evil=1', mountBase: '/', expectedUrl: '/settings/basic' },
    { pathname: '/settings/channels/firefly', search: '', hash: '#token-123', mountBase: '/', expectedUrl: '/settings/basic' },
    { pathname: '/jovemage/settings/keys', search: '?x=1', hash: '', mountBase: '/jovemage/', expectedUrl: '/jovemage/settings/basic' },
    { pathname: '/', search: '?outer=LEAK', hash: '#/settings/unknown?token=HASH_LEAK', mountBase: '/', expectedUrl: '/settings/basic' },
    { pathname: '/jovemage/', search: '', hash: '#/settings/channels/firefly', mountBase: '/jovemage/', expectedUrl: '/jovemage/settings/basic' },
  ]) {
    const res = computeInitialSanitizedLocation({
      pathname: input.pathname,
      search: input.search,
      hash: input.hash,
      historyState: null,
      historyLength: 1,
      mountBase: input.mountBase,
    })
    assert.equal(res.needsReplace, true, `must normalize ${input.pathname}${input.hash}`)
    assert.equal(res.target.name, 'settings-basic')
    assert.equal(res.appFullPath, '/settings/basic')
    assert.equal(res.targetUrl, input.expectedUrl)
    assert.equal(res.sanitizedState.current, '/settings/basic')
    assert.equal(JSON.stringify(res).includes('SECRET'), false)
    assert.equal(JSON.stringify(res).includes('LEAK'), false)
    assert.equal(res.targetUrl.includes('#'), false)
  }

  // 危险路径穿越的 /settings/* 仍严格跌落概览 /
  for (const badPath of ['/settings/../etc', '/settings/%2e%2e/etc', '/settings/a%2fb', '/settings/a\\b']) {
    const res = computeInitialSanitizedLocation({
      pathname: badPath,
      search: '',
      hash: '',
      historyState: null,
      historyLength: 1,
      mountBase: '/',
    })
    assert.equal(res.needsReplace, true)
    assert.equal(res.target.name, 'dashboard')
    assert.equal(res.targetUrl, '/')
  }

  // 登录回跳仍严格拒绝非法 /settings/<invalid> 并回概览
  for (const badRedirect of ['/settings/unknown', '/settings/channels/firefly', '/settings/keys']) {
    const redirectRes = resolveSafeLoginRedirect(badRedirect)
    assert.equal(redirectRes.valid, false)
    assert.equal(redirectRes.name, 'dashboard')
    assert.equal(redirectRes.fullPath, '/')
  }
})
