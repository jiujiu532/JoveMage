import test from 'node:test'
import assert from 'node:assert/strict'
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { registerHooks } from 'node:module'
import { computed, createRenderer, effectScope, h, nextTick, reactive } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { compileScript, compileTemplate, parse as parseSfc } from '@vue/compiler-sfc'
import ts from 'typescript'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const webVueRoot = path.resolve(__dirname, '../..')
const srcRoot = path.join(webVueRoot, 'src')

function resolveTsFile(candidateBase) {
  if (fs.existsSync(candidateBase) && fs.statSync(candidateBase).isFile()) {
    return pathToFileURL(candidateBase).href
  }
  for (const ext of ['.ts', '.js', '.mjs']) {
    const withExt = `${candidateBase}${ext}`
    if (fs.existsSync(withExt) && fs.statSync(withExt).isFile()) {
      return pathToFileURL(withExt).href
    }
  }
  return null
}

registerHooks({
  resolve(specifier, context, nextResolve) {
    if (specifier === 'nanocat-ui' || specifier === '@iconify/vue') {
      return {
        url: `virtual-ui:${specifier}`,
        shortCircuit: true,
      }
    }
    if (specifier.endsWith('.vue?real-sfc')) {
      const bare = specifier.slice(0, -'?real-sfc'.length)
      let absPath
      if (bare.startsWith('@/')) {
        absPath = path.join(srcRoot, bare.slice(2))
      } else {
        const parentDir = context.parentURL?.startsWith('file://')
          ? path.dirname(fileURLToPath(context.parentURL))
          : __dirname
        absPath = path.resolve(parentDir, bare)
      }
      return {
        url: `${pathToFileURL(absPath).href}?real-sfc`,
        shortCircuit: true,
      }
    }
    if (specifier.endsWith('.vue')) {
      return {
        url: `virtual-vue:${specifier}`,
        shortCircuit: true,
      }
    }
    if (specifier.startsWith('@/')) {
      const resolvedUrl = resolveTsFile(path.join(srcRoot, specifier.slice(2)))
      if (resolvedUrl) {
        return { url: resolvedUrl, shortCircuit: true }
      }
    }
    if (
      (specifier.startsWith('./') || specifier.startsWith('../'))
      && context.parentURL?.startsWith('file://')
      && !/\.[a-z0-9]+$/i.test(specifier)
    ) {
      const parentDir = path.dirname(fileURLToPath(context.parentURL))
      const resolvedUrl = resolveTsFile(path.resolve(parentDir, specifier))
      if (resolvedUrl) {
        return { url: resolvedUrl, shortCircuit: true }
      }
    }
    return nextResolve(specifier, context)
  },
  load(url, context, nextLoad) {
    if (url.startsWith('virtual-ui:')) {
      const pkg = url.slice('virtual-ui:'.length)
      if (pkg === '@iconify/vue') {
        return {
          format: 'module',
          shortCircuit: true,
          source: 'export const Icon = { name: "Icon", render() { return null } };\n',
        }
      }
      return {
        format: 'module',
        shortCircuit: true,
        source: [
          'const stub = (name) => ({ name, render() { return null } });',
          'export const Button = stub("Button");',
          'export const Checkbox = stub("Checkbox");',
          'export const EmptyState = stub("EmptyState");',
          'export const FormField = stub("FormField");',
          'export const Input = stub("Input");',
        ].join('\n'),
      }
    }
    if (url.endsWith('.vue?real-sfc')) {
      const absPath = fileURLToPath(url.slice(0, -'?real-sfc'.length))
      const source = fs.readFileSync(absPath, 'utf8')
      const { descriptor, errors } = parseSfc(source, { filename: absPath })
      if (errors.length > 0) {
        throw new Error(`Failed to parse SFC ${absPath}: ${errors.map((e) => e.message).join('; ')}`)
      }
      const compiled = compileScript(descriptor, {
        id: path.basename(absPath),
        inlineTemplate: false,
      })
      const transpiled = ts.transpileModule(compiled.content, {
        compilerOptions: {
          module: ts.ModuleKind.ESNext,
          target: ts.ScriptTarget.ES2022,
          verbatimModuleSyntax: false,
        },
        fileName: `${absPath}.ts`,
      })
      return {
        format: 'module',
        shortCircuit: true,
        source: transpiled.outputText,
      }
    }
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
const { AxiosHeaders } = await import('axios')

const pagesMod = await import('../../src/router/pages.ts')
const queryMod = await import('../../src/router/query.ts')
const targetMod = await import('../../src/router/target.ts')
const routerMod = await import('../../src/router/index.ts')
const clientMod = await import('../../src/api/client.ts')
const authStoreMod = await import('../../src/stores/auth.ts')
const confirmDialogMod = await import('../../src/composables/useConfirmDialog.ts')
const unsavedMod = await import('../../src/composables/useUnsavedGuard.ts')
const listRouteMod = await import('../../src/composables/useListRouteState.ts')
const handoffMod = await import('../../src/lib/opsHandoff.ts')
const imageTasksMod = await import('../../src/api/imageTasks.ts')
const diagnosticsMod = await import('../../src/api/diagnostics.ts')
const logsApiMod = await import('../../src/api/logs.ts')

const { default: LogsSfc } = await import('../../src/views/Logs.vue?real-sfc')
const { default: ImageTaskDetailModalSfc } = await import('../../src/components/logs/ImageTaskDetailModal.vue?real-sfc')
const { default: ImageTasksPanelSfc } = await import('../../src/views/logs/ImageTasksPanel.vue?real-sfc')
const { default: GallerySfc } = await import('../../src/views/Gallery.vue?real-sfc')
const { default: DebugCenterSfc } = await import('../../src/views/DebugCenter.vue?real-sfc')

const headlessRenderer = createRenderer({
  patchProp() {},
  insert() {},
  remove() {},
  createElement: (tag) => ({ tag }),
  createText: (text) => ({ text }),
  createComment: (text) => ({ comment: text }),
  setText() {},
  setElementText() {},
  parentNode: () => null,
  nextSibling: () => null,
})

function mountHeadlessSfc(sfc, { props = {}, router, pinia } = {}) {
  const prevWindow = globalThis.window
  const hadWindow = Object.prototype.hasOwnProperty.call(globalThis, 'window')
  if (!globalThis.window) {
    globalThis.window = {
      setTimeout: globalThis.setTimeout.bind(globalThis),
      clearTimeout: globalThis.clearTimeout.bind(globalThis),
      location: { origin: 'http://127.0.0.1:8080', pathname: '/', search: '', hash: '' },
    }
  }
  const reactiveProps = reactive({ ...props })
  const Comp = { ...sfc, render: () => null }
  let childVNode = null
  const Wrapper = {
    setup() {
      return () => {
        childVNode = h(Comp, reactiveProps)
        return childVNode
      }
    },
  }
  const app = headlessRenderer.createApp(Wrapper)
  if (pinia) app.use(pinia)
  if (router) app.use(router)
  app.mount({ tag: 'root' })
  return {
    props: reactiveProps,
    get setupState() {
      return childVNode?.component?.setupState
    },
    unmount() {
      app.unmount()
      if (!hadWindow) {
        delete globalThis.window
      } else {
        globalThis.window = prevWindow
      }
    },
  }
}

async function flushAsync(ms = 20) {
  await new Promise((r) => setTimeout(r, ms))
  await nextTick()
  await new Promise((r) => setTimeout(r, ms))
  await nextTick()
}

function makeAxiosResponse(config, status, data = {}, headers = {}) {
  return {
    status,
    statusText: String(status),
    headers: new AxiosHeaders(headers),
    config,
    data,
  }
}

test('P6-02: pages registry registers /logs/tasks under logs shell without adding a new sidebar entry', async () => {
  assert.deepEqual(
    pagesMod.PRIMARY_NAV_PAGES.map((p) => p.canonicalPath),
    ['/', '/monitor', '/accounts', '/keys', '/logs', '/gallery', '/proxy', '/settings'],
    'must NOT add a new top-level sidebar entry for image tasks',
  )
  assert.deepEqual(
    pagesMod.UTILITY_NAV_PAGES.map((p) => p.canonicalPath),
    ['/debug', '/docs'],
  )

  const tasksPage = pagesMod.getPageByName('logs-tasks')
  assert.ok(tasksPage, 'logs-tasks must be registered in pages registry')
  assert.equal(tasksPage.canonicalPath, '/logs/tasks')
  assert.equal(tasksPage.routePath, 'logs/tasks')
  assert.equal(tasksPage.parentNav, 'logs')
  assert.equal(tasksPage.shellKey, 'logs')
  assert.equal(tasksPage.title, '日志管理')
  assert.equal(tasksPage.pageTitle, '日志管理 · 图片任务')
  assert.equal(tasksPage.queryPolicy, 'imageTasks')
  assert.equal(tasksPage.allowAsRedirect, true)
  assert.equal(tasksPage.requiresAuth, true)
  assert.equal(pagesMod.PAGE_BY_PATH.get('/logs/tasks')?.name, 'logs-tasks')

  const router = createRouter({
    history: createMemoryHistory(),
    routes: routerMod.buildAppRoutes(),
  })
  await router.push('/logs/tasks')
  assert.equal(router.currentRoute.value.name, 'logs-tasks')
  assert.equal(router.currentRoute.value.meta.parentNav, 'logs')
  assert.equal(router.currentRoute.value.meta.shellKey, 'logs')
  assert.equal(router.currentRoute.value.meta.queryPolicy, 'imageTasks')
  assert.equal(router.currentRoute.value.meta.pageTitle, '日志管理 · 图片任务')
})

test('P6-02 / P6-05: imageTasks query codec allows only safe filters and strips task_id / resolution_token / trace_id / rel', () => {
  assert.deepEqual(queryMod.IMAGE_TASK_STATUS_VALUES, [
    'submitting',
    'pending_verification',
    'result_saved',
    'succeeded',
    'failed',
  ])
  assert.deepEqual(queryMod.LIST_PAGE_SIZE_OPTIONS.imageTasks, [20, 50, 100])
  assert.equal(queryMod.LIST_DEFAULT_PAGE_SIZE.imageTasks, 20)

  const clean = queryMod.parseListQuery('imageTasks', {
    channel: 'vivify',
    status: 'pending_verification',
    start_date: '2026-12-01',
    end_date: '2026-12-28',
    page: '2',
    page_size: '50',
  })
  assert.deepEqual(clean.state, {
    channel: 'vivify',
    status: 'pending_verification',
    startDate: '2026-12-01',
    endDate: '2026-12-28',
    page: 2,
    pageSize: 50,
  })
  assert.equal(clean.hasExplicitPageSize, true)
  assert.equal(clean.hadNormalizedOrDropped, false)
  assert.deepEqual(
    queryMod.serializeListQuery('imageTasks', clean.state, { pageSizeMode: 'always' }),
    {
      channel: 'vivify',
      status: 'pending_verification',
      start_date: '2026-12-01',
      end_date: '2026-12-28',
      page: '2',
      page_size: '50',
    },
  )

  // 严禁 task_id / resolution_token / trace_id / rel / 非法 page_size=999 进入规范 URL
  const dirty = queryMod.parseListQuery('imageTasks', {
    channel: 'igly',
    status: 'result_saved',
    task_id: 'imgtask_secret_123',
    resolution_token: 'hmac.SECRET_TOKEN',
    trace_id: 'trace-999',
    rel: '2026/a.png',
    page_size: '999',
    page: '0',
    start_date: '2026-12-28',
    end_date: '2026-12-01',
  })
  assert.deepEqual(dirty.state, {
    channel: 'igly',
    status: 'result_saved',
    startDate: '',
    endDate: '',
    page: 1,
    pageSize: 20,
  })
  assert.equal(dirty.hadNormalizedOrDropped, true)
  const serialized = queryMod.serializeListQuery('imageTasks', dirty.state, { pageSizeMode: 'always' })
  assert.deepEqual(serialized, { channel: 'igly', status: 'result_saved', page_size: '20' })
  assert.equal('task_id' in serialized, false)
  assert.equal('resolution_token' in serialized, false)
  assert.equal('trace_id' in serialized, false)
  assert.equal('rel' in serialized, false)

  // 非法任务状态（如 success/error）必须复位为 all
  const badStatus = queryMod.parseListQuery('imageTasks', { status: 'success' })
  assert.equal(badStatus.state.status, 'all')
  assert.equal(badStatus.hadNormalizedOrDropped, true)
})

test('P6-02 / P6-05: buildImageTasksTarget, safeTarget, cold-start prefix /jovemage/logs/tasks, and auth guard fail-closed', async () => {
  const built = targetMod.buildImageTasksTarget({
    channel: 'chatgpt',
    status: 'pending_verification',
    startDate: '2026-12-01',
    endDate: '2026-12-28',
    page: 2,
    pageSize: 50,
  })
  assert.equal(built.name, 'logs-tasks')
  assert.equal(
    built.fullPath,
    '/logs/tasks?channel=chatgpt&status=pending_verification&start_date=2026-12-01&end_date=2026-12-28&page=2&page_size=50',
  )

  // safeTarget 与登录回跳严格清洗 task_id / resolution_token / trace_id / rel
  const redirected = targetMod.resolveSafeLoginRedirect(
    '/logs/tasks?channel=vivify&status=failed&task_id=imgtask_LEAK&resolution_token=TOK_LEAK&trace_id=TR_LEAK&rel=a.png',
  )
  assert.equal(redirected.valid, true)
  assert.equal(redirected.name, 'logs-tasks')
  assert.equal(redirected.fullPath, '/logs/tasks?channel=vivify&status=failed')
  assert.equal(redirected.fullPath.includes('LEAK'), false)

  // 前缀部署 /jovemage/logs/tasks 冷启动与旧书签迁移
  const prefixedDirect = targetMod.computeInitialSanitizedLocation({
    pathname: '/jovemage/logs/tasks',
    search: '?status=pending_verification&task_id=imgtask_LEAK&resolution_token=TOK&page_size=999',
    hash: '#evil=1',
    historyState: null,
    historyLength: 1,
    mountBase: '/jovemage/',
  })
  assert.equal(prefixedDirect.needsReplace, true)
  assert.equal(prefixedDirect.target.name, 'logs-tasks')
  assert.equal(prefixedDirect.targetUrl, '/jovemage/logs/tasks?status=pending_verification')
  assert.equal(prefixedDirect.sanitizedState.current, '/logs/tasks?status=pending_verification')
  assert.equal(JSON.stringify(prefixedDirect).includes('imgtask_LEAK'), false)
  assert.equal(JSON.stringify(prefixedDirect).includes('TOK'), false)

  const prefixedLegacyHash = targetMod.computeInitialSanitizedLocation({
    pathname: '/jovemage/',
    search: '?outer_secret=OUTER',
    hash: '#/logs/tasks?channel=igly&status=succeeded&task_id=INNER_LEAK',
    historyState: null,
    historyLength: 1,
    mountBase: '/jovemage/',
  })
  assert.equal(prefixedLegacyHash.migratedFromLegacyHash, true)
  assert.equal(prefixedLegacyHash.targetUrl, '/jovemage/logs/tasks?channel=igly&status=succeeded')
  assert.equal(JSON.stringify(prefixedLegacyHash).includes('OUTER'), false)
  assert.equal(JSON.stringify(prefixedLegacyHash).includes('INNER_LEAK'), false)

  // 路由守卫：未登录回跳剥离 task_id；已登录大写路径 + 脏 query/hash fail-closed 归正
  const prevAdapter = clientMod.apiClient.defaults.adapter
  try {
    setActivePinia(createPinia())
    let authenticated = false
    clientMod.apiClient.defaults.adapter = async (config) => {
      if (config.url === '/auth/setup') {
        return makeAxiosResponse(config, 200, { needs_setup: false, interrupted: false })
      }
      if (config.url === '/auth/status') {
        return makeAxiosResponse(
          config,
          200,
          authenticated
            ? { authenticated: true, csrf_token: 'CSRF_P6', version: '0.9.1' }
            : { authenticated: false },
        )
      }
      return makeAxiosResponse(config, 200, {})
    }
    const authStore = authStoreMod.useAuthStore()
    const router = createRouter({ history: createMemoryHistory(), routes: routerMod.buildAppRoutes() })
    router.beforeEach(routerMod.createAuthBeforeEachGuard(() => authStore))

    await router.push('/logs/tasks?status=pending_verification&task_id=imgtask_SECRET&resolution_token=TOK')
    assert.equal(router.currentRoute.value.name, 'login')
    assert.equal(router.currentRoute.value.query.redirect, '/logs/tasks?status=pending_verification')
    assert.equal(router.currentRoute.value.fullPath.includes('SECRET'), false)
    assert.equal(router.currentRoute.value.fullPath.includes('TOK'), false)

    authenticated = true
    authStore.clearIdentity()
    await router.push('/LOGS/TASKS?channel=chatgpt&task_id=SECRET&resolution_token=TOK#evil=1')
    assert.equal(router.currentRoute.value.name, 'logs-tasks')
    assert.equal(router.currentRoute.value.path, '/logs/tasks')
    assert.deepEqual(router.currentRoute.value.query, { channel: 'chatgpt' })
    assert.equal(router.currentRoute.value.hash, '')
  } finally {
    clientMod.apiClient.defaults.adapter = prevAdapter
    clientMod.clearCsrfToken()
  }
})

test('P6-02 / P6-04 / P6-05: opsHandoff is memory-only, one-time, TTL-bounded, epoch-bound, and cleared on logout or non-target nav', async () => {
  handoffMod.clearOpsHandoff()

  // 1. 拒绝非法任务号（含 . / .. / 内含 .. 与路径分隔符，对齐后端 admin_image_tasks.go）
  for (const badId of ['', '   ', '.', '..', 'a..b', '..imgtask', 'imgtask..', '../secret', 'img/1', 'img\\1', 'img%2f1', 'img 1', 'a'.repeat(129)]) {
    assert.equal(
      handoffMod.isValidOpsTaskId(badId),
      false,
      `isValidOpsTaskId must reject: ${JSON.stringify(badId)}`,
    )
    assert.equal(
      handoffMod.normalizeOpsTaskId(badId),
      '',
      `normalizeOpsTaskId must reject: ${JSON.stringify(badId)}`,
    )
    assert.equal(
      handoffMod.setOpsHandoff({ kind: 'gallery_task', taskId: badId }),
      false,
      `must reject invalid taskId: ${JSON.stringify(badId)}`,
    )
    assert.equal(handoffMod.peekOpsHandoffTargetRoute(), null)
  }
  assert.equal(handoffMod.isValidOpsTaskId('imgtask_v1.2:ok-1'), true)
  assert.equal(handoffMod.normalizeOpsTaskId('  imgtask_v1.2:ok-1  '), 'imgtask_v1.2:ok-1')

  // 2. gallery_task 一次性消费即焚
  const epoch = clientMod.getSessionEpoch()
  const baseNow = 1_700_000_000_000
  assert.equal(
    handoffMod.setOpsHandoff(
      { kind: 'gallery_task', taskId: 'imgtask_abc-01', imageIndex: 2 },
      { sessionEpoch: epoch, ttlMs: 15_000, nowMs: baseNow },
    ),
    true,
  )
  assert.equal(handoffMod.peekOpsHandoffTargetRoute(), 'gallery')
  // 类型不匹配不消费
  assert.equal(handoffMod.consumeOpsHandoff('pending_task', epoch, { nowMs: baseNow + 100 }), null)
  // 匹配类型消费一次即焚
  assert.deepEqual(
    handoffMod.consumeOpsHandoff('gallery_task', epoch, { nowMs: baseNow + 500 }),
    { kind: 'gallery_task', taskId: 'imgtask_abc-01', imageIndex: 2 },
  )
  assert.equal(handoffMod.consumeOpsHandoff('gallery_task', epoch, { nowMs: baseNow + 600 }), null)
  assert.equal(handoffMod.peekOpsHandoffTargetRoute(), null)

  // 3. TTL 过期作废并自动清空
  assert.equal(
    handoffMod.setOpsHandoff(
      { kind: 'pending_task', taskId: 'imgtask_ttl-01' },
      { sessionEpoch: epoch, ttlMs: 1000, nowMs: baseNow },
    ),
    true,
  )
  assert.equal(
    handoffMod.consumeOpsHandoff('pending_task', epoch, { nowMs: baseNow + 1001 }),
    null,
  )
  assert.equal(handoffMod.peekOpsHandoffTargetRoute(), null)

  // 4. sessionEpoch 变更立即作废
  assert.equal(
    handoffMod.setOpsHandoff(
      { kind: 'pending_task', taskId: 'imgtask_epoch-01' },
      { sessionEpoch: epoch, nowMs: baseNow },
    ),
    true,
  )
  const nextEpoch = clientMod.bumpSessionEpoch()
  assert.equal(handoffMod.consumeOpsHandoff('pending_task', nextEpoch, { nowMs: baseNow + 50 }), null)
  assert.equal(handoffMod.peekOpsHandoffTargetRoute(), null)

  // 5. 强制登出/401 清理钩子立即焚毁
  assert.equal(
    handoffMod.setOpsHandoff(
      { kind: 'gallery_task', taskId: 'imgtask_logout-01', imageIndex: 0 },
      { sessionEpoch: nextEpoch, nowMs: baseNow },
    ),
    true,
  )
  assert.equal(handoffMod.peekOpsHandoffTargetRoute(), 'gallery')
  unsavedMod.triggerForcedSessionCleanup()
  assert.equal(handoffMod.peekOpsHandoffTargetRoute(), null)
  assert.equal(handoffMod.consumeOpsHandoff('gallery_task', nextEpoch, { nowMs: baseNow + 50 }), null)

  // 6. 路由清理钩子：目标页保留，非目标页与取消导航立即清除
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/logs/tasks', name: 'logs-tasks', component: { render: () => null } },
      { path: '/gallery', name: 'gallery', component: { render: () => null } },
      { path: '/debug', name: 'debug', component: { render: () => null } },
      { path: '/accounts', name: 'accounts', component: { render: () => null } },
    ],
  })
  const stopHooks = routerMod.attachOpsHandoffCleanupHooks(router)
  await router.push('/logs/tasks')

  // 导航至目标页 gallery -> 保留待消费
  handoffMod.setOpsHandoff({ kind: 'gallery_task', taskId: 'imgtask_nav_ok', imageIndex: 1 })
  await router.push({ name: 'gallery' })
  assert.equal(handoffMod.peekOpsHandoffTargetRoute(), 'gallery')
  assert.deepEqual(handoffMod.consumeOpsHandoff('gallery_task'), {
    kind: 'gallery_task',
    taskId: 'imgtask_nav_ok',
    imageIndex: 1,
  })

  // 导航至非目标页 accounts -> 立刻清理
  handoffMod.setOpsHandoff({ kind: 'pending_task', taskId: 'imgtask_wrong_dest' })
  await router.push({ name: 'accounts' })
  assert.equal(handoffMod.peekOpsHandoffTargetRoute(), null)

  // 导航被守卫取消 -> 立刻清理
  const removeBlock = router.beforeEach((to) => (to.name === 'debug' ? false : true))
  handoffMod.setOpsHandoff({ kind: 'pending_task', taskId: 'imgtask_canceled' })
  await router.push({ name: 'debug' })
  removeBlock()
  assert.equal(handoffMod.peekOpsHandoffTargetRoute(), null)
  stopHooks()

  // 7. 静态核验：opsHandoff.ts 可执行代码严禁触碰 URL、history.state 或浏览器持久化存储
  const handoffSrc = fs.readFileSync(path.join(srcRoot, 'lib/opsHandoff.ts'), 'utf8')
  const handoffCodeOnly = handoffSrc
    .replace(/\/\*[\s\S]*?\*\//g, '')
    .replace(/\/\/.*$/gm, '')
  for (const forbidden of ['localStorage', 'sessionStorage', 'history.state', 'pushState', 'replaceState', 'window.location', 'document.cookie']) {
    assert.equal(handoffCodeOnly.includes(forbidden), false, `opsHandoff.ts code must never access ${forbidden}`)
  }
})

test('P6-02: useListRouteState imageTasks adapter syncs /logs/tasks filters, pagination, and back/forward cleanly', async () => {
  const Dummy = { render: () => null }
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/logs', name: 'logs', component: Dummy },
      { path: '/logs/tasks', name: 'logs-tasks', component: Dummy },
    ],
  })
  await router.push('/logs/tasks?channel=vivify&status=pending_verification&page=2')
  await router.isReady()

  const adaptedRoute = reactive({
    name: computed(() => (router.currentRoute.value.name === 'logs-tasks' ? 'imageTasks' : router.currentRoute.value.name)),
    path: computed(() => router.currentRoute.value.path),
    fullPath: computed(() => router.currentRoute.value.fullPath),
    query: computed(() => router.currentRoute.value.query),
    params: computed(() => router.currentRoute.value.params),
    hash: computed(() => router.currentRoute.value.hash),
    meta: computed(() => router.currentRoute.value.meta),
    matched: computed(() => router.currentRoute.value.matched),
  })
  const adaptedRouter = new Proxy(router, {
    get(target, prop) {
      if (prop === 'push') {
        return (to) => {
          if (to && typeof to === 'object' && 'name' in to && to.name === 'imageTasks') {
            return target.push({ ...to, name: 'logs-tasks' })
          }
          return target.push(to)
        }
      }
      if (prop === 'replace') {
        return (to) => {
          if (to && typeof to === 'object' && 'name' in to && to.name === 'imageTasks') {
            return target.replace({ ...to, name: 'logs-tasks' })
          }
          return target.replace(to)
        }
      }
      const val = Reflect.get(target, prop)
      return typeof val === 'function' ? val.bind(target) : val
    },
  })

  const events = []
  const scope = effectScope()
  const ctrl = scope.run(() => listRouteMod.useListRouteState({
    policy: 'imageTasks',
    route: adaptedRoute,
    router: adaptedRouter,
    onChange: (state, meta) => {
      events.push({ state: { ...state }, source: meta.source })
    },
  }))

  const flush = async () => {
    await new Promise((r) => setTimeout(r, 15))
    await nextTick()
  }

  await flush()
  assert.equal(router.currentRoute.value.name, 'logs-tasks')
  assert.equal(
    router.currentRoute.value.fullPath,
    '/logs/tasks?channel=vivify&status=pending_verification&page=2&page_size=20',
  )
  assert.equal(events.length, 1)
  assert.equal(events[0].source, 'init')

  await ctrl.setPageSize(50)
  await flush()
  assert.equal(
    router.currentRoute.value.fullPath,
    '/logs/tasks?channel=vivify&status=pending_verification&page_size=50',
  )
  assert.equal(events.length, 2)
  assert.equal(events[1].source, 'push')
  assert.equal(events[1].state.page, 1)
  assert.equal(events[1].state.pageSize, 50)

  router.back()
  await flush()
  assert.equal(
    router.currentRoute.value.fullPath,
    '/logs/tasks?channel=vivify&status=pending_verification&page=2&page_size=20',
  )
  assert.equal(events.length, 3)
  assert.equal(events[2].source, 'pop')
  assert.equal(events[2].state.page, 2)
  assert.equal(events[2].state.pageSize, 20)

  scope.stop()
})

