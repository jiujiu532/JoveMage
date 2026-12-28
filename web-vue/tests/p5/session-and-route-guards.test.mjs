import test from 'node:test'
import assert from 'node:assert/strict'
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { registerHooks } from 'node:module'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const webVueRoot = path.resolve(__dirname, '../..')
const srcRoot = path.join(webVueRoot, 'src')

// 仅测试进程内注册 @/ 别名与 .vue 轻量占位解析，直接驱动真实的 client.ts / stores/auth.ts / router/index.ts
registerHooks({
  resolve(specifier, context, nextResolve) {
    if (specifier.endsWith('.vue')) {
      return {
        url: `virtual-vue:${specifier}`,
        shortCircuit: true,
      }
    }
    if (specifier.startsWith('@/')) {
      const rel = specifier.slice(2)
      const candidates = [
        path.join(srcRoot, rel),
        path.join(srcRoot, `${rel}.ts`),
        path.join(srcRoot, rel, 'index.ts'),
      ]
      for (const candidate of candidates) {
        if (fs.existsSync(candidate) && fs.statSync(candidate).isFile()) {
          return {
            url: pathToFileURL(candidate).href,
            shortCircuit: true,
          }
        }
      }
    }
    if (specifier.startsWith('./') || specifier.startsWith('../')) {
      const parentPath = context.parentURL && context.parentURL.startsWith('file:')
        ? fileURLToPath(context.parentURL)
        : null
      if (parentPath && !path.extname(specifier)) {
        const baseDir = path.dirname(parentPath)
        const tsCandidate = path.resolve(baseDir, `${specifier}.ts`)
        if (fs.existsSync(tsCandidate) && fs.statSync(tsCandidate).isFile()) {
          return {
            url: pathToFileURL(tsCandidate).href,
            shortCircuit: true,
          }
        }
      }
    }
    return nextResolve(specifier, context)
  },
  load(url, context, nextLoad) {
    if (url.startsWith('virtual-vue:')) {
      return {
        format: 'module',
        source: `export default { name: ${JSON.stringify(url.slice('virtual-vue:'.length))}, render() { return null } }\n`,
        shortCircuit: true,
      }
    }
    return nextLoad(url, context)
  },
})

const { createPinia, setActivePinia } = await import('pinia')
const { createMemoryHistory, createRouter, createWebHistory } = await import('vue-router')
const { AxiosHeaders } = await import('axios')

const clientMod = await import('../../src/api/client.ts')
const {
  apiClient,
  bumpSessionEpoch,
  clearCsrfToken,
  getCsrfToken,
  getSessionEpoch,
  setCsrfToken,
  setUnauthorizedHandler,
} = clientMod

const { useAuthStore } = await import('../../src/stores/auth.ts')
const { buildAppRoutes, createAuthBeforeEachGuard } = await import('../../src/router/index.ts')
const {
  isForcedNavigationBypassActive,
  onForcedSessionCleanup,
  runWithForcedNavigationBypass,
} = await import('../../src/composables/useUnsavedGuard.ts')
const {
  resolveSafeLoginRedirect,
  sanitizeBrowserLocationBeforeRouter,
} = await import('../../src/router/target.ts')
const { SETTINGS_TAB_PAGES } = await import('../../src/router/pages.ts')

function makeAxiosResponse(config, status, data = {}, headers = {}) {
  return {
    status,
    statusText: String(status),
    headers: new AxiosHeaders(headers),
    config,
    data,
  }
}

function makeAxiosError(config, status, data = {}, headers = {}) {
  const err = new Error(`Request failed with status code ${status}`)
  err.isAxiosError = true
  err.config = config
  err.response = makeAxiosResponse(config, status, data, headers)
  return err
}