test('P6-02 / P6-05: imageTasksApi forwards validated query params, AbortSignal, and enforces same-origin private media paths', async () => {
  const prevAdapter = clientMod.apiClient.defaults.adapter
  const calls = []
  try {
    clientMod.apiClient.defaults.adapter = async (config) => {
      calls.push({ url: config.url, method: config.method, params: config.params, signal: config.signal })
      if (config.url === '/api/image-tasks') {
        return makeAxiosResponse(config, 200, {
          items: [
            {
              task_id: 'imgtask_001',
              created_at: 1735344000,
              updated_at: 1735344010,
              operation: 'generate',
              channel_id: 'vivify',
              line_id: 'vivify',
              model: 'vivify-flux-2',
              caller_kind: 'api_key',
              caller_label: '生产密钥',
              status: 'succeeded',
              requested_count: 2,
              succeeded_count: 2,
              elapsed_ms: 4200,
              generation_state: 'succeeded',
              settlement_state: 'settled',
              storage_summary: { total: 2, local_available: 2, pending_sync: 1 },
              recovery_state: 'recovered_upstream',
            },
          ],
          total: 1,
          page: 1,
          page_size: 20,
          as_of: '2026-12-28T08:00:00Z',
        })
      }
      if (config.url === '/api/image-tasks/imgtask_001') {
        return makeAxiosResponse(config, 200, {
          item: {
            task_id: 'imgtask_001',
            created_at: 1735344000,
            updated_at: 1735344010,
            operation: 'generate',
            channel_id: 'vivify',
            model: 'vivify-flux-2',
            caller_kind: 'api_key',
            caller_label: '生产密钥',
            status: 'succeeded',
            requested_count: 3,
            succeeded_count: 3,
            elapsed_ms: 4200,
            generation_state: 'succeeded',
            settlement_state: 'settled',
            storage_summary: { total: 3, local_available: 1, unavailable: 2 },
            recovery_state: 'none',
          },
          artifacts: [
            {
              image_index: 0,
              rel: '2026/ok.png',
              url: '/images/2026/ok.png',
              thumbnail_url: '/image-thumbnails/2026/ok.webp',
              local_available: true,
              staging_available: false,
              webdav_available: false,
              local_expired: false,
              remote_expired: false,
              readable: true,
              status_code: 'ok',
            },
            {
              image_index: 1,
              rel: '2026/evil.png',
              url: 'https://evil.example/images/2026/evil.png',
              thumbnail_url: 'https://evil.example/image-thumbnails/2026/evil.webp',
              local_available: true,
              staging_available: false,
              webdav_available: false,
              local_expired: false,
              remote_expired: false,
              readable: true,
              status_code: 'ok',
            },
            {
              image_index: 2,
              rel: '2026/expired.png',
              url: '/images/2026/expired.png',
              thumbnail_url: '/image-thumbnails/2026/expired.webp',
              local_available: false,
              staging_available: false,
              webdav_available: false,
              local_expired: true,
              remote_expired: true,
              readable: false,
              status_code: 'expired',
            },
          ],
          settlement: {
            state: 'settled',
            task_usage_recorded: true,
            dedup_usage_settled: true,
            usage_entry_present: false,
            usage_entry_aggregated_or_pruned: true,
            settled_count: 3,
          },
          recovery: {
            state: 'none',
            can_auto_recover: false,
            external_attempts: 0,
            max_external_attempts: 12,
            local_attempts: 0,
            next_attempt_at: 0,
            deadline_at: 0,
          },
          related_logs: { items: [], truncated: false },
          as_of: '2026-12-28T08:00:00Z',
        })
      }
      return makeAxiosResponse(config, 404, {})
    }

    const controller = new AbortController()
    const listRes = await imageTasksMod.listImageTasks(
      {
        channel: 'vivify',
        status: 'pending_verification',
        start_date: '2026-12-01',
        end_date: '2026-12-28',
        task_id: 'imgtask_001',
        page: 2,
        page_size: 50,
      },
      { signal: controller.signal },
    )
    assert.equal(calls.length, 1)
    assert.equal(calls[0].url, '/api/image-tasks')
    assert.deepEqual(calls[0].params, {
      channel: 'vivify',
      status: 'pending_verification',
      start_date: '2026-12-01',
      end_date: '2026-12-28',
      task_id: 'imgtask_001',
      page: 2,
      page_size: 50,
    })
    assert.equal(calls[0].signal, controller.signal)
    assert.equal(listRes.items[0].storage_summary.pending_sync, 1)

    // 前缀部署下：合法同源路径拼接 /jovemage/；外链 fail-closed 拒绝；unreadable 产物清空 URL
    const detailRes = await imageTasksMod.getImageTaskDetail('imgtask_001', {
      signal: controller.signal,
      runtimeOptions: { mountBase: '/jovemage/', envApiUrl: '', trustedOrigin: 'https://console.example' },
    })
    assert.equal(detailRes.artifacts[0].readable, true)
    assert.equal(detailRes.artifacts[0].url, '/jovemage/images/2026/ok.png')
    assert.equal(detailRes.artifacts[0].thumbnail_url, '/jovemage/image-thumbnails/2026/ok.webp')

    assert.equal(detailRes.artifacts[1].readable, false, 'external origin URL must fail-closed to unreadable')
    assert.equal(detailRes.artifacts[1].url, '')
    assert.equal(detailRes.artifacts[1].thumbnail_url, '')

    assert.equal(detailRes.artifacts[2].readable, false)
    assert.equal(detailRes.artifacts[2].url, '')
    assert.equal(detailRes.artifacts[2].thumbnail_url, '')

    await assert.rejects(() => imageTasksMod.getImageTaskDetail('../bad/id'))
  } finally {
    clientMod.apiClient.defaults.adapter = prevAdapter
  }
})

test('P6-04: diagnosticsApi supports pending pagination/task_id, enforces resolution_token & two-action boundary, and blocks confirm_succeeded/images', async () => {
  const prevAdapter = clientMod.apiClient.defaults.adapter
  const calls = []
  try {
    clientMod.apiClient.defaults.adapter = async (config) => {
      calls.push({
        url: config.url,
        method: String(config.method || '').toUpperCase(),
        params: config.params,
        data: typeof config.data === 'string' ? JSON.parse(config.data) : config.data,
      })
      if (config.url === '/api/diagnostics/pending-verifications') {
        return makeAxiosResponse(config, 200, {
          items: [
            {
              task_id: 'imgtask_orphan_1',
              source: 'dedup_fact',
              caller_kind: 'api_key',
              caller_label: 'AppKey-A',
              operation: 'generate',
              channel_id: 'igly',
              model: 'igly-pro',
              requested_count: 1,
              outbound_count: 1,
              succeeded_count: 0,
              status: 'pending_verification',
              usage_recorded: false,
              created_at: 1735344000,
              updated_at: 1735344010,
              recovery_state: 'manual_required',
              recovery_reason_code: 'no_checkpoint',
              resolution_token: 'payload.hmacsig',
            },
          ],
          total: 1,
          page: 1,
          page_size: 20,
          as_of: '2026-12-28T08:00:00Z',
        })
      }
      return makeAxiosResponse(config, 200, { item: { task_id: 'imgtask_orphan_1', status: 'failed' } })
    }

    const listRes = await diagnosticsMod.diagnosticsApi.listPendingVerifications({
      task_id: 'imgtask_orphan_1',
      channel: 'igly',
      page: 1,
      page_size: 20,
    })
    assert.equal(calls.length, 1)
    assert.equal(calls[0].url, '/api/diagnostics/pending-verifications')
    assert.deepEqual(calls[0].params, {
      task_id: 'imgtask_orphan_1',
      channel: 'igly',
      page: 1,
      page_size: 20,
    })
    assert.equal(listRes.total, 1)
    assert.equal(listRes.items[0].source, 'dedup_fact')
    assert.equal(listRes.items[0].resolution_token, 'payload.hmacsig')

    // 缺少 resolution_token 必须在客户端直接拒绝，不发起出站 POST
    await assert.rejects(() =>
      diagnosticsMod.diagnosticsApi.resolvePendingVerification('imgtask_orphan_1', {
        action: 'confirm_failed',
        resolution_token: '',
      }),
    )
    // 禁止空动作或 confirm_succeeded
    await assert.rejects(() =>
      diagnosticsMod.diagnosticsApi.resolvePendingVerification('imgtask_orphan_1', {
        action: '',
        resolution_token: 'payload.hmacsig',
      }),
    )
    await assert.rejects(() =>
      diagnosticsMod.diagnosticsApi.resolvePendingVerification('imgtask_orphan_1', {
        action: 'confirm_succeeded',
        resolution_token: 'payload.hmacsig',
      }),
    )
    assert.equal(calls.length, 1, 'invalid resolve payloads must not send any POST request')

    // 合法 confirm_failed 与 allow_retry 携带 resolution_token，且绝不透传 images/upstream_id
    await diagnosticsMod.diagnosticsApi.resolvePendingVerification('imgtask_orphan_1', {
      action: 'confirm_failed',
      resolution_token: 'payload.hmacsig',
      reason: '经核实上游未扣费',
      images: ['data:image/png;base64,AAAA'],
      upstream_id: 'evil',
    })
    assert.equal(calls.length, 2)
    assert.equal(calls[1].method, 'POST')
    assert.equal(calls[1].url, '/api/diagnostics/pending-verifications/imgtask_orphan_1/resolve')
    assert.deepEqual(calls[1].data, {
      action: 'confirm_failed',
      resolution_token: 'payload.hmacsig',
      reason: '经核实上游未扣费',
    })

    await diagnosticsMod.diagnosticsApi.resolvePendingVerification('imgtask_orphan_1', {
      action: 'allow_retry',
      resolution_token: 'payload.hmacsig',
    })
    assert.equal(calls.length, 3)
    assert.deepEqual(calls[2].data, {
      action: 'allow_retry',
      resolution_token: 'payload.hmacsig',
    })
  } finally {
    clientMod.apiClient.defaults.adapter = prevAdapter
  }
})