function createDeferred() {
  let resolve
  let reject
  const promise = new Promise((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

function withSimulatedBrowserWindow(initialUrl, initialState, fn) {
  const prevWindow = globalThis.window
  const prevDocument = globalThis.document
  const parsed = new URL(initialUrl, 'https://console.example')
  const replaceCalls = []
  const pushCalls = []
  let currentState = initialState
  let currentUrl = new URL(parsed.href)

  const fakeHistory = {
    length: 2,
    get state() {
      return currentState
    },
    replaceState(state, title, url) {
      replaceCalls.push({ state: structuredClone(state), title, url: String(url) })
      currentState = state
      currentUrl = new URL(String(url), 'https://console.example')
    },
    pushState(state, title, url) {
      pushCalls.push({ state: structuredClone(state), title, url: String(url) })
      currentState = state
      currentUrl = new URL(String(url), 'https://console.example')
      fakeHistory.length += 1
    },
    go() {},
  }

  const fakeLocation = {
    get href() { return currentUrl.href },
    get origin() { return currentUrl.origin },
    get protocol() { return currentUrl.protocol },
    get host() { return currentUrl.host },
    get pathname() { return currentUrl.pathname },
    get search() { return currentUrl.search },
    get hash() { return currentUrl.hash },
    replace(u) { currentUrl = new URL(String(u), 'https://console.example') },
    assign(u) { currentUrl = new URL(String(u), 'https://console.example') },
  }

  globalThis.window = {
    location: fakeLocation,
    history: fakeHistory,
    addEventListener() {},
    removeEventListener() {},
    scrollX: 0,
    scrollY: 0,
  }
  globalThis.document = {
    querySelector() { return null },
    addEventListener() {},
    removeEventListener() {},
  }

  try {
    return fn({ replaceCalls, pushCalls, fakeLocation, fakeHistory })
  } finally {
    if (prevWindow === undefined) delete globalThis.window
    else globalThis.window = prevWindow
    if (prevDocument === undefined) delete globalThis.document
    else globalThis.document = prevDocument
  }
}

test('T3: sanitizeBrowserLocationBeforeRouter scrubs legacy hash & secrets BEFORE createWebHistory writes history.state', () => {
  // 1. 根部署旧书签含外层及 hash 内敏感参数
  withSimulatedBrowserWindow(
    'https://console.example/?outer_token=OUTER_SECRET#/accounts?channel=chatgpt&status=limited&page=2&token=HASH_SECRET',
    null,
    ({ replaceCalls, pushCalls, fakeHistory }) => {
      sanitizeBrowserLocationBeforeRouter('/')
      const history = createWebHistory('/')

      assert.equal(pushCalls.length, 0)
      assert.equal(replaceCalls.length, 1, 'must perform single pre-router replaceState without redundant second write')
      assert.equal(replaceCalls[0].url, '/accounts?channel=chatgpt&status=limited&page=2')
      assert.equal(replaceCalls[0].state.current, '/accounts?channel=chatgpt&status=limited&page=2')
      assert.equal(JSON.stringify(replaceCalls).includes('OUTER_SECRET'), false)
      assert.equal(JSON.stringify(replaceCalls).includes('HASH_SECRET'), false)
      assert.equal(history.location, '/accounts?channel=chatgpt&status=limited&page=2')
      assert.equal(fakeHistory.state.current, '/accounts?channel=chatgpt&status=limited&page=2')
      history.destroy()
    },
  )

  // 2. 前缀部署 /jovemage/ 下旧 /#/settings 迁移至 /jovemage/settings/basic
  withSimulatedBrowserWindow(
    'https://console.example/jovemage/#/settings?password=LEAK',
    null,
    ({ replaceCalls, fakeHistory }) => {
      sanitizeBrowserLocationBeforeRouter('/jovemage/')
      const history = createWebHistory('/jovemage/')

      assert.equal(replaceCalls.length, 1)
      assert.equal(replaceCalls[0].url, '/jovemage/settings/basic')
      assert.equal(replaceCalls[0].state.current, '/settings/basic')
      assert.equal(JSON.stringify(replaceCalls).includes('LEAK'), false)
      assert.equal(history.location, '/settings/basic')
      assert.equal(fakeHistory.state.current, '/settings/basic')
      history.destroy()
    },
  )

  // 3. 刷新已有受污染 history.state（含脏 back/forward/自定义草稿字段）
  withSimulatedBrowserWindow(
    'https://console.example/jovemage/settings/security?api_key=SK_LEAK',
    {
      back: '/accounts?token=BACK_LEAK',
      current: '/settings/security?api_key=SK_LEAK',
      forward: 'https://evil.com/phish',
      position: 4,
      replaced: false,
      scroll: null,
      draftPassword: 'SHOULD_BE_DROPPED',
    },
    ({ replaceCalls, fakeHistory }) => {
      sanitizeBrowserLocationBeforeRouter('/jovemage/')
      const history = createWebHistory('/jovemage/')

      assert.equal(replaceCalls.length, 1)
      assert.equal(replaceCalls[0].url, '/jovemage/settings/security')
      assert.equal(fakeHistory.state.current, '/settings/security')
      assert.equal(fakeHistory.state.back, null)
      assert.equal(fakeHistory.state.forward, null)
      assert.equal(fakeHistory.state.position, 4)
      assert.equal('draftPassword' in fakeHistory.state, false)
      assert.equal(JSON.stringify(fakeHistory.state).includes('LEAK'), false)
      assert.equal(JSON.stringify(fakeHistory.state).includes('SHOULD_BE_DROPPED'), false)
      assert.equal(history.location, '/settings/security')
      history.destroy()
    },
  )
})

test('T1: buildAppRoutes generates all console pages, 9 settings sub-routes, meta fields, and safe redirects', async () => {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: buildAppRoutes(),
  })

  // 验证 9 个设置子路由与稳定 shellKey/parentNav/pageTitle
  for (const tabPage of SETTINGS_TAB_PAGES) {
    await router.push(tabPage.canonicalPath)
    const cur = router.currentRoute.value
    assert.equal(cur.name, tabPage.name)
    assert.equal(cur.path, tabPage.canonicalPath)
    assert.equal(cur.meta.requiresAuth, true)
    assert.equal(cur.meta.shellKey, 'settings')
    assert.equal(cur.meta.parentNav, 'settings')
    assert.equal(cur.meta.settingsTab, tabPage.settingsTab)
    assert.equal(cur.meta.pageTitle, tabPage.pageTitle)
    assert.equal(cur.meta.tabLabel, tabPage.tabLabel)
    assert.equal(cur.meta.channelId, tabPage.channelId)
  }

  // `/settings`、无效设置子路径与带脏查询词均回正到 settings-basic 且剥离 query/hash
  for (const raw of ['/settings', '/settings?token=LEAK#frag', '/settings/unknown?x=1', '/settings/channels/firefly', '/settings/keys']) {
    await router.push(raw)
    assert.equal(router.currentRoute.value.name, 'settings-basic', `expected settings-basic for ${raw}`)
    assert.equal(router.currentRoute.value.fullPath, '/settings/basic', `must drop query/hash for ${raw}`)
  }

  // `/keys` 独立一级路由
  await router.push('/keys?status=enabled&page=2')
  assert.equal(router.currentRoute.value.name, 'keys')
  assert.equal(router.currentRoute.value.meta.shellKey, 'keys')
  assert.equal(router.currentRoute.value.meta.parentNav, 'keys')
  assert.equal(router.currentRoute.value.meta.queryPolicy, 'keys')

  // 未知控制台页面安全回概览且剥离脏参数
  await router.push('/nonexistent-console-page?secret=1#bad')
  assert.equal(router.currentRoute.value.name, 'dashboard')
  assert.equal(router.currentRoute.value.fullPath, '/')
})

test('T2: beforeEach enforces setup-first gate, never calls /auth/status when setup needed/interrupted, and setup error never claims', async () => {
  const prevAdapter = apiClient.defaults.adapter
  setUnauthorizedHandler(null)

  try {
    // Case A: 未安装 (needs_setup=true) 禁止调用 /auth/status
    {
      setActivePinia(createPinia())
      let authStatusCalls = 0
      apiClient.defaults.adapter = async (config) => {
        if (config.url === '/auth/setup') {
          return makeAxiosResponse(config, 200, { needs_setup: true, interrupted: false })
        }
        if (config.url === '/auth/status') {
          authStatusCalls += 1
          return makeAxiosResponse(config, 200, { authenticated: false })
        }
        return makeAxiosResponse(config, 200, {})
      }

      const authStore = useAuthStore()
      const router = createRouter({ history: createMemoryHistory(), routes: buildAppRoutes() })
      router.beforeEach(createAuthBeforeEachGuard(() => authStore))

      await router.push('/accounts?channel=chatgpt&page=2')
      assert.equal(router.currentRoute.value.name, 'setup')
      assert.equal(router.currentRoute.value.fullPath, '/setup')
      assert.equal(authStatusCalls, 0, 'must never call /auth/status when needs_setup=true')

      await router.push('/login')
      assert.equal(router.currentRoute.value.name, 'setup')
      assert.equal(authStatusCalls, 0)
    }

    // Case B: 安装中断锁定 (interrupted=true) 仅开放 /setup
    {
      setActivePinia(createPinia())
      let authStatusCalls = 0
      apiClient.defaults.adapter = async (config) => {
        if (config.url === '/auth/setup') {
          return makeAxiosResponse(config, 200, { needs_setup: false, interrupted: true })
        }
        if (config.url === '/auth/status') {
          authStatusCalls += 1
        }
        return makeAxiosResponse(config, 200, {})
      }

      const authStore = useAuthStore()
      const router = createRouter({ history: createMemoryHistory(), routes: buildAppRoutes() })
      router.beforeEach(createAuthBeforeEachGuard(() => authStore))

      await router.push('/settings/security')
      assert.equal(router.currentRoute.value.name, 'setup')
      assert.equal(authStatusCalls, 0, 'must never call /auth/status when setupInterrupted=true')
    }

    // Case C: /auth/setup 探测报错不触发首装认领
    {
      setActivePinia(createPinia())
      apiClient.defaults.adapter = async (config) => {
        if (config.url === '/auth/setup') {
          throw makeAxiosError(config, 503, { error: 'service unavailable' })
        }
        if (config.url === '/auth/status') {
          return makeAxiosResponse(config, 200, { authenticated: false })
        }
        return makeAxiosResponse(config, 200, {})
      }

      const authStore = useAuthStore()
      const router = createRouter({ history: createMemoryHistory(), routes: buildAppRoutes() })
      router.beforeEach(createAuthBeforeEachGuard(() => authStore))

      await router.push('/accounts?channel=chatgpt&page=2')
      assert.equal(router.currentRoute.value.name, 'login', 'setup probe error must NOT redirect to /setup')
      assert.equal(router.currentRoute.value.query.redirect, '/accounts?channel=chatgpt&page=2')
    }
  } finally {
    apiClient.defaults.adapter = prevAdapter
  }
})

test('T2 & T3: login guard safely redirects authenticated users, normalizes dirty login query without loops, and guards protected routes', async () => {
  const prevAdapter = apiClient.defaults.adapter
  setUnauthorizedHandler(null)

  try {
    setActivePinia(createPinia())
    let authenticated = false
    apiClient.defaults.adapter = async (config) => {
      if (config.url === '/auth/setup') {
        return makeAxiosResponse(config, 200, { needs_setup: false, interrupted: false })
      }
      if (config.url === '/auth/status') {
        return makeAxiosResponse(
          config,
          200,
          authenticated
            ? { authenticated: true, csrf_token: 'CSRF_OK', version: '0.9.1' }
            : { authenticated: false },
        )
      }
      return makeAxiosResponse(config, 200, {})
    }

    const authStore = useAuthStore()
    const router = createRouter({ history: createMemoryHistory(), routes: buildAppRoutes() })
    router.beforeEach(createAuthBeforeEachGuard(() => authStore))

    // 1. 已安装未登录访问 /setup -> /login
    await router.push('/setup')
    assert.equal(router.currentRoute.value.name, 'login')
    assert.deepEqual(router.currentRoute.value.query, {})

    // 2. 未登录直达受保护列表页（带敏感参数）-> /login?redirect=<清洗后地址>
    await router.push('/accounts?channel=chatgpt&status=limited&page=2&token=SECRET')
    assert.equal(router.currentRoute.value.name, 'login')
    assert.equal(router.currentRoute.value.query.redirect, '/accounts?channel=chatgpt&status=limited&page=2')
    assert.equal(router.currentRoute.value.fullPath.includes('SECRET'), false)

    // 3. 未登录访问 / -> 干净 /login（无 redirect=/）
    await router.push('/')
    assert.equal(router.currentRoute.value.name, 'login')
    assert.deepEqual(router.currentRoute.value.query, {})

    // 4. 未登录访问脏 /login?redirect=https://evil.com&extra=1#frag -> 清洗为干净 /login
    await router.push('/login?redirect=https://evil.com&extra=1#frag')
    assert.equal(router.currentRoute.value.name, 'login')
    assert.deepEqual(router.currentRoute.value.query, {})
    assert.equal(router.currentRoute.value.hash, '')

    // 5. 未登录访问带多参数合法 redirect 的 /login -> 保持稳定无循环
    await router.push({ name: 'login', query: { redirect: '/logs?type=all&channel=vivify&status=failed' } })
    assert.equal(router.currentRoute.value.name, 'login')
    assert.equal(router.currentRoute.value.query.redirect, '/logs?type=all&channel=vivify&status=failed')

    // 6. 已登录状态下打开带合法 redirect 的 /login -> replace 消费目标
    authenticated = true
    authStore.clearIdentity()
    await router.push({ name: 'login', query: { redirect: '/keys?status=enabled&page=2' } })
    assert.equal(router.currentRoute.value.name, 'keys')
    assert.deepEqual(router.currentRoute.value.query, { status: 'enabled', page: '2' })

    // 7. 已登录状态下打开带恶意 redirect 的 /login -> 回概览
    await router.push({ name: 'login', query: { redirect: '//evil.com/steal' } })
    assert.equal(router.currentRoute.value.name, 'dashboard')
    assert.equal(router.currentRoute.value.fullPath, '/')

    // 8. 已登录访问 /setup -> 回概览
    await router.push('/setup')
    assert.equal(router.currentRoute.value.name, 'dashboard')

    // 9. 已登录访问非列表页带脏 query -> 自动剥离
    await router.push('/settings/security?secret=LEAK')
    assert.equal(router.currentRoute.value.name, 'settings-security')
    assert.deepEqual(router.currentRoute.value.query, {})

    // 10. 已登录访问裸 /accounts -> 保持裸 query，交由 useListRouteState 读取个人偏好
    await router.push('/accounts')
    assert.equal(router.currentRoute.value.name, 'accounts')
    assert.deepEqual(router.currentRoute.value.query, {})
  } finally {
    apiClient.defaults.adapter = prevAdapter
    clearCsrfToken()
  }
})

test('T2: apiClient sessionEpoch coalesces concurrent 401s, ignores stale-epoch 401s, preserves auth exceptions, and injects CSRF safely', async () => {
  const prevAdapter = apiClient.defaults.adapter
  clearCsrfToken()
  bumpSessionEpoch()

  try {
    let handlerCalls = 0
    let handlerGate = createDeferred()
    setUnauthorizedHandler(async () => {
      handlerCalls += 1
      await handlerGate.promise
    })

    setCsrfToken('CSRF_EPOCH_1')
    const capturedHeaders = []

    const d1 = createDeferred()
    const d2 = createDeferred()
    const d3 = createDeferred()
    const staleReq = createDeferred()
    const allDispatched = createDeferred()
    let dispatchedCount = 0

    apiClient.defaults.adapter = async (config) => {
      capturedHeaders.push({
        url: config.url,
        method: String(config.method || 'get').toUpperCase(),
        csrf: config.headers?.get?.('X-CSRF-Token') || config.headers?.['X-CSRF-Token'] || '',
        hasEpochHeader: Boolean(config.headers?.get?.('__sessionEpoch')),
      })
      dispatchedCount += 1
      if (dispatchedCount === 4) {
        allDispatched.resolve()
      }

      if (config.url === '/api/r1') {
        await d1.promise
        throw makeAxiosError(config, 401, { detail: 'session expired' })
      }
      if (config.url === '/api/r2') {
        await d2.promise
        throw makeAxiosError(config, 401, { detail: 'session expired' })
      }
      if (config.url === '/api/r3') {
        await d3.promise
        throw makeAxiosError(config, 401, { detail: 'session expired' })
      }
      if (config.url === '/api/stale-from-epoch-1') {
        await staleReq.promise
        throw makeAxiosError(config, 401, { detail: 'late 401' })
      }
      if (config.url === '/auth/login' || config.url === '/auth/status' || config.url === '/auth/setup' || config.url === '/auth/logout') {
        throw makeAxiosError(config, 401, { detail: 'auth endpoint 401' })
      }
      if (config.url === '/api/auth/password') {
        const body = typeof config.data === 'string' ? JSON.parse(config.data) : config.data
        if (body?.wrongOld) {
          throw makeAxiosError(config, 401, { code: 'invalid_credentials', error: 'wrong password' })
        }
        throw makeAxiosError(config, 401, { code: 'unauthorized', error: 'session expired' })
      }
      return makeAxiosResponse(config, 200, { ok: true })
    }

    // 同时发起 3 个并发 401 请求 + 1 个稍后在重登后才返回的滞后请求
    const p1 = apiClient.get('/api/r1').catch((e) => e)
    const p2 = apiClient.post('/api/r2', {}).catch((e) => e)
    const p3 = apiClient.get('/api/r3').catch((e) => e)
    const pStale = apiClient.get('/api/stale-from-epoch-1').catch((e) => e)

    // 确认 GET 不带 CSRF、POST 带 CSRF，且 __sessionEpoch 绝不透传至请求头
    await allDispatched.promise
    const getEntry = capturedHeaders.find((h) => h.url === '/api/r1')
    const postEntry = capturedHeaders.find((h) => h.url === '/api/r2')
    assert.equal(getEntry?.csrf, '')
    assert.equal(postEntry?.csrf, 'CSRF_EPOCH_1')
    assert.equal(capturedHeaders.every((h) => !h.hasEpochHeader), true)

    const epochBefore401 = getSessionEpoch()
    let settledCount = 0
    void p1.then(() => { settledCount += 1 })
    void p2.then(() => { settledCount += 1 })
    void p3.then(() => { settledCount += 1 })

    d1.resolve()
    d2.resolve()
    d3.resolve()

    // 给事件循环数个微任务：3 个并发 401 必须合并为仅 1 次 handler 调用，且在 handler 完成前不提前 reject
    await new Promise((r) => setTimeout(r, 15))
    assert.equal(handlerCalls, 1, 'concurrent 401s in same epoch must coalesce to exactly one unauthorizedHandler call')
    assert.equal(getCsrfToken(), '', 'CSRF token must be cleared immediately on current-epoch 401')
    assert.ok(getSessionEpoch() > epochBefore401, 'sessionEpoch must advance on current-epoch 401')
    assert.equal(settledCount, 0, 'coalesced 401s must wait for the single unauthorizedPromise')

    // 放行单次跳转 Promise
    handlerGate.resolve()
    const [e1, e2, e3] = await Promise.all([p1, p2, p3])
    assert.equal(e1.status, 401)
    assert.equal(e2.status, 401)
    assert.equal(e3.status, 401)
    assert.equal(handlerCalls, 1)

    // 模拟管理员重新登录进入新代次并写入新 CSRF
    bumpSessionEpoch()
    setCsrfToken('CSRF_NEW_SESSION')
    const epochAfterRelogin = getSessionEpoch()

    // 旧代次滞后请求此时才返回 401：绝不能破坏新会话或再次触发 unauthorizedHandler
    staleReq.resolve()
    const staleErr = await pStale
    assert.equal(staleErr.status, 401)
    assert.equal(handlerCalls, 1, 'stale-epoch 401 must NEVER invoke unauthorizedHandler')
    assert.equal(getCsrfToken(), 'CSRF_NEW_SESSION', 'stale-epoch 401 must NEVER wipe new session CSRF')
    assert.equal(getSessionEpoch(), epochAfterRelogin, 'stale-epoch 401 must NEVER bump current sessionEpoch')

    // 验证 401 例外端点（login / status / setup / logout / 改密旧密码错误）绝不触发 unauthorizedHandler
    handlerGate = createDeferred()
    handlerGate.resolve()
    for (const url of ['/auth/login', '/auth/status', '/auth/setup', '/auth/logout']) {
      await assert.rejects(() => apiClient.post(url, {}))
    }
    await assert.rejects(() => apiClient.post('/api/auth/password', { wrongOld: true }))
    assert.equal(handlerCalls, 1, 'auth probes, login/logout, and password invalid_credentials must not trigger 401 handler')
    assert.equal(getCsrfToken(), 'CSRF_NEW_SESSION')

    // 改密请求遭遇真正的会话过期（非 invalid_credentials）应正常触发 401 失效
    await assert.rejects(() => apiClient.post('/api/auth/password', { wrongOld: false }))
    assert.equal(handlerCalls, 2, 'genuine session expiry on /api/auth/password must trigger unauthorizedHandler')
  } finally {
    apiClient.defaults.adapter = prevAdapter
    setUnauthorizedHandler(null)
    clearCsrfToken()
  }
})

test('T2: authStore epoch guards block stale checkAuth resurrection, protect new login CSRF, and suppress late 401 after explicit logout/password change', async () => {
  const prevAdapter = apiClient.defaults.adapter

  try {
    // 场景 1: 过期 checkAuth 在 logout 后返回 authenticated:true，绝不可恢复旧身份或污染 CSRF
    {
      setActivePinia(createPinia())
      const slowProbe = createDeferred()
      let unauthorizedCount = 0
      setUnauthorizedHandler(() => { unauthorizedCount += 1 })

      apiClient.defaults.adapter = async (config) => {
        if (config.url === '/auth/status') {
          return await slowProbe.promise
        }
        if (config.url === '/auth/logout') {
          return makeAxiosResponse(config, 200, { ok: true })
        }
        if (config.url === '/api/late-after-logout') {
          throw makeAxiosError(config, 401, { detail: 'expired after logout' })
        }
        return makeAxiosResponse(config, 200, {})
      }

      const authStore = useAuthStore()
      authStore.isLoggedIn = true
      setCsrfToken('OLD_CSRF')

      const probePromise = authStore.checkAuth(true)
      const inFlightBeforeLogout = createDeferred()
      const prevAdapterInner = apiClient.defaults.adapter
      apiClient.defaults.adapter = async (config) => {
        if (config.url === '/api/late-after-logout') {
          await inFlightBeforeLogout.promise
          throw makeAxiosError(config, 401, { detail: 'expired after logout' })
        }
        return prevAdapterInner(config)
      }
      const lateApiCall = apiClient.get('/api/late-after-logout').catch((e) => e)
      await new Promise((r) => setTimeout(r, 0))

      await authStore.logout()
      assert.equal(authStore.isLoggedIn, false)
      assert.equal(getCsrfToken(), '')

      // 迟到 401 在主动退出后返回 -> 绝不触发带 redirect 的重登处理
      inFlightBeforeLogout.resolve()
      await lateApiCall
      assert.equal(unauthorizedCount, 0, 'late 401 after explicit logout must not trigger unauthorizedHandler')

      // 过期的 /auth/status 此时才返回 authenticated:true -> 绝不可复活旧会话
      slowProbe.resolve(makeAxiosResponse({ url: '/auth/status' }, 200, {
        authenticated: true,
        csrf_token: 'STALE_CSRF',
        version: '0.9.1',
      }))
      const probeResult = await probePromise
      assert.equal(probeResult, false)
      assert.equal(authStore.isLoggedIn, false)
      assert.equal(getCsrfToken(), '', 'stale checkAuth must not restore OLD/STALE CSRF after logout')
    }

    // 场景 2: 过期 checkAuth(authenticated:false) 在新 login 成功后才返回，绝不可抹除新会话或新 CSRF
    {
      setActivePinia(createPinia())
      const slowFalseProbe = createDeferred()
      apiClient.defaults.adapter = async (config) => {
        if (config.url === '/auth/status') {
          return await slowFalseProbe.promise
        }
        if (config.url === '/auth/login') {
          return makeAxiosResponse(config, 200, {
            authenticated: true,
            csrf_token: 'FRESH_LOGIN_CSRF',
            version: '0.9.1',
          })
        }
        return makeAxiosResponse(config, 200, {})
      }

      const authStore = useAuthStore()
      const oldProbe = authStore.checkAuth(true)
      const ok = await authStore.login('admin-pass-123')
      assert.equal(ok, true)
      assert.equal(authStore.isLoggedIn, true)
      assert.equal(getCsrfToken(), 'FRESH_LOGIN_CSRF')

      slowFalseProbe.resolve(makeAxiosResponse({ url: '/auth/status' }, 200, { authenticated: false }))
      await oldProbe

      assert.equal(authStore.isLoggedIn, true, 'stale unauthenticated checkAuth must not clear fresh login')
      assert.equal(getCsrfToken(), 'FRESH_LOGIN_CSRF', 'stale unauthenticated checkAuth must not wipe fresh CSRF')
    }

    // 场景 3: 改密成功后迟到 401 不触发带 redirect 跳转
    {
      setActivePinia(createPinia())
      let unauthorizedCount = 0
      setUnauthorizedHandler(() => { unauthorizedCount += 1 })
      const lateAfterPwChange = createDeferred()

      apiClient.defaults.adapter = async (config) => {
        if (config.url === '/api/late-pw') {
          await lateAfterPwChange.promise
          throw makeAxiosError(config, 401, { detail: 'revoked' })
        }
        if (config.url === '/api/auth/password') {
          return makeAxiosResponse(config, 200, { ok: true })
        }
        return makeAxiosResponse(config, 200, {})
      }

      const authStore = useAuthStore()
      authStore.isLoggedIn = true
      setCsrfToken('PW_CSRF')

      const lateReq = apiClient.get('/api/late-pw').catch((e) => e)
      await new Promise((r) => setTimeout(r, 0))

      await authStore.changePassword('oldpass123', 'newpass123')
      assert.equal(authStore.isLoggedIn, false)
      assert.equal(getCsrfToken(), '')

      lateAfterPwChange.resolve()
      await lateReq
      assert.equal(unauthorizedCount, 0, 'late 401 after changePassword must not trigger unauthorizedHandler')
    }

    // 场景 4: 401 强制失效旁路：捕获当前安全路由、触发强制清理、跳过多余 /auth/status 探测
    {
      setActivePinia(createPinia())
      let authStatusCalls = 0
      let cleanupTriggered = 0
      const stopCleanup = onForcedSessionCleanup(() => {
        cleanupTriggered += 1
      })

      apiClient.defaults.adapter = async (config) => {
        if (config.url === '/auth/setup') {
          return makeAxiosResponse(config, 200, { needs_setup: false, interrupted: false })
        }
        if (config.url === '/auth/status') {
          authStatusCalls += 1
          return makeAxiosResponse(config, 200, { authenticated: false })
        }
        return makeAxiosResponse(config, 200, {})
      }

      const authStore = useAuthStore()
      authStore.isLoggedIn = true
      const router = createRouter({ history: createMemoryHistory(), routes: buildAppRoutes() })
      router.beforeEach(createAuthBeforeEachGuard(() => authStore))

      await router.push('/settings/security')
      assert.equal(router.currentRoute.value.name, 'settings-security')

      const safe = resolveSafeLoginRedirect(router.currentRoute.value.fullPath)
      assert.equal(safe.valid, true)
      assert.equal(safe.fullPath, '/settings/security')

      await runWithForcedNavigationBypass(async () => {
        assert.equal(isForcedNavigationBypassActive(), true)
        authStore.clearIdentity()
        await router.replace({ name: 'login', query: { redirect: safe.fullPath } })
      })

      stopCleanup()
      assert.equal(isForcedNavigationBypassActive(), false)
      assert.equal(cleanupTriggered, 1)
      assert.equal(router.currentRoute.value.name, 'login')
      assert.equal(router.currentRoute.value.query.redirect, '/settings/security')
      assert.equal(authStatusCalls, 0, 'forced bypass redirect to /login must skip redundant /auth/status')
    }
  } finally {
    apiClient.defaults.adapter = prevAdapter
    setUnauthorizedHandler(null)
    clearCsrfToken()
  }
})

test('T8 & architecture invariants: index.html uses %BASE_URL%, no legacy hash checks or duplicate route tables remain', () => {
  const indexHtml = fs.readFileSync(path.join(webVueRoot, 'index.html'), 'utf8')
  assert.match(indexHtml, /href="%BASE_URL%logo\.svg\?v=0\.1\.0"/)
  assert.match(indexHtml, /src="%BASE_URL%vendor\/echarts\/echarts\.min\.js"/)
  assert.equal(indexHtml.includes('href="/logo.svg'), false)
  assert.equal(indexHtml.includes('src="/vendor/echarts/'), false)

  const clientSrc = fs.readFileSync(path.join(srcRoot, 'api/client.ts'), 'utf8')
  assert.equal(clientSrc.includes('window.location.hash'), false, 'api/client.ts must not inspect window.location.hash')
  assert.equal(clientSrc.includes('isRedirectingToLogin'), false, 'api/client.ts must not use legacy 200ms timer lock')

  const loginSrc = fs.readFileSync(path.join(srcRoot, 'views/Login.vue'), 'utf8')
  assert.equal(loginSrc.includes('ALLOWED_REDIRECT_PREFIXES'), false, 'Login.vue must not keep hardcoded redirect prefix list')
  assert.equal(loginSrc.includes('resolveSafeLoginRedirect'), true)

  const shellSrc = fs.readFileSync(path.join(srcRoot, 'layouts/AppShell.vue'), 'utf8')
  assert.equal(shellSrc.includes('PRIMARY_NAV_PAGES'), true)
  assert.equal(shellSrc.includes('UTILITY_NAV_PAGES'), true)
  assert.equal(shellSrc.includes('CACHED_CONSOLE_VIEW_NAMES'), true)
  assert.equal(shellSrc.includes('getConsoleLoaderByNav'), true)
  assert.equal(shellSrc.includes('runWithForcedNavigationBypass'), true)
  assert.equal(shellSrc.includes('resolveShellKey'), true)
  assert.equal(shellSrc.includes('resolveShellKey(to) !== resolveShellKey(from)'), true)
  assert.equal(shellSrc.includes('authStore.isLoggingOut'), true)
  assert.equal(shellSrc.includes('routeTitleMap'), false, 'AppShell.vue must not duplicate routeTitleMap')
  assert.equal(shellSrc.includes('routeViewLoaders'), false, 'AppShell.vue must not duplicate routeViewLoaders')

  const mainSrc = fs.readFileSync(path.join(srcRoot, 'main.ts'), 'utf8')
  assert.equal(mainSrc.includes('authStore.isLoggingOut'), true, 'main.ts unauthorizedHandler must skip during explicit logout')

  const monitorSrc = fs.readFileSync(path.join(srcRoot, 'views/Monitor.vue'), 'utf8')
  assert.equal(monitorSrc.includes('onForcedSessionCleanup'), true, 'Monitor.vue must stop polling on forced session cleanup')

  const storageModalSrc = fs.readFileSync(path.join(srcRoot, 'components/ai/GalleryStorageModal.vue'), 'utf8')
  assert.equal(storageModalSrc.includes('onForcedSessionCleanup'), true, 'GalleryStorageModal.vue must stop polling on forced session cleanup')

  assert.equal(loginSrc.includes('if (isLoading.value || !password.value) return'), true, 'Login.vue must guard against duplicate submit')
})

test('C-1 regression: beforeEach fail-closed strips dirty query/hash/case on uppercase paths, query backslashes, and trailing whitespace', async () => {
  const prevAdapter = apiClient.defaults.adapter
  setUnauthorizedHandler(null)

  try {
    setActivePinia(createPinia())
    apiClient.defaults.adapter = async (config) => {
      if (config.url === '/auth/setup') {
        return makeAxiosResponse(config, 200, { needs_setup: false, interrupted: false })
      }
      if (config.url === '/auth/status') {
        return makeAxiosResponse(config, 200, { authenticated: true, csrf_token: 'CSRF_OK', version: '0.9.1' })
      }
      return makeAxiosResponse(config, 200, {})
    }

    const authStore = useAuthStore()
    authStore.isLoggedIn = true
    const router = createRouter({ history: createMemoryHistory(), routes: buildAppRoutes() })
    router.beforeEach(createAuthBeforeEachGuard(() => authStore))

    // 1. 大写路径 + 敏感参数 + 非安全 hash：绝不放行，强制规范化为 /accounts
    await router.push('/ACCOUNTS?token=SECRET#evil=1')
    assert.equal(router.currentRoute.value.name, 'accounts')
    assert.equal(router.currentRoute.value.path, '/accounts')
    assert.deepEqual(router.currentRoute.value.query, {})
    assert.equal(router.currentRoute.value.hash, '')
    assert.equal(router.currentRoute.value.fullPath, '/accounts')

    // 2. 大写路径保留合法筛选与显式 page_size，剥离敏感参数与脏 hash
    await router.push('/ACCOUNTS?channel=chatgpt&page_size=50&token=SECRET#evil=1')
    assert.equal(router.currentRoute.value.path, '/accounts')
    assert.deepEqual(router.currentRoute.value.query, { channel: 'chatgpt', page_size: '50' })
    assert.equal(router.currentRoute.value.hash, '')

    // 3. query 含反斜杠 + 脏 hash：保留合法筛选，剥离敏感参数与脏 hash
    await router.push('/accounts?channel=chatgpt&token=a\\b#evil=1')
    assert.equal(router.currentRoute.value.path, '/accounts')
    assert.deepEqual(router.currentRoute.value.query, { channel: 'chatgpt' })
    assert.equal(router.currentRoute.value.hash, '')

    // 4. 含尾空白的非法 query（触发 safeTarget valid=false）：绝不放行，fail-closed 重写
    await router.push({ path: '/accounts', query: { channel: 'chatgpt', token: 'trail ' }, hash: '#evil=1' })
    assert.equal(router.currentRoute.value.path, '/accounts')
    assert.deepEqual(router.currentRoute.value.query, { channel: 'chatgpt' })
    assert.equal(router.currentRoute.value.hash, '')

    // 5. 非列表页大写路径（有/无 query）均强制规范到 canonicalPath
    await router.push('/SETTINGS/SECURITY?secret=1#evil=1')
    assert.equal(router.currentRoute.value.name, 'settings-security')
    assert.equal(router.currentRoute.value.path, '/settings/security')
    assert.deepEqual(router.currentRoute.value.query, {})
    assert.equal(router.currentRoute.value.hash, '')

    await router.push('/SETTINGS/SECURITY')
    assert.equal(router.currentRoute.value.path, '/settings/security')
  } finally {
    apiClient.defaults.adapter = prevAdapter
    clearCsrfToken()
  }
})

test('C-2 & W-3 regressions: logout in-flight 401 never triggers redirect, slow logout finally never wipes new session/CSRF, and login ignores concurrent checkAuth failure', async () => {
  const prevAdapter = apiClient.defaults.adapter

  try {
    // C-2A: 登出在途轮询 401 不触发带 redirect 登录跳转，且 /auth/logout 显式携带旧 CSRF 并防重入
    {
      setActivePinia(createPinia())
      const authStore = useAuthStore()
      const router = createRouter({ history: createMemoryHistory(), routes: buildAppRoutes() })
      router.beforeEach(createAuthBeforeEachGuard(() => authStore))

      const logoutGate = createDeferred()
      let logoutCalls = 0
      let logoutCsrfHeader = ''
      let pollCsrfHeader = ''
      let redirectTriggeredCount = 0

      apiClient.defaults.adapter = async (config) => {
        if (config.url === '/auth/setup') {
          return makeAxiosResponse(config, 200, { needs_setup: false, interrupted: false })
        }
        if (config.url === '/auth/logout') {
          logoutCalls += 1
          logoutCsrfHeader = config.headers?.get?.('X-CSRF-Token') || config.headers?.['X-CSRF-Token'] || ''
          await logoutGate.promise
          return makeAxiosResponse(config, 200, { ok: true })
        }
        if (config.url === '/api/monitor/realtime') {
          pollCsrfHeader = config.headers?.get?.('X-CSRF-Token') || config.headers?.['X-CSRF-Token'] || ''
          throw makeAxiosError(config, 401, { detail: 'session revoked during logout' })
        }
        return makeAxiosResponse(config, 200, {})
      }

      // 复用 main.ts 同口径 unauthorizedHandler
      setUnauthorizedHandler(async () => {
        if (authStore.isLoggingOut) return
        redirectTriggeredCount += 1
        await router.replace({ name: 'login', query: { redirect: '/monitor' } })
      })

      authStore.isLoggedIn = true
      authStore.csrfToken = 'OLD_LOGOUT_CSRF'
      setCsrfToken('OLD_LOGOUT_CSRF')
      await router.push('/monitor')
      assert.equal(router.currentRoute.value.name, 'monitor')

      const logoutPromise = authStore.logout()
      // 并发二次登出直接防重返回
      await authStore.logout()
      assert.equal(authStore.isLoggingOut, true)
      assert.equal(authStore.isLoggedIn, false)
      assert.equal(getCsrfToken(), '', 'global CSRF must be cleared immediately when logout starts')

      // 登出在途期间轮询收到 401（哪怕是登出推进代次后发出的新请求）
      await assert.rejects(() => apiClient.post('/api/monitor/realtime', {}))
      assert.equal(pollCsrfHeader, '', 'in-flight request during logout must not carry old CSRF')
      assert.equal(redirectTriggeredCount, 0, 'in-flight 401 during logout must NOT hijack redirect to login')
      assert.equal(router.currentRoute.value.query.redirect, undefined)

      logoutGate.resolve()
      await logoutPromise
      assert.equal(logoutCalls, 1, 'concurrent logout calls must deduplicate')
      assert.equal(logoutCsrfHeader, 'OLD_LOGOUT_CSRF', '/auth/logout must explicitly send saved CSRF token')
      assert.equal(authStore.isLoggingOut, false)
    }

    // C-2B: 慢登出尚未结束时管理员完成新登录，慢登出超时进入 finally 绝不抹除新会话与新 CSRF
    {
      setActivePinia(createPinia())
      setUnauthorizedHandler(null)
      const slowLogoutGate = createDeferred()

      apiClient.defaults.adapter = async (config) => {
        if (config.url === '/auth/logout') {
          await slowLogoutGate.promise
          throw makeAxiosError(config, 504, { detail: 'logout timeout' })
        }
        if (config.url === '/auth/login') {
          return makeAxiosResponse(config, 200, {
            authenticated: true,
            csrf_token: 'NEW_SESSION_CSRF',
            version: '0.9.2',
          })
        }
        return makeAxiosResponse(config, 200, {})
      }

      const authStore = useAuthStore()
      authStore.isLoggedIn = true
      authStore.csrfToken = 'OLD_SESSION_CSRF'
      setCsrfToken('OLD_SESSION_CSRF')

      const slowLogout = authStore.logout()
      assert.equal(authStore.isLoggingOut, true)

      const reloginOk = await authStore.login('admin-pass-new')
      assert.equal(reloginOk, true)
      assert.equal(authStore.isLoggedIn, true)
      assert.equal(authStore.csrfToken, 'NEW_SESSION_CSRF')
      assert.equal(getCsrfToken(), 'NEW_SESSION_CSRF')

      // 慢登出超时结束进入 finally
      slowLogoutGate.resolve()
      await slowLogout

      assert.equal(authStore.isLoggingOut, false)
      assert.equal(authStore.isLoggedIn, true, 'slow logout finally must NOT clear newer session')
      assert.equal(authStore.csrfToken, 'NEW_SESSION_CSRF', 'slow logout finally must NOT wipe newer store CSRF')
      assert.equal(getCsrfToken(), 'NEW_SESSION_CSRF', 'slow logout finally must NOT wipe newer client CSRF')
    }

    // W-3: 登录在途期间并发 checkAuth 报错，绝不调用 clearIdentity() 推进 sessionEpoch 破坏成功登录
    {
      setActivePinia(createPinia())
      setUnauthorizedHandler(null)
      const loginGate = createDeferred()

      apiClient.defaults.adapter = async (config) => {
        if (config.url === '/auth/login') {
          await loginGate.promise
          return makeAxiosResponse(config, 200, {
            authenticated: true,
            csrf_token: 'LOGIN_WIN_CSRF',
            version: '0.9.2',
          })
        }
        if (config.url === '/auth/status') {
          throw makeAxiosError(config, 503, { detail: 'transient status failure' })
        }
        return makeAxiosResponse(config, 200, {})
      }

      const authStore = useAuthStore()
      const loginPromise = authStore.login('admin-pass-123')
      assert.equal(authStore.isLoggingIn, true)

      // 并发触发 checkAuth 并遭遇报错
      const probeResult = await authStore.checkAuth(true)
      assert.equal(probeResult, false)
      assert.equal(authStore.isLoggingIn, true)

      // 放行登录成功响应
      loginGate.resolve()
      const loginOk = await loginPromise
      assert.equal(loginOk, true, 'concurrent checkAuth error during login must NOT invalidate successful login')
      assert.equal(authStore.isLoggingIn, false)
      assert.equal(authStore.isLoggedIn, true)
      assert.equal(authStore.csrfToken, 'LOGIN_WIN_CSRF')
      assert.equal(getCsrfToken(), 'LOGIN_WIN_CSRF')
    }
  } finally {
    apiClient.defaults.adapter = prevAdapter
    setUnauthorizedHandler(null)
    clearCsrfToken()
  }
})