test('P6-02 / P6-04 / T9: Vue SFC templates compile cleanly and uphold UI security/isolation invariants', () => {
  const sfcPaths = [
    'views/Logs.vue',
    'views/logs/ImageTasksPanel.vue',
    'components/logs/ImageTaskDetailModal.vue',
    'views/Gallery.vue',
    'views/DebugCenter.vue',
  ]
  for (const relPath of sfcPaths) {
    const absPath = path.join(srcRoot, relPath)
    const source = fs.readFileSync(absPath, 'utf8')
    const { descriptor, errors } = parseSfc(source, { filename: absPath })
    assert.equal(errors.length, 0, `${relPath} SFC parse errors: ${errors.map((e) => e.message).join('; ')}`)
    assert.ok(descriptor.template, `${relPath} must have a template`)
    const compiled = compileTemplate({
      source: descriptor.template.content,
      filename: absPath,
      id: relPath,
    })
    assert.equal(compiled.errors.length, 0, `${relPath} template compile errors: ${compiled.errors.join('; ')}`)
  }

  // 1. DebugCenter 绝无 confirm_succeeded 或人工补图上传入口，且处理 409 冲突刷新不自动重放
  const debugSrc = fs.readFileSync(path.join(srcRoot, 'views/DebugCenter.vue'), 'utf8')
  assert.equal(debugSrc.includes('confirm_succeeded'), false, 'DebugCenter.vue must never expose confirm_succeeded')
  assert.equal(debugSrc.includes('仅保留核验依据'), true, 'DebugCenter.vue must label orphan dedup_fact clearly')
  assert.equal(debugSrc.includes('resolution_token'), true, 'DebugCenter.vue must pass resolution_token')
  assert.equal(debugSrc.includes('consumeOpsHandoff'), true, 'DebugCenter.vue must consume one-time pending_task handoff')
  assert.equal(debugSrc.includes('stale_resolution_token'), true, 'DebugCenter.vue must handle 409 conflict explicitly')

  // 2. ImageTasksPanel 绝不在列表中加载 <img> 图片字节，且任务号仅留内存不写 URL
  const panelSrc = fs.readFileSync(path.join(srcRoot, 'views/logs/ImageTasksPanel.vue'), 'utf8')
  assert.equal(/<img\b/i.test(panelSrc), false, 'ImageTasksPanel.vue must NOT render <img> in task list rows')
  assert.equal(panelSrc.includes("policy: 'imageTasks'"), true)

  // 3. ImageTaskDetailModal 绝不在打开弹窗时自动加载 <img>（仅点击预览走 GalleryLightbox），且绝无 confirm_succeeded / 补图上传
  const modalSrc = fs.readFileSync(path.join(srcRoot, 'components/logs/ImageTaskDetailModal.vue'), 'utf8')
  assert.equal(/<img\b/i.test(modalSrc), false, 'ImageTaskDetailModal.vue must only load private images on explicit preview click via GalleryLightbox')
  assert.equal(modalSrc.includes('confirm_succeeded'), false, 'ImageTaskDetailModal.vue must never expose confirm_succeeded')
  assert.equal(modalSrc.includes('setOpsHandoff'), true)

  // 4. Logs.vue 在图片任务标签隐藏调用日志导出与批量删除，且仅依据结构化 detail.task_id 展示查看关联图片任务
  const logsSrc = fs.readFileSync(path.join(srcRoot, 'views/Logs.vue'), 'utf8')
  assert.equal(logsSrc.includes("activeLogView !== 'tasks'"), true, 'Logs.vue must isolate export button from image tasks tab')
  assert.equal(logsSrc.includes("activeLogView === 'system'"), true, 'Logs.vue must isolate delete button to system logs tab')
  assert.equal(logsSrc.includes('extractVerifiedLogTaskId'), true, 'Logs.vue must extract structured detail.task_id strictly')
  assert.equal(logsSrc.includes('查看关联图片任务'), true)

  // 5. Gallery.vue 消费一次性 gallery_task 交接并按 taskId 拉取详情，不将 taskId 写回路由
  const gallerySrc = fs.readFileSync(path.join(srcRoot, 'views/Gallery.vue'), 'utf8')
  assert.equal(gallerySrc.includes("consumeOpsHandoff('gallery_task'"), true)
  assert.equal(gallerySrc.includes('imageTasksApi.getImageTaskDetail'), true)
  assert.equal(gallerySrc.includes('任务结果定位视图'), true)
})

test('T2-W4: Logs.vue enforces call-log type, ownership consistency, and canonical channel before linking to image task', async () => {
  const prevAdapter = clientMod.apiClient.defaults.adapter
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/logs', name: 'logs', component: { render: () => null } },
      { path: '/logs/tasks', name: 'logs-tasks', component: { render: () => null } },
    ],
  })
  await router.push('/logs')
  await router.isReady()

  clientMod.apiClient.defaults.adapter = async (config) => {
    if (config.url === '/api/logs') {
      return makeAxiosResponse(config, 200, {
        items: [],
        total: 0,
        limit: 20,
        offset: 0,
        has_more: false,
        facets: { statuses: {}, endpoints: {}, models: {}, accounts: {} },
        stats: { total: 0, success: 0, failed: 0, limited: 0, image: 0 },
      })
    }
    return makeAxiosResponse(config, 200, { items: [], total: 0 })
  }

  const mounted = mountHeadlessSfc(LogsSfc, { router })
  try {
    await flushAsync()
    const state = mounted.setupState
    const makeRow = (raw, overrides = {}) => ({
      ...logsApiMod.normalizeSystemLogRow(raw, 0),
      ...overrides,
    })

    // 1. 合法 api_key 调用日志（携带 api_key_id 与规范渠道）-> 允许跳转并提取 expectedEvidence
    const validApiKeyRow = makeRow({
      id: 'call-1',
      type: 'call',
      detail: {
        task_id: 'imgtask_valid_01',
        caller_kind: 'api_key',
        api_key_id: 'key-prod-1',
        channel: 'vivify',
      },
    })
    assert.deepEqual(state.extractVerifiedLogTaskLink(validApiKeyRow), {
      taskId: 'imgtask_valid_01',
      expectedEvidence: { channelId: 'vivify', callerKind: 'api_key' },
    })
    assert.equal(state.extractVerifiedLogTaskId(validApiKeyRow), 'imgtask_valid_01')

    // 2. 合法 api_key 调用日志（仅携带 key_id）与合法 admin_diagnostic 调用日志（无 key_id）
    const validKeyIdOnly = makeRow({
      id: 'call-2',
      type: 'call',
      detail: {
        task_id: 'imgtask_valid_02',
        caller_kind: 'api_key',
        key_id: 'key-prod-2',
        channel_id: 'chatgpt',
      },
    })
    assert.deepEqual(state.extractVerifiedLogTaskLink(validKeyIdOnly), {
      taskId: 'imgtask_valid_02',
      expectedEvidence: { channelId: 'chatgpt', callerKind: 'api_key' },
    })

    const validAdminDiag = makeRow({
      id: 'call-3',
      type: 'call',
      detail: {
        task_id: 'imgtask_diag_01',
        caller_kind: 'admin_diagnostic',
        channel: 'igly',
      },
    })
    assert.deepEqual(state.extractVerifiedLogTaskLink(validAdminDiag), {
      taskId: 'imgtask_diag_01',
      expectedEvidence: { channelId: 'igly', callerKind: 'admin_diagnostic' },
    })

    // 3. 未显式标记 type 且未携带 channel 的旧调用日志仍允许链接，但 expectedEvidence 仅包含已有证据
    const validUnsetTypeNoChannel = makeRow({
      id: 'call-4',
      detail: {
        task_id: 'imgtask_legacy_01',
        caller_kind: 'api_key',
        api_key_id: 'key-legacy',
      },
    })
    assert.deepEqual(state.extractVerifiedLogTaskLink(validUnsetTypeNoChannel), {
      taskId: 'imgtask_legacy_01',
      expectedEvidence: { callerKind: 'api_key' },
    })

    // 4. 拒绝运行日志与账号日志误链
    const runtimeTypeRow = makeRow({
      id: 'rt-1',
      type: 'runtime',
      detail: {
        task_id: 'imgtask_rt_01',
        caller_kind: 'api_key',
        api_key_id: 'key-1',
        channel: 'chatgpt',
      },
    })
    assert.equal(state.extractVerifiedLogTaskLink(runtimeTypeRow), null)
    assert.equal(state.extractVerifiedLogTaskId(runtimeTypeRow), '')

    const accountTypeRow = makeRow({
      id: 'acc-1',
      type: 'account',
      detail: {
        task_id: 'imgtask_acc_01',
        caller_kind: 'admin_diagnostic',
        channel: 'chatgpt',
      },
    })
    assert.equal(state.extractVerifiedLogTaskLink(accountTypeRow), null)

    // 5. 拒绝非法 task_id
    const badTaskIdRow = makeRow({
      id: 'call-bad-id',
      type: 'call',
      detail: {
        task_id: '../imgtask_escape',
        caller_kind: 'admin_diagnostic',
        channel: 'chatgpt',
      },
    })
    assert.equal(state.extractVerifiedLogTaskLink(badTaskIdRow), null)

    // 6. 拒绝归属证据不自洽：api_key 缺 api_key_id/key_id、api_key_id 与 key_id 冲突、admin_diagnostic 带 key、未知 caller_kind
    const apiKeyMissingId = makeRow({
      id: 'call-missing-key',
      type: 'call',
      detail: {
        task_id: 'imgtask_missing_key',
        caller_kind: 'api_key',
        channel: 'vivify',
      },
    })
    assert.equal(state.extractVerifiedLogTaskLink(apiKeyMissingId), null)

    const apiKeyConflictIds = makeRow({
      id: 'call-conflict-key',
      type: 'call',
      detail: {
        task_id: 'imgtask_conflict_key',
        caller_kind: 'api_key',
        api_key_id: 'key-a',
        key_id: 'key-b',
        channel: 'vivify',
      },
    })
    assert.equal(state.extractVerifiedLogTaskLink(apiKeyConflictIds), null)

    const adminDiagWithApiKey = makeRow({
      id: 'call-diag-key',
      type: 'call',
      detail: {
        task_id: 'imgtask_diag_bad_1',
        caller_kind: 'admin_diagnostic',
        api_key_id: 'key-leaked',
        channel: 'chatgpt',
      },
    })
    assert.equal(state.extractVerifiedLogTaskLink(adminDiagWithApiKey), null)

    const adminDiagWithKeyId = makeRow({
      id: 'call-diag-key-2',
      type: 'call',
      detail: {
        task_id: 'imgtask_diag_bad_2',
        caller_kind: 'admin_diagnostic',
        key_id: 'key-leaked',
        channel: 'chatgpt',
      },
    })
    assert.equal(state.extractVerifiedLogTaskLink(adminDiagWithKeyId), null)

    const unknownCallerKind = makeRow({
      id: 'call-unknown-caller',
      type: 'call',
      detail: {
        task_id: 'imgtask_unknown_caller',
        caller_kind: 'service_account',
        api_key_id: 'key-1',
        channel: 'chatgpt',
      },
    })
    assert.equal(state.extractVerifiedLogTaskLink(unknownCallerKind), null)

    // 7. 拒绝非规范三渠道或渠道字段冲突
    for (const badDetail of [
      { task_id: 'imgtask_ch_1', caller_kind: 'admin_diagnostic', channel: 'firefly' },
      { task_id: 'imgtask_ch_2', caller_kind: 'admin_diagnostic', channel_id: 'gptimage2' },
      { task_id: 'imgtask_ch_3', caller_kind: 'admin_diagnostic', channel: 'unknown' },
      { task_id: 'imgtask_ch_4', caller_kind: 'admin_diagnostic', channel: 'vivify', channel_id: 'igly' },
    ]) {
      const badRow = makeRow({ id: 'call-bad-ch', type: 'call', detail: badDetail })
      assert.equal(state.extractVerifiedLogTaskLink(badRow), null, `must reject channel evidence: ${JSON.stringify(badDetail)}`)
    }

    const badItemChannelRow = makeRow(
      { id: 'call-bad-item-ch', type: 'call', detail: { task_id: 'imgtask_ch_5', caller_kind: 'admin_diagnostic' } },
      { channel: 'elss' },
    )
    assert.equal(state.extractVerifiedLogTaskLink(badItemChannelRow), null)

    // 8. 打开日志详情并触发 openTaskDetail：校验 expectedEvidence 准确传递给 ImageTaskDetailModal
    state.openDetail(validApiKeyRow)
    assert.deepEqual(state.selectedLogTaskLink, {
      taskId: 'imgtask_valid_01',
      expectedEvidence: { channelId: 'vivify', callerKind: 'api_key' },
    })
    state.openTaskDetail(state.selectedLogTaskLink.taskId, state.selectedLogTaskLink.expectedEvidence)
    assert.equal(state.activeTaskDetailId, 'imgtask_valid_01')
    assert.deepEqual(state.activeTaskDetailEvidence, { channelId: 'vivify', callerKind: 'api_key' })
    state.closeTaskDetail()
    assert.equal(state.activeTaskDetailId, '')
    assert.equal(state.activeTaskDetailEvidence, null)
  } finally {
    mounted.unmount()
    clientMod.apiClient.defaults.adapter = prevAdapter
  }
})

test('T2-W4: ImageTaskDetailModal rejects task detail when channel_id or caller_kind conflicts with expectedEvidence', async () => {
  const prevAdapter = clientMod.apiClient.defaults.adapter
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/logs', name: 'logs', component: { render: () => null } },
      { path: '/gallery', name: 'gallery', component: { render: () => null } },
      { path: '/debug', name: 'debug', component: { render: () => null } },
    ],
  })
  await router.push('/logs')
  await router.isReady()

  let nextItem = {
    task_id: 'imgtask_cross_01',
    created_at: 1735344000,
    updated_at: 1735344010,
    operation: 'generate',
    channel_id: 'vivify',
    model: 'vivify-flux-2',
    caller_kind: 'api_key',
    caller_label: 'AppKey',
    status: 'succeeded',
    requested_count: 1,
    succeeded_count: 1,
    elapsed_ms: 1200,
    generation_state: 'succeeded',
    settlement_state: 'settled',
    storage_summary: { total: 1, local_available: 1 },
    recovery_state: 'none',
  }

  clientMod.apiClient.defaults.adapter = async (config) => {
    if (config.url === '/api/image-tasks/imgtask_cross_01') {
      return makeAxiosResponse(config, 200, {
        item: nextItem,
        artifacts: [],
        settlement: {
          state: 'settled',
          task_usage_recorded: true,
          dedup_usage_settled: true,
          usage_entry_present: true,
          usage_entry_aggregated_or_pruned: false,
          settled_count: 1,
        },
        recovery: {
          state: 'none',
          can_auto_recover: false,
          external_attempts: 0,
          max_external_attempts: 12,
          local_attempts: 0,
          next_attempt_at: 0,
          deadline_at: 0,
        },
        related_logs: { items: [], truncated: false },
        as_of: '2026-12-28T08:00:00Z',
      })
    }
    return makeAxiosResponse(config, 404, {})
  }

  const mounted = mountHeadlessSfc(ImageTaskDetailModalSfc, {
    router,
    props: {
      open: true,
      taskId: 'imgtask_cross_01',
      expectedEvidence: { channelId: 'vivify', callerKind: 'api_key' },
    },
  })

  try {
    // 1. 证据完全一致 -> 正常展示详情
    await flushAsync()
    assert.equal(mounted.setupState.loadError, '')
    assert.equal(mounted.setupState.detail?.item.task_id, 'imgtask_cross_01')

    // 2. 渠道冲突（来源日志 vivify，但任务实际返回 igly）-> 置空 detail 并给出中文冲突提示
    nextItem = { ...nextItem, channel_id: 'igly', caller_kind: 'api_key' }
    await mounted.setupState.loadDetail('imgtask_cross_01')
    assert.equal(mounted.setupState.detail, null)
    assert.equal(mounted.setupState.loadErrorStatus, 409)
    assert.match(mounted.setupState.loadError, /渠道/)
    assert.match(mounted.setupState.loadError, /已拒绝展示/)

    // 3. 调用方归属冲突（来源日志 api_key，但任务实际返回 admin_diagnostic）-> 置空 detail 并给出中文冲突提示
    nextItem = { ...nextItem, channel_id: 'vivify', caller_kind: 'admin_diagnostic' }
    await mounted.setupState.loadDetail('imgtask_cross_01')
    assert.equal(mounted.setupState.detail, null)
    assert.equal(mounted.setupState.loadErrorStatus, 409)
    assert.match(mounted.setupState.loadError, /调用方归属/)
    assert.match(mounted.setupState.loadError, /已拒绝展示/)

    // 4. 双重冲突（渠道 + 调用方归属同时不匹配）-> 置空 detail 并明确指出两者冲突
    nextItem = { ...nextItem, channel_id: 'chatgpt', caller_kind: 'admin_diagnostic' }
    await mounted.setupState.loadDetail('imgtask_cross_01')
    assert.equal(mounted.setupState.detail, null)
    assert.equal(mounted.setupState.loadErrorStatus, 409)
    assert.match(mounted.setupState.loadError, /渠道与调用方归属/)
  } finally {
    mounted.unmount()
    clientMod.apiClient.defaults.adapter = prevAdapter
  }
})

test('T2-W5: Logs.vue preserves runtime tab when switching from filtered /logs -> /logs/tasks -> runtime without bouncing back, while preserving normal browser back', async () => {
  const prevAdapter = clientMod.apiClient.defaults.adapter
  const systemCalls = []
  const runtimeCalls = []

  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/logs', name: 'logs', component: { render: () => null } },
      { path: '/logs/tasks', name: 'logs-tasks', component: { render: () => null } },
    ],
  })
  await router.push('/logs?channel=chatgpt&status=failed&page=2')
  await router.isReady()

  clientMod.apiClient.defaults.adapter = async (config) => {
    if (config.url === '/api/logs') {
      systemCalls.push({ params: { ...(config.params || {}) } })
      return makeAxiosResponse(config, 200, {
        items: [],
        total: 50,
        limit: 20,
        offset: Number(config.params?.offset || 0),
        has_more: false,
        facets: { statuses: {}, endpoints: {}, models: {}, accounts: {} },
        stats: { total: 50, success: 0, failed: 50, limited: 0, image: 0 },
      })
    }
    if (config.url === '/api/runtime-logs') {
      runtimeCalls.push({ params: { ...(config.params || {}) } })
      return makeAxiosResponse(config, 200, {
        items: [{ id: 'rt-1', time: '2026-12-28 10:00:00', level: 'info', source: 'memory', message: 'boot ok' }],
        total: 1,
        limit: 500,
        sources: { memory: true, files: [] },
      })
    }
    return makeAxiosResponse(config, 200, { items: [], total: 0 })
  }

  try {
    const mounted = mountHeadlessSfc(LogsSfc, { router })
    try {
      // 1. 初始带筛选进入 /logs?channel=chatgpt&status=failed&page=2
      await flushAsync()
      assert.equal(mounted.setupState.activeLogView, 'system')
      assert.equal(systemCalls.length, 1)
      assert.equal(systemCalls[0].params.channel, 'chatgpt')
      assert.equal(systemCalls[0].params.status, 'failed')
      assert.equal(runtimeCalls.length, 0)

      // 2. 切换到「图片任务」(/logs/tasks)
      mounted.setupState.setActiveLogView('tasks')
      await flushAsync()
      assert.equal(router.currentRoute.value.name, 'logs-tasks')
      assert.equal(mounted.setupState.activeLogView, 'tasks')

      // 3. 在 /logs/tasks 主动点击「运行日志」：必须停留在 runtime 且不触发冗余 /api/logs 请求
      const systemCallsBeforeRuntime = systemCalls.length
      mounted.setupState.setActiveLogView('runtime')
      await flushAsync()
      assert.equal(router.currentRoute.value.name, 'logs')
      assert.equal(mounted.setupState.activeLogView, 'runtime', 'must NOT bounce back to system tab when switching from /logs/tasks to runtime')
      assert.equal(systemCalls.length, systemCallsBeforeRuntime, 'must skip redundant fetchLogs during switch to runtime')
      assert.equal(runtimeCalls.length, 1, 'must load runtime logs')
      assert.equal(mounted.setupState.filters.channel, 'all')

      // 4. 随后手动点回「调用日志」：正常拉取与当前 URL 一致的全部调用日志
      mounted.setupState.setActiveLogView('system')
      await flushAsync()
      assert.equal(mounted.setupState.activeLogView, 'system')
      assert.equal(systemCalls.length, systemCallsBeforeRuntime + 1)
      assert.equal(systemCalls[systemCalls.length - 1].params.channel, undefined)

      // 5. 浏览器普通后退（/logs -> /logs/tasks -> 原带筛选 /logs?channel=chatgpt&status=failed&page=2）：正常恢复调用日志及筛选
      router.back()
      await flushAsync()
      assert.equal(router.currentRoute.value.name, 'logs-tasks')
      assert.equal(mounted.setupState.activeLogView, 'tasks')

      router.back()
      await flushAsync()
      assert.equal(router.currentRoute.value.name, 'logs')
      assert.equal(mounted.setupState.activeLogView, 'system')
      assert.equal(mounted.setupState.filters.channel, 'chatgpt')
      assert.equal(mounted.setupState.filters.status, 'failed')
      assert.equal(systemCalls[systemCalls.length - 1].params.channel, 'chatgpt')
    } finally {
      mounted.unmount()
    }

    // 6. 补充边界：无筛选默认 /logs -> /logs/tasks -> 「运行日志」（不触发 onChange）后，再直接跳转带筛选 /logs?channel=vivify 不应残留标记
    systemCalls.length = 0
    runtimeCalls.length = 0
    const router2 = createRouter({
      history: createMemoryHistory(),
      routes: [
        { path: '/logs', name: 'logs', component: { render: () => null } },
        { path: '/logs/tasks', name: 'logs-tasks', component: { render: () => null } },
      ],
    })
    await router2.push('/logs')
    await router2.isReady()

    const mounted2 = mountHeadlessSfc(LogsSfc, { router: router2 })
    try {
      await flushAsync()
      assert.equal(mounted2.setupState.activeLogView, 'system')
      assert.equal(systemCalls.length, 1)

      mounted2.setupState.setActiveLogView('tasks')
      await flushAsync()
      assert.equal(mounted2.setupState.activeLogView, 'tasks')

      mounted2.setupState.setActiveLogView('runtime')
      await flushAsync()
      assert.equal(mounted2.setupState.activeLogView, 'runtime')
      assert.equal(mounted2.setupState.pendingTargetLogView, null, 'pendingTargetLogView must be cleared even when onChange does not fire')
      assert.equal(systemCalls.length, 1, 'no redundant fetchLogs when returning to runtime on default query')
      assert.equal(runtimeCalls.length, 1)

      await router2.push('/logs?channel=vivify')
      await flushAsync()
      assert.equal(mounted2.setupState.activeLogView, 'system')
      assert.equal(mounted2.setupState.filters.channel, 'vivify')
      assert.equal(systemCalls.length, 2)
      assert.equal(systemCalls[1].params.channel, 'vivify')
    } finally {
      mounted2.unmount()
    }

    // 7. 冷启动直接进入 /logs/tasks 后点「运行日志」：首次 init onChange 也不应弹回调用日志或触发冗余 /api/logs
    systemCalls.length = 0
    runtimeCalls.length = 0
    const router3 = createRouter({
      history: createMemoryHistory(),
      routes: [
        { path: '/logs', name: 'logs', component: { render: () => null } },
        { path: '/logs/tasks', name: 'logs-tasks', component: { render: () => null } },
      ],
    })
    await router3.push('/logs/tasks')
    await router3.isReady()

    const mounted3 = mountHeadlessSfc(LogsSfc, { router: router3 })
    try {
      await flushAsync()
      assert.equal(mounted3.setupState.activeLogView, 'tasks')
      assert.equal(systemCalls.length, 0)

      mounted3.setupState.setActiveLogView('runtime')
      await flushAsync()
      assert.equal(router3.currentRoute.value.name, 'logs')
      assert.equal(mounted3.setupState.activeLogView, 'runtime')
      assert.equal(mounted3.setupState.pendingTargetLogView, null)
      assert.equal(systemCalls.length, 0, 'cold-start /logs/tasks -> runtime must skip redundant fetchLogs')
      assert.equal(runtimeCalls.length, 1)

      mounted3.setupState.setActiveLogView('system')
      await flushAsync()
      assert.equal(mounted3.setupState.activeLogView, 'system')
      assert.equal(systemCalls.length, 1)
    } finally {
      mounted3.unmount()
    }
  } finally {
    clientMod.apiClient.defaults.adapter = prevAdapter
  }
})

test('T2-N2: Gallery.vue rejects focused task response when returned item.task_id mismatches requested cleanId', async () => {
  const prevAdapter = clientMod.apiClient.defaults.adapter
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/gallery', name: 'gallery', component: { render: () => null } },
    ],
  })
  await router.push('/gallery')
  await router.isReady()

  let returnedTaskId = 'imgtask_mismatched_other'

  clientMod.apiClient.defaults.adapter = async (config) => {
    if (config.url === '/api/images') {
      return makeAxiosResponse(config, 200, {
        items: [],
        total: 0,
        total_size: 0,
        page: 1,
        page_size: 24,
        counts: { all: 0, image: 0 },
      })
    }
    if (config.url === '/api/images/tags') {
      return makeAxiosResponse(config, 200, { tags: [] })
    }
    if (config.url === '/api/images/storage') {
      return makeAxiosResponse(config, 200, { catalog_count: 0, image_count: 0, disk_free_mb: 100 })
    }
    if (config.url === '/api/images/sync/status') {
      return makeAxiosResponse(config, 200, { paused: false, pending: 0, running: 0, failed: 0, cleanup_staging: 0 })
    }
    if (config.url === '/api/image-tasks/imgtask_gal_expect') {
      return makeAxiosResponse(config, 200, {
        item: {
          task_id: returnedTaskId,
          created_at: 1735344000,
          updated_at: 1735344010,
          operation: 'generate',
          channel_id: 'vivify',
          model: 'vivify-flux-2',
          caller_kind: 'api_key',
          caller_label: 'AppKey',
          status: 'succeeded',
          requested_count: 1,
          succeeded_count: 1,
          elapsed_ms: 900,
          generation_state: 'succeeded',
          settlement_state: 'settled',
          storage_summary: { total: 1, local_available: 1 },
          recovery_state: 'none',
        },
        artifacts: [
          {
            image_index: 0,
            rel: '2026/gal.png',
            url: '/images/2026/gal.png',
            thumbnail_url: '/image-thumbnails/2026/gal.webp',
            local_available: true,
            staging_available: false,
            webdav_available: false,
            local_expired: false,
            remote_expired: false,
            readable: true,
            status_code: 'ok',
          },
        ],
        settlement: {
          state: 'settled',
          task_usage_recorded: true,
          dedup_usage_settled: true,
          usage_entry_present: true,
          usage_entry_aggregated_or_pruned: false,
          settled_count: 1,
        },
        recovery: {
          state: 'none',
          can_auto_recover: false,
          external_attempts: 0,
          max_external_attempts: 12,
          local_attempts: 0,
          next_attempt_at: 0,
          deadline_at: 0,
        },
        related_logs: { items: [], truncated: false },
        as_of: '2026-12-28T08:00:00Z',
      })
    }
    return makeAxiosResponse(config, 404, {})
  }

  handoffMod.clearOpsHandoff()
  assert.equal(
    handoffMod.setOpsHandoff({ kind: 'gallery_task', taskId: 'imgtask_gal_expect', imageIndex: 0 }),
    true,
  )

  const mounted = mountHeadlessSfc(GallerySfc, { router })
  try {
    // 1. 响应 task_id 失配 -> 拒绝展示，置空详情与灯箱并设置明确报错
    await flushAsync()
    assert.equal(mounted.setupState.focusedTaskId, 'imgtask_gal_expect')
    assert.equal(mounted.setupState.focusedTaskDetail, null)
    assert.equal(mounted.setupState.previewFile, null)
    assert.match(mounted.setupState.focusedTaskError, /不一致/)
    assert.match(mounted.setupState.focusedTaskError, /已拒绝展示/)

    // 2. 响应 task_id 匹配 -> 正常加载详情并自动定位到目标产物
    returnedTaskId = 'imgtask_gal_expect'
    await mounted.setupState.loadFocusedTask('imgtask_gal_expect', 0)
    assert.equal(mounted.setupState.focusedTaskError, '')
    assert.equal(mounted.setupState.focusedTaskDetail?.item.task_id, 'imgtask_gal_expect')
    assert.equal(mounted.setupState.previewFile?.path, '2026/gal.png')
  } finally {
    mounted.unmount()
    handoffMod.clearOpsHandoff()
    clientMod.apiClient.defaults.adapter = prevAdapter
  }
})

test('C-W2 & C-N3: Gallery.vue protects focused-task preview tags/retry, refreshes focused task after retry, and clears previewFile on entry/catch', async () => {
  const prevAdapter = clientMod.apiClient.defaults.adapter
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/gallery', name: 'gallery', component: { render: () => null } },
    ],
  })
  await router.push('/gallery')
  await router.isReady()

  let taskDetailCalls = 0
  let retryCalls = 0
  let taskDetailMode = 'with_rel'

  clientMod.apiClient.defaults.adapter = async (config) => {
    if (config.url === '/api/images') {
      return makeAxiosResponse(config, 200, {
        items: [],
        total: 0,
        total_size: 0,
        page: 1,
        page_size: 24,
        counts: { all: 0, image: 0 },
      })
    }
    if (config.url === '/api/images/tags') {
      return makeAxiosResponse(config, 200, { tags: [] })
    }
    if (config.url === '/api/images/storage') {
      return makeAxiosResponse(config, 200, { catalog_count: 0, image_count: 0, disk_free_mb: 100 })
    }
    if (config.url === '/api/images/sync/status') {
      return makeAxiosResponse(config, 200, { paused: false, pending: 0, running: 0, failed: 0, cleanup_staging: 0 })
    }
    if (config.url === '/api/images/sync/retry') {
      retryCalls += 1
      return makeAxiosResponse(config, 200, { retried: 1 })
    }
    if (config.url === '/api/image-tasks/imgtask_gal_focus') {
      taskDetailCalls += 1
      if (taskDetailMode === 'error') {
        const err = new Error('boom')
        err.response = makeAxiosResponse(config, 500, { detail: { error: 'backend failed' } })
        throw err
      }
      const hasRel = taskDetailMode === 'with_rel'
      return makeAxiosResponse(config, 200, {
        item: {
          task_id: 'imgtask_gal_focus',
          created_at: 1735344000,
          updated_at: 1735344010,
          operation: 'generate',
          channel_id: 'vivify',
          model: 'vivify-flux-2',
          caller_kind: 'api_key',
          caller_label: 'AppKey',
          status: 'succeeded',
          requested_count: 1,
          succeeded_count: 1,
          elapsed_ms: 800,
          generation_state: 'succeeded',
          settlement_state: 'settled',
          storage_summary: { total: 1, local_available: 1, sync_failed: 1 },
          recovery_state: 'none',
        },
        artifacts: [
          {
            image_index: 0,
            rel: hasRel ? '2026/retry.png' : '',
            url: '/images/2026/retry.png',
            thumbnail_url: '/image-thumbnails/2026/retry.webp',
            local_available: true,
            staging_available: false,
            webdav_available: false,
            local_expired: false,
            remote_expired: false,
            replica_status: 'sync_failed',
            readable: true,
            status_code: 'ok',
          },
        ],
        settlement: {
          state: 'settled',
          task_usage_recorded: true,
          dedup_usage_settled: true,
          usage_entry_present: true,
          usage_entry_aggregated_or_pruned: false,
          settled_count: 1,
        },
        recovery: {
          state: 'none',
          can_auto_recover: false,
          external_attempts: 0,
          max_external_attempts: 12,
          local_attempts: 0,
          next_attempt_at: 0,
          deadline_at: 0,
        },
        related_logs: { items: [], truncated: false },
        as_of: '2026-12-28T08:00:00Z',
      })
    }
    return makeAxiosResponse(config, 404, {})
  }

  const mounted = mountHeadlessSfc(GallerySfc, { router })
  try {
    await flushAsync()
    const state = mounted.setupState

    // 1. 聚焦任务产物未命中当前页 GalleryFile 时：禁用标签编辑（防空 tags 覆写原标签），合法 rel 时允许重试补传
    taskDetailMode = 'with_rel'
    await state.loadFocusedTask('imgtask_gal_focus', 0)
    assert.equal(state.previewFile?.path, '2026/retry.png')
    assert.equal(state.lightboxShowTagAction, false, 'focused-task preview without full GalleryFile must disable tag action')
    assert.equal(state.lightboxShowRetryAction, true, 'focused-task preview with valid rel allows retry action')
    state.openTagEditor(state.previewFile)
    assert.equal(state.tagEditorFile, null, 'openTagEditor must refuse focused-task synthetic preview')

    // 2. retrySingleFile 成功后，同步刷新 loadFocusedTask(focusedTaskId) 更新聚焦卡片状态
    const callsBeforeRetry = taskDetailCalls
    await state.retrySingleFile(state.previewFile)
    await flushAsync()
    assert.equal(retryCalls, 1)
    assert.equal(taskDetailCalls, callsBeforeRetry + 1, 'retrySingleFile success must refresh active focusedTaskId')

    // 3. 产物缺少 rel 时同时关闭 show-retry-action，且阻止调用 retry API
    taskDetailMode = 'without_rel'
    await state.loadFocusedTask('imgtask_gal_focus', 0)
    assert.equal(state.lightboxShowTagAction, false)
    assert.equal(state.lightboxShowRetryAction, false, 'missing artifact.rel must disable retry action')
    await state.retrySingleFile(state.previewFile)
    assert.equal(retryCalls, 1, 'retrySingleFile must not send POST when artifact.rel is missing')

    // 4. C-N3: loadFocusedTask 在入口与 catch 分支必须清空旧 previewFile
    assert.ok(state.previewFile)
    taskDetailMode = 'error'
    await state.loadFocusedTask('imgtask_gal_focus', 0)
    assert.equal(state.previewFile, null, 'loadFocusedTask error must leave previewFile cleared')
    assert.ok(state.focusedTaskError)
  } finally {
    mounted.unmount()
    clientMod.apiClient.defaults.adapter = prevAdapter
  }
})

test('C-W5: recoveryReasonLabel covers real Go backend reason codes and DebugCenter avoids duplicating unknown English codes', () => {
  const realBackendCodes = [
    'recovery_budget_exhausted',
    'recovery_deadline_exceeded',
    'acceptance_checkpoint_incomplete',
    'provider_base_url_changed',
    'orphan_dedup_fact',
    'no_recovery_checkpoint',
    'account_not_found',
    'account_disabled',
    'account_subject_changed',
    'account_subject_unverifiable',
    'provider_base_url_unverifiable',
    'local_repair_exhausted',
    'external_recovery_disabled',
    'uncertain_acceptance',
    'partial_conflict_manual',
    'output_count_mismatch',
    'upstream_poll_error',
    'imported_backup_disabled',
    'gallery_blob_missing',
    'gallery_partial_images',
    'local_result_saved_write_error',
    'local_dedup_check_error',
    'recovery_provider_unavailable',
    'output_empty',
    // legacy aliases
    'budget_exhausted',
    'deadline_exceeded',
    'no_checkpoint',
    'incomplete_checkpoint',
    'provider_base_changed',
  ]
  for (const code of realBackendCodes) {
    const label = imageTasksMod.recoveryReasonLabel(code)
    assert.ok(label && label !== code, `recoveryReasonLabel must provide localized label for backend code ${code}`)
  }
  assert.equal(imageTasksMod.recoveryReasonLabel('future_unknown_code'), 'future_unknown_code')

  const debugSrc = fs.readFileSync(path.join(srcRoot, 'views/DebugCenter.vue'), 'utf8')
  assert.match(
    debugSrc,
    /v-if="recoveryReasonLabel\(task\.recovery_reason_code\) !== task\.recovery_reason_code"/,
    'DebugCenter.vue must suppress duplicate parenthesized raw code when no localized label exists',
  )
})

test('C-W3: DebugCenter auto-falls back from empty page > 1 once, keeps pagination independent, and guards post-unmount continuations', async () => {
  const prevAdapter = clientMod.apiClient.defaults.adapter
  const pinia = createPinia()
  setActivePinia(pinia)
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: '/debug', name: 'debug', component: { render: () => null } }],
  })
  await router.push('/debug')
  await router.isReady()

  const pendingCalls = []
  let pendingResponder = (params) => ({
    items: [],
    total: 0,
    page: Number(params?.page || 1),
    page_size: Number(params?.page_size || 50),
    as_of: '2026-12-28T09:00:00Z',
  })
  let rejectDiagCheck
  let resolvePendingAction

  clientMod.apiClient.defaults.adapter = async (config) => {
    if (config.url === '/api/diagnostics/pending-verifications') {
      pendingCalls.push({ ...(config.params || {}) })
      return makeAxiosResponse(config, 200, pendingResponder(config.params || {}))
    }
    if (config.url === '/api/diagnostics/images') {
      return new Promise((_, reject) => {
        rejectDiagCheck = reject
      })
    }
    if (config.url?.startsWith('/api/diagnostics/pending-verifications/') && config.url.endsWith('/resolve')) {
      return new Promise((resolve) => {
        resolvePendingAction = () => resolve(makeAxiosResponse(config, 200, { item: { task_id: 'imgtask_p2_1', status: 'failed' } }))
      })
    }
    if (config.url === '/api/channels') {
      return makeAxiosResponse(config, 200, { channels: [] })
    }
    if (config.url === '/api/model-catalog') {
      return makeAxiosResponse(config, 200, { image_models: ['gpt-image-2.6'], lines: [] })
    }
    return makeAxiosResponse(config, 200, {})
  }

  const mounted = mountHeadlessSfc(DebugCenterSfc, { router, pinia })
  try {
    await flushAsync()
    const state = mounted.setupState

    // 1. 第 2 页裁决末条后返回 total=20, page=2, page_size=20, items=[] -> 自动回退到第 1 页并补查一次
    pendingCalls.length = 0
    pendingResponder = (params) => {
      const page = Number(params.page || 1)
      if (page === 2) {
        return { items: [], total: 20, page: 2, page_size: 20, as_of: '2026-12-28T09:01:00Z' }
      }
      return {
        items: [{
          task_id: 'imgtask_p1_item',
          source: 'image_task',
          caller_kind: 'api_key',
          caller_label: 'App',
          operation: 'generate',
          channel_id: 'vivify',
          model: 'vivify-flux-2',
          requested_count: 1,
          outbound_count: 1,
          succeeded_count: 0,
          status: 'pending_verification',
          usage_recorded: false,
          created_at: 1735344000,
          updated_at: 1735344010,
          resolution_token: 'tok.sig',
        }],
        total: 20,
        page: 1,
        page_size: 20,
        as_of: '2026-12-28T09:01:00Z',
      }
    }

    await state.loadPendingVerifications({ page: 2, pageSize: 20 })
    assert.equal(pendingCalls.length, 2, 'must fall back from empty page 2 to page 1 in one extra request')
    assert.equal(pendingCalls[0].page, 2)
    assert.equal(pendingCalls[1].page, 1)
    assert.equal(state.pendingPage, 1)
    assert.equal(state.pendingTasks.length, 1)
    assert.equal(state.pendingTasks[0].task_id, 'imgtask_p1_item')

    // 2. 若回退页仍因并发为空，最多回退一次不死循环
    pendingCalls.length = 0
    pendingResponder = (params) => ({
      items: [],
      total: 40,
      page: Number(params.page || 1),
      page_size: 20,
      as_of: '2026-12-28T09:02:00Z',
    })
    await state.loadPendingVerifications({ page: 3, pageSize: 20 })
    assert.equal(pendingCalls.length, 2, 'empty page fallback must run at most once to avoid infinite loop')
    assert.equal(pendingCalls[1].page, 2)

    // 3. 卸载后异步失败的 submitDiagnosticCheck 与异步完成的 handleResolvePending 均绝不再触发 loadPendingVerifications()
    const confirmDialog = confirmDialogMod.useConfirmDialog()
    state.selectedChannel = 'chatgpt'
    state.selectedModel = 'gpt-image-2.6'
    state.prompt = 'test unmount safety'
    state.confirmQuotaConsumption = true
    const diagPromise = state.submitDiagnosticCheck()

    const resolvePromise = state.handleResolvePending({
      task_id: 'imgtask_p2_1',
      source: 'image_task',
      caller_kind: 'api_key',
      caller_label: 'App',
      operation: 'generate',
      channel_id: 'vivify',
      model: 'vivify-flux-2',
      requested_count: 1,
      outbound_count: 1,
      succeeded_count: 0,
      status: 'pending_verification',
      usage_recorded: false,
      created_at: 1735344000,
      updated_at: 1735344010,
      resolution_token: 'tok.sig',
    }, 'confirm_failed')
    await flushAsync()
    confirmDialog.confirm()
    await flushAsync()
    pendingCalls.length = 0

    mounted.unmount()
    rejectDiagCheck(new Error('late network error after unmount'))
    resolvePendingAction()
    await Promise.all([diagPromise, resolvePromise])
    await flushAsync()
    assert.equal(pendingCalls.length, 0, 'unmounted DebugCenter must NOT trigger loadPendingVerifications after late submitDiagnosticCheck or handleResolvePending')
  } finally {
    try { mounted.unmount() } catch {}
    clientMod.apiClient.defaults.adapter = prevAdapter
  }

  // 校验模板中 <ListPagination> 独立渲染于 pendingTotal > 0，不再嵌套于 pendingTasks 非空分支内
  const debugSrc = fs.readFileSync(path.join(srcRoot, 'views/DebugCenter.vue'), 'utf8')
  assert.match(debugSrc, /<\/article>\s*<\/div>\s*<ListPagination\s+v-if="pendingTotal > 0"/s)
})

test('C-W6: Logs.vue closes both detail drawers across logs/logs-tasks switch and sends only 1 /api/logs on cold-start /logs/tasks -> /logs', async () => {
  const prevAdapter = clientMod.apiClient.defaults.adapter
  const systemCalls = []

  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/logs', name: 'logs', component: { render: () => null } },
      { path: '/logs/tasks', name: 'logs-tasks', component: { render: () => null } },
    ],
  })
  await router.push('/logs/tasks')
  await router.isReady()

  clientMod.apiClient.defaults.adapter = async (config) => {
    if (config.url === '/api/logs') {
      systemCalls.push({ params: { ...(config.params || {}) } })
      return makeAxiosResponse(config, 200, {
        items: [],
        total: 0,
        limit: 20,
        offset: 0,
        has_more: false,
        facets: { statuses: {}, endpoints: {}, models: {}, accounts: {} },
        stats: { total: 0, success: 0, failed: 0, limited: 0, image: 0 },
      })
    }
    return makeAxiosResponse(config, 200, { items: [], total: 0 })
  }

  const mounted = mountHeadlessSfc(LogsSfc, { router })
  try {
    await flushAsync()
    const state = mounted.setupState
    assert.equal(state.activeLogView, 'tasks')
    assert.equal(systemCalls.length, 0)

    // 1. 在 /logs/tasks 打开任务详情抽屉后切回「调用日志」：
    //    - 抽屉自动关闭（不跨标签悬浮残留）；
    //    - 冷启动 /logs/tasks -> /logs 仅发送 1 次 /api/logs（不与 useListRouteState 同 tick 双发）！
    state.openTaskDetail('imgtask_floating_1')
    assert.equal(state.activeTaskDetailId, 'imgtask_floating_1')

    state.setActiveLogView('system')
    await flushAsync()
    assert.equal(router.currentRoute.value.name, 'logs')
    assert.equal(state.activeLogView, 'system')
    assert.equal(state.activeTaskDetailId, '', 'task detail drawer must close when switching from /logs/tasks to /logs')
    assert.equal(systemCalls.length, 1, 'cold-start /logs/tasks -> /logs must issue exactly ONE /api/logs request')

    // 2. 在 /logs 同时打开日志详情与关联任务详情后切回 /logs/tasks -> 两个抽屉同时关闭
    state.openDetail(logsApiMod.normalizeSystemLogRow({ id: 'call-drawer-1', type: 'call', detail: { task_id: 'imgtask_floating_2' } }, 0))
    state.openTaskDetail('imgtask_floating_2')
    assert.ok(state.selectedLog)
    assert.equal(state.activeTaskDetailId, 'imgtask_floating_2')

    state.setActiveLogView('tasks')
    await flushAsync()
    assert.equal(router.currentRoute.value.name, 'logs-tasks')
    assert.equal(state.selectedLog, null, 'log detail drawer must close when switching to /logs/tasks')
    assert.equal(state.activeTaskDetailId, '', 'task detail drawer must close when switching to /logs/tasks')
  } finally {
    mounted.unmount()
    clientMod.apiClient.defaults.adapter = prevAdapter
  }
})

test('C-W7 & C-N2: ImageTaskDetailModal handles nested Escape priority, restores pre-open focus, detaches listener, and resets downloadingIndex', async () => {
  const prevAdapter = clientMod.apiClient.defaults.adapter
  const prevDocument = globalThis.document
  const hadDocument = Object.prototype.hasOwnProperty.call(globalThis, 'document')

  const keydownListeners = new Set()
  let triggerFocusCalls = 0
  const triggerElement = {
    isConnected: true,
    focus() {
      triggerFocusCalls += 1
    },
  }
  globalThis.document = {
    activeElement: triggerElement,
    addEventListener(type, fn) {
      if (type === 'keydown') keydownListeners.add(fn)
    },
    removeEventListener(type, fn) {
      if (type === 'keydown') keydownListeners.delete(fn)
    },
  }

  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/logs', name: 'logs', component: { render: () => null } },
      { path: '/gallery', name: 'gallery', component: { render: () => null } },
      { path: '/debug', name: 'debug', component: { render: () => null } },
    ],
  })
  await router.push('/logs')
  await router.isReady()

  clientMod.apiClient.defaults.adapter = async (config) => {
    const id = String(config.url || '').split('/').pop()
    return makeAxiosResponse(config, 200, {
      item: {
        task_id: id,
        created_at: 1735344000,
        updated_at: 1735344010,
        operation: 'generate',
        channel_id: 'vivify',
        model: 'vivify-flux-2',
        caller_kind: 'api_key',
        caller_label: 'App',
        status: 'succeeded',
        requested_count: 1,
        succeeded_count: 1,
        elapsed_ms: 500,
        generation_state: 'succeeded',
        settlement_state: 'settled',
        storage_summary: { total: 1, local_available: 1 },
        recovery_state: 'none',
      },
      artifacts: [
        {
          image_index: 0,
          rel: '2026/a.png',
          url: '/images/2026/a.png',
          thumbnail_url: '/image-thumbnails/2026/a.webp',
          local_available: true,
          staging_available: false,
          webdav_available: false,
          local_expired: false,
          remote_expired: false,
          readable: true,
          status_code: 'ok',
        },
      ],
      settlement: {
        state: 'settled',
        task_usage_recorded: true,
        dedup_usage_settled: true,
        usage_entry_present: true,
        usage_entry_aggregated_or_pruned: false,
        settled_count: 1,
      },
      recovery: {
        state: 'none',
        can_auto_recover: false,
        external_attempts: 0,
        max_external_attempts: 12,
        local_attempts: 0,
        next_attempt_at: 0,
        deadline_at: 0,
      },
      related_logs: { items: [], truncated: false },
      as_of: '2026-12-28T09:00:00Z',
    })
  }

  let closeEmitCount = 0
  const mounted = mountHeadlessSfc(ImageTaskDetailModalSfc, {
    router,
    props: {
      open: true,
      taskId: 'imgtask_kbd_1',
      onClose: () => {
        closeEmitCount += 1
        mounted.props.open = false
      },
    },
  })

  try {
    await flushAsync()
    const state = mounted.setupState
    assert.equal(keydownListeners.size, 1, 'open drawer must attach document keydown listener')

    // 1. C-N2：切换任务时重置 downloadingIndex 为 null
    state.downloadingIndex = 0
    mounted.props.taskId = 'imgtask_kbd_2'
    await flushAsync()
    assert.equal(state.downloadingIndex, null, 'switching taskId must reset downloadingIndex to null')

    // 2. C-W7：嵌套灯箱打开时，首次 Escape 只关闭灯箱、不关闭任务详情抽屉
    state.openArtifactPreview(state.detail.artifacts[0])
    assert.ok(state.previewArtifact)

    const dispatchEscape = () => {
      const evt = {
        key: 'Escape',
        preventDefault() {},
        stopPropagation() {},
      }
      for (const fn of [...keydownListeners]) fn(evt)
    }

    dispatchEscape()
    await nextTick()
    assert.equal(state.previewArtifact, null, 'first Escape must close nested lightbox first')
    assert.equal(closeEmitCount, 0, 'first Escape must NOT close task detail drawer while lightbox was open')
    assert.equal(triggerFocusCalls, 0)

    // 3. 再次 Escape 关闭任务详情抽屉、移除监听、重置 downloadingIndex 并恢复打开前焦点
    state.downloadingIndex = 0
    dispatchEscape()
    await flushAsync()
    assert.equal(closeEmitCount, 1)
    assert.equal(state.downloadingIndex, null, 'closing drawer must reset downloadingIndex to null')
    assert.equal(keydownListeners.size, 0, 'closing drawer must remove document keydown listener')
    assert.equal(triggerFocusCalls, 1, 'closing drawer must restore focus to previously focused trigger element')
  } finally {
    mounted.unmount()
    if (!hadDocument) {
      delete globalThis.document
    } else {
      globalThis.document = prevDocument
    }
    clientMod.apiClient.defaults.adapter = prevAdapter
  }
})

test('C-N4: ImageTasksPanel ignores row click during text selection and adds keyboard accessibility on mobile cards', async () => {
  const prevAdapter = clientMod.apiClient.defaults.adapter
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: '/logs/tasks', name: 'logs-tasks', component: { render: () => null } }],
  })
  await router.push('/logs/tasks')
  await router.isReady()

  clientMod.apiClient.defaults.adapter = async (config) => makeAxiosResponse(config, 200, {
    items: [],
    total: 0,
    page: 1,
    page_size: 20,
    as_of: '2026-12-28T09:00:00Z',
  })

  const openedTaskIds = []
  const mounted = mountHeadlessSfc(ImageTasksPanelSfc, {
    router,
    props: {
      onOpenTask: (id) => openedTaskIds.push(id),
    },
  })
  try {
    await flushAsync()
    let mockSelectionText = 'imgtask_copy_me'
    globalThis.window.getSelection = () => ({ toString: () => mockSelectionText })

    mounted.setupState.handleRowClick('imgtask_copy_me')
    assert.deepEqual(openedTaskIds, [], 'non-empty text selection must suppress row click open-task')

    mockSelectionText = ''
    mounted.setupState.handleRowClick('imgtask_open_me')
    assert.deepEqual(openedTaskIds, ['imgtask_open_me'])
  } finally {
    mounted.unmount()
    clientMod.apiClient.defaults.adapter = prevAdapter
  }

  const panelSrc = fs.readFileSync(path.join(srcRoot, 'views/logs/ImageTasksPanel.vue'), 'utf8')
  assert.match(panelSrc, /tabindex="0"/)
  assert.match(panelSrc, /role="button"/)
  assert.match(panelSrc, /@keydown\.enter\.prevent="emit\('open-task', item\.task_id\)"/)
  assert.match(panelSrc, /@keydown\.space\.prevent="emit\('open-task', item\.task_id\)"/)
})
