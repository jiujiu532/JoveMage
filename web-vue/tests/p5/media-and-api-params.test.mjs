import test from 'node:test'
import assert from 'node:assert/strict'
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { registerHooks } from 'node:module'
import { createMemoryHistory, createRouter } from 'vue-router'
import { computed, effectScope, nextTick, reactive } from 'vue'
import { parse as parseSfc, compileTemplate } from '@vue/compiler-sfc'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const webVueRoot = path.resolve(__dirname, '../..')
const srcRoot = path.join(webVueRoot, 'src')

/**
 * 拦截 api/client，并解析 Vite `@/` 别名与省略 `.ts` 后缀的相对导入，
 * 使 Node 单测能够直接加载并执行真实的 `api/logs.ts`、`api/gallery.ts`、`api/accounts.ts` 与 `useListRouteState.ts`。
 */
const recordedGetCalls = []
let nextGetResponder = async () => ({})

globalThis.__P5_MOCK_API_CLIENT__ = {
  get: async (url, config) => {
    recordedGetCalls.push({ url, config })
    return nextGetResponder(url, config)
  },
  post: async () => ({}),
  delete: async () => ({}),
  request: async () => ({}),
}

const MOCK_CLIENT_URL = 'p5mock:///api-client'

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
    if (specifier === './client' || specifier === '@/api/client') {
      return { url: MOCK_CLIENT_URL, shortCircuit: true }
    }
    if (specifier.startsWith('@/')) {
      const target = path.join(srcRoot, specifier.slice(2))
      const resolvedUrl = resolveTsFile(target)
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
    if (url === MOCK_CLIENT_URL) {
      return {
        format: 'module',
        shortCircuit: true,
        source: 'export default globalThis.__P5_MOCK_API_CLIENT__;',
      }
    }
    return nextLoad(url, context)
  },
})

const logsMod = await import('../../src/api/logs.ts')
const galleryMod = await import('../../src/api/gallery.ts')
const accountsMod = await import('../../src/api/accounts.ts')
const listRouteMod = await import('../../src/composables/useListRouteState.ts')

test('logs API params normalize channel & type=all and forward AbortSignal', async () => {
  // 1. 合法渠道透传，all/空/未知渠道省略，type=all 映射空串
  assert.equal(logsMod.normalizeLogChannelParam('chatgpt'), 'chatgpt')
  assert.equal(logsMod.normalizeLogChannelParam('Vivify'), 'vivify')
  assert.equal(logsMod.normalizeLogChannelParam('IGLY'), 'igly')
  assert.equal(logsMod.normalizeLogChannelParam('all'), undefined)
  assert.equal(logsMod.normalizeLogChannelParam(''), undefined)
  assert.equal(logsMod.normalizeLogChannelParam('firefly'), undefined)

  const withChannel = logsMod.buildLogsQueryParams({
    type: 'all',
    channel: 'vivify',
    status: 'failed',
    start_date: '2026-12-01',
    end_date: '2026-12-28',
    limit: 20,
    offset: 20,
  })
  assert.equal(withChannel.type, '')
  assert.equal(withChannel.channel, 'vivify')
  assert.equal(withChannel.status, 'failed')
  assert.equal(withChannel.limit, 20)
  assert.equal(withChannel.offset, 20)

  const withoutChannel = logsMod.buildLogsQueryParams({
    type: 'call',
    channel: 'all',
    limit: 50,
    offset: 0,
  })
  assert.equal(withoutChannel.type, 'call')
  assert.equal('channel' in withoutChannel, false)

  // 2. listSystem / getLogs / listRuntime 实际透传 channel 与 AbortSignal
  recordedGetCalls.length = 0
  nextGetResponder = async () => ({
    items: [
      { id: 'log-21', type: 'call', detail: { channel: 'vivify', status: 'failed', model: 'vivify-flux-2' } },
    ],
    total: 45,
    limit: 20,
    offset: 20,
    has_more: true,
    facets: { statuses: { failed: 45 }, endpoints: {}, models: { 'vivify-flux-2': 45 }, accounts: {} },
    stats: { total: 45, success: 0, failed: 45, limited: 0, image: 45 },
  })
  const controller = new AbortController()
  const res = await logsMod.logsApi.getLogs(
    { type: 'all', channel: 'vivify', status: 'failed', limit: 20, offset: 20 },
    { signal: controller.signal },
  )
  assert.equal(recordedGetCalls.length, 1)
  assert.equal(recordedGetCalls[0].url, '/api/logs')
  assert.equal(recordedGetCalls[0].config.params.channel, 'vivify')
  assert.equal(recordedGetCalls[0].config.params.type, '')
  assert.equal(recordedGetCalls[0].config.signal, controller.signal)
  assert.equal(res.total, 45)
  assert.equal(res.has_more, true)
  assert.equal(res.stats.failed, 45)

  recordedGetCalls.length = 0
  nextGetResponder = async () => ({ items: [], total: 0, limit: 100, sources: { memory: true, files: [] } })
  await logsMod.logsApi.listRuntime({ level: 'error', limit: 100 }, { signal: controller.signal })
  assert.equal(recordedGetCalls[0].url, '/api/runtime-logs')
  assert.equal(recordedGetCalls[0].config.signal, controller.signal)
})

test('logs normalizePreviewUrl & normalizeSystemLogRow enforce same-origin private media paths and persisted channel facts', () => {
  // 根路径部署
  assert.equal(
    logsMod.normalizePreviewUrl('/images/2026/a.png', { mountBase: '/', envApiUrl: '', trustedOrigin: 'https://console.example' }),
    '/images/2026/a.png',
  )
  // 前缀部署 /jovemage/
  assert.equal(
    logsMod.normalizePreviewUrl('/images/2026/a.png', { mountBase: '/jovemage/', envApiUrl: '', trustedOrigin: 'https://console.example' }),
    '/jovemage/images/2026/a.png',
  )
  assert.equal(
    logsMod.normalizePreviewUrl('/jovemage/image-thumbnails/2026/a.webp', { mountBase: '/jovemage/', envApiUrl: '', trustedOrigin: 'https://console.example' }),
    '/jovemage/image-thumbnails/2026/a.webp',
  )
  assert.equal(
    logsMod.normalizePreviewUrl('https://console.example/jovemage/images/2026/a.png?v=1', { mountBase: '/jovemage/', envApiUrl: '', trustedOrigin: 'https://console.example' }),
    '/jovemage/images/2026/a.png?v=1',
  )

  // 严禁任意外部源、协议相对、路径穿越、非媒体路径伪装为同源私图
  for (const bad of [
    'https://evil.example/images/stolen.png',
    'https://evil.example/a.png',
    '//evil.example/images/a.png',
    'file-service://file-abc',
    'javascript:alert(1)',
    '/images/../secret.png',
    '/images/%2e%2e/secret.png',
    '/api/accounts',
  ]) {
    assert.equal(
      logsMod.normalizePreviewUrl(bad, { mountBase: '/jovemage/', envApiUrl: '', trustedOrigin: 'https://console.example' }),
      '',
      `must reject untrusted log preview URL: ${bad}`,
    )
  }

  // 未归属记录不按模型名猜测渠道；有持久化 channel 的记录保留结构化归属
  const unattributed = logsMod.normalizeSystemLogRow(
    {
      id: 'log-unattributed',
      type: 'call',
      detail: {
        model: 'gpt-image-2.6',
        urls: ['https://evil.example/images/leak.png', '/images/2026/ok.png'],
      },
    },
    0,
    { mountBase: '/jovemage/', envApiUrl: '', trustedOrigin: 'https://console.example' },
  )
  assert.equal(unattributed.channel, 'unknown')
  assert.deepEqual(unattributed.imageUrls, ['/jovemage/images/2026/ok.png'])

  const attributed = logsMod.normalizeSystemLogRow(
    {
      id: 'log-igly',
      type: 'call',
      detail: {
        channel: 'igly',
        model: 'igly-pro',
      },
    },
    1,
    { mountBase: '/', envApiUrl: '', trustedOrigin: 'https://console.example' },
  )
  assert.equal(attributed.channel, 'igly')
})

test('gallery API params forward channel & AbortSignal and keep server-paged metadata', async () => {
  assert.equal(galleryMod.normalizeGalleryChannelParam('chatgpt'), 'chatgpt')
  assert.equal(galleryMod.normalizeGalleryChannelParam('vivify'), 'vivify')
  assert.equal(galleryMod.normalizeGalleryChannelParam('IGLY'), 'igly')
  assert.equal(galleryMod.normalizeGalleryChannelParam('all'), undefined)
  assert.equal(galleryMod.normalizeGalleryChannelParam('elss'), undefined)

  const paramsWithChannel = galleryMod.buildGalleryQueryParams({
    channel: 'igly',
    start_date: '2026-12-01',
    end_date: '2026-12-28',
    limit: 24,
    offset: 24,
  })
  assert.deepEqual(paramsWithChannel, {
    channel: 'igly',
    start_date: '2026-12-01',
    end_date: '2026-12-28',
    limit: 24,
    offset: 24,
  })

  const paramsAll = galleryMod.buildGalleryQueryParams({
    channel: 'all',
    limit: 24,
    offset: 0,
  })
  assert.equal('channel' in paramsAll, false)

  recordedGetCalls.length = 0
  nextGetResponder = async () => ({
    items: [
      {
        filename: 'igly-25.png',
        path: '2026-12-28/igly-25.png',
        url: '/images/2026-12-28/igly-25.png',
        thumbnail_url: '/image-thumbnails/2026-12-28/igly-25.webp',
        size: 1024,
        channel_id: 'igly',
      },
    ],
    total: 49,
    total_size: 50176,
    retention_days: 15,
    counts: { all: 49, image: 49 },
    page: 2,
    page_size: 24,
    page_count: 3,
  })
  const controller = new AbortController()
  const res = await galleryMod.galleryApi.getFiles(
    { channel: 'igly', page: 2, page_size: 24, start_date: '2026-12-01' },
    { signal: controller.signal },
  )
  assert.equal(recordedGetCalls.length, 1)
  assert.equal(recordedGetCalls[0].url, '/api/images')
  assert.equal(recordedGetCalls[0].config.params.channel, 'igly')
  assert.equal(recordedGetCalls[0].config.params.limit, 24)
  assert.equal(recordedGetCalls[0].config.params.offset, 24)
  assert.equal(recordedGetCalls[0].config.signal, controller.signal)
  assert.equal(res.total, 49)
  assert.equal(res.page, 2)
  assert.equal(res.page_count, 3)
  assert.equal(res.counts.all, 49)

  // 附属读请求同样透传 AbortSignal
  recordedGetCalls.length = 0
  nextGetResponder = async () => ({ tags: ['a'], disk_free_mb: 100, pending: 0, running: 0, cleanup_staging: 0, succeeded: 0, failed: 0, paused_node_disabled: 0, active_batch_id: '', batch_total: 0, batch_succeeded: 0, batch_failed: 0, batch_pending: 0, recent_errors: [] })
  await galleryMod.galleryApi.getTags({ signal: controller.signal })
  await galleryMod.galleryApi.getStorage({ signal: controller.signal })
  await galleryMod.galleryApi.getSyncStatus(undefined, { signal: controller.signal })
  assert.equal(recordedGetCalls.length, 3)
  for (const call of recordedGetCalls) {
    assert.equal(call.config.signal, controller.signal)
  }
})

test('gallery relativeUrl & resolveGalleryFileUrl compose prefixed paths and reject untrusted external origins', () => {
  const prefixedOpts = {
    mountBase: '/jovemage/',
    envApiUrl: '',
    trustedOrigin: 'https://console.example',
  }

  // relativeUrl 始终返回受控逻辑路径（不双拼前缀），外链安全回落至合法 fallbackPath
  assert.equal(
    galleryMod.relativeUrl('/jovemage/image-thumbnails/2026/a.webp', '2026/a.png', prefixedOpts),
    '/image-thumbnails/2026/a.webp',
  )
  assert.equal(
    galleryMod.relativeUrl('https://evil.example/images/stolen.png', '2026/safe.png', prefixedOpts),
    '/images/2026/safe.png',
  )
  // 配置独立 public_base_url 时，thumbnail_url 必须回落到 /image-thumbnails/ 而非全尺寸原图 /images/
  assert.equal(
    galleryMod.relativeUrl('https://cdn.other.example/image-thumbnails/2026/a.png', '2026/a.png', {
      ...prefixedOpts,
      fallbackPrefix: '/image-thumbnails/',
    }),
    '/image-thumbnails/2026/a.png',
  )
  // resolveGalleryFileUrl 在 url 为空时仍支持受控 fallbackLogicalPath（单图诊断 saved_rels 回落）
  assert.equal(
    galleryMod.resolveGalleryFileUrl('', {
      ...prefixedOpts,
      fallbackLogicalPath: '/images/2026/diag.png',
    }),
    '/jovemage/images/2026/diag.png',
  )
  assert.equal(
    galleryMod.relativeUrl('https://evil.example/images/stolen.png', '../etc/passwd', prefixedOpts),
    '',
  )

  // resolveGalleryFileUrl 在前缀部署下正确拼接 /jovemage/images/... 与 /jovemage/image-thumbnails/...，不重复拼接
  assert.equal(
    galleryMod.resolveGalleryFileUrl('/images/2026/a.png', prefixedOpts),
    '/jovemage/images/2026/a.png',
  )
  assert.equal(
    galleryMod.resolveGalleryFileUrl('/jovemage/images/2026/a.png', prefixedOpts),
    '/jovemage/images/2026/a.png',
  )
  assert.equal(
    galleryMod.resolveGalleryFileUrl('/image-thumbnails/2026/a.webp', prefixedOpts),
    '/jovemage/image-thumbnails/2026/a.webp',
  )
  assert.equal(
    galleryMod.resolveGalleryFileUrl('/images/2026/a.png', { mountBase: '/', envApiUrl: '', trustedOrigin: 'https://console.example' }),
    '/images/2026/a.png',
  )
  assert.equal(
    galleryMod.resolveGalleryFileUrl('/images/2026/a.png', { mountBase: '/jovemage/', envApiUrl: 'https://api.example.com/', trustedOrigin: 'https://console.example' }),
    'https://api.example.com/images/2026/a.png',
  )

  // 拒绝任意外部源、协议相对、javascript 与路径穿越
  for (const bad of [
    'https://evil.example/images/stolen.png',
    '//evil.example/images/stolen.png',
    'javascript:alert(1)',
    '/images/../secret.png',
    '/images/%2e%2e/secret.png',
    '/api/images',
  ]) {
    assert.equal(
      galleryMod.resolveGalleryFileUrl(bad, prefixedOpts),
      '',
      `must reject untrusted gallery file URL: ${bad}`,
    )
  }
})

test('accounts API forwards AbortSignal for list & listGroups', async () => {
  recordedGetCalls.length = 0
  nextGetResponder = async () => ({ items: [], total: 0, all_total: 0, page: 2, page_size: 20 })
  const controller = new AbortController()
  await accountsMod.accountsApi.list(
    { page: 2, page_size: 20, source_type: 'chatgpt', status: 'limited' },
    { signal: controller.signal },
  )
  await accountsMod.accountsApi.listGroups({ signal: controller.signal })
  assert.equal(recordedGetCalls.length, 2)
  assert.equal(recordedGetCalls[0].url, '/api/accounts')
  assert.equal(recordedGetCalls[0].config.params.source_type, 'chatgpt')
  assert.equal(recordedGetCalls[0].config.params.status, 'limited')
  assert.equal(recordedGetCalls[0].config.params.page, 2)
  assert.equal(recordedGetCalls[0].config.signal, controller.signal)
  assert.equal(recordedGetCalls[1].url, '/api/account-groups')
  assert.equal(recordedGetCalls[1].config.signal, controller.signal)
})

test('createLatestRequestGuard aborts superseded requests and identifies canceled errors', () => {
  const guard = listRouteMod.createLatestRequestGuard()
  const first = guard.begin()
  assert.equal(first.isCurrent(), true)
  assert.equal(first.signal.aborted, false)

  const second = guard.begin()
  assert.equal(first.isCurrent(), false)
  assert.equal(first.signal.aborted, true)
  assert.equal(second.isCurrent(), true)
  assert.equal(second.signal.aborted, false)

  guard.cancel()
  assert.equal(second.isCurrent(), false)
  assert.equal(second.signal.aborted, true)

  assert.equal(listRouteMod.isRequestCanceledError({ name: 'AbortError' }), true)
  assert.equal(listRouteMod.isRequestCanceledError({ name: 'CanceledError' }), true)
  assert.equal(listRouteMod.isRequestCanceledError({ code: 'ERR_CANCELED' }), true)
  assert.equal(listRouteMod.isRequestCanceledError({ __CANCEL__: true }), true)
  assert.equal(listRouteMod.isRequestCanceledError(new Error('network down')), false)
})

test('Accounts.vue, Logs.vue, Gallery.vue, and settings security/keys SFC templates compile cleanly and preserve invariants', () => {
  for (const relPath of [
    'views/Accounts.vue',
    'views/Logs.vue',
    'views/Gallery.vue',
    'views/settings/SettingsUserKeysPanel.vue',
    'views/settings/SettingsSecurityPanel.vue',
  ]) {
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

  const logsSource = fs.readFileSync(path.join(srcRoot, 'views/Logs.vue'), 'utf8')
  assert.equal(logsSource.includes('if (isFetching.value) return'), false, 'Logs.vue must not drop concurrent filter changes via busy early-return')
  assert.equal(logsSource.includes('row.channel === channelId'), false, 'Logs.vue must not apply post-pagination channel filtering')
  assert.equal(logsSource.includes('routeTargetLogId'), false, 'Logs.vue must not read non-whitelisted log_id from URL')

  const gallerySource = fs.readFileSync(path.join(srcRoot, 'views/Gallery.vue'), 'utf8')
  assert.equal(gallerySource.includes('data.files.filter('), false, 'Gallery.vue must not apply post-pagination channel filtering')
  assert.equal(gallerySource.includes('nextFiles.length'), false, 'Gallery.vue must not override total with current page length')
  assert.equal(gallerySource.includes("haystack.includes('vivify-')"), false, 'Gallery.vue must not guess channel from filename/tags')

  const accountsQuerySource = fs.readFileSync(path.join(srcRoot, 'views/accounts/useAccountListQuery.ts'), 'utf8')
  assert.equal(accountsQuerySource.includes('watch(channelTabOptions'), false, 'useAccountListQuery must not reset sourceFilter before channels load')
})

function createReactiveRouteProxy(router) {
  return reactive({
    name: computed(() => router.currentRoute.value.name),
    path: computed(() => router.currentRoute.value.path),
    fullPath: computed(() => router.currentRoute.value.fullPath),
    query: computed(() => router.currentRoute.value.query),
    params: computed(() => router.currentRoute.value.params),
    hash: computed(() => router.currentRoute.value.hash),
    meta: computed(() => router.currentRoute.value.meta),
    matched: computed(() => router.currentRoute.value.matched),
  })
}

async function flushRouter() {
  await new Promise((resolve) => setTimeout(resolve, 10))
  await nextTick()
}

test('useListRouteState enforces T5 bare preference, back/forward page_size, deep-link single fetch, and bounded reconcileTotal', async () => {
  // 模拟独立 localStorage 验证偏好写入与历史回放不反写
  const storageMap = new Map()
  const prevWindow = globalThis.window
  globalThis.window = {
    localStorage: {
      getItem: (key) => (storageMap.has(key) ? storageMap.get(key) : null),
      setItem: (key, value) => { storageMap.set(key, String(value)) },
      removeItem: (key) => { storageMap.delete(key) },
    },
  }

  try {
    const Dummy = { template: '<div />' }
    const makeRouter = async (initialPath) => {
      const router = createRouter({
        history: createMemoryHistory(),
        routes: [
          { path: '/accounts', name: 'accounts', component: Dummy },
          { path: '/logs', name: 'logs', component: Dummy },
          { path: '/gallery', name: 'gallery', component: Dummy },
        ],
      })
      await router.push(initialPath)
      await router.isReady()
      return router
    }

    // 1. 裸 /accounts (默认 20) -> 改 50 -> 后退恢复 20（不覆盖偏好 50）-> 前进恢复 50
    {
      const router = await makeRouter('/accounts')
      const route = createReactiveRouteProxy(router)
      const events = []
      const scope = effectScope()
      const ctrl = scope.run(() => listRouteMod.useListRouteState({
        policy: 'accounts',
        route,
        router,
        preferenceKey: 'accounts-page-size',
        onChange: (state, meta) => {
          events.push({ state: { ...state }, source: meta.source })
        },
      }))
      await flushRouter()

      assert.equal(router.currentRoute.value.fullPath, '/accounts?page_size=20')
      assert.equal(events.length, 1)
      assert.equal(events[0].source, 'init')
      assert.equal(events[0].state.pageSize, 20)

      await ctrl.setPageSize(50)
      await flushRouter()
      assert.equal(router.currentRoute.value.fullPath, '/accounts?page_size=50')
      assert.equal(storageMap.get('accounts-page-size'), '50')
      assert.equal(events.length, 2)
      assert.equal(events[1].source, 'push')
      assert.equal(events[1].state.pageSize, 50)

      router.back()
      await new Promise((r) => setTimeout(r, 15))
      await flushRouter()
      assert.equal(router.currentRoute.value.fullPath, '/accounts?page_size=20')
      assert.equal(storageMap.get('accounts-page-size'), '50', 'history back must not overwrite user preference')
      assert.equal(events.length, 3)
      assert.equal(events[2].source, 'pop')
      assert.equal(events[2].state.pageSize, 20)

      router.forward()
      await new Promise((r) => setTimeout(r, 15))
      await flushRouter()
      assert.equal(router.currentRoute.value.fullPath, '/accounts?page_size=50')
      assert.equal(events.length, 4)
      assert.equal(events[3].source, 'pop')
      assert.equal(events[3].state.pageSize, 50)

      scope.stop()
    }

    // 2. 直达 /accounts?channel=chatgpt&status=limited&page=2：不受偏好 50 覆盖，仅一次主查询，不被改回第 1 页
    {
      const router = await makeRouter('/accounts?channel=chatgpt&status=limited&page=2')
      const route = createReactiveRouteProxy(router)
      const events = []
      const scope = effectScope()
      const ctrl = scope.run(() => listRouteMod.useListRouteState({
        policy: 'accounts',
        route,
        router,
        preferenceKey: 'accounts-page-size',
        onChange: (state, meta) => {
          events.push({ state: { ...state }, source: meta.source })
        },
      }))
      await flushRouter()

      assert.equal(router.currentRoute.value.fullPath, '/accounts?channel=chatgpt&status=limited&page=2&page_size=20')
      assert.equal(events.length, 1)
      assert.deepEqual(events[0].state, { channel: 'chatgpt', status: 'limited', page: 2, pageSize: 20 })

      // 越界回正最多补查一次
      await ctrl.setPage(5)
      await flushRouter()
      assert.equal(events.length, 2)

      const firstReconcile = await ctrl.reconcileTotal(45)
      await flushRouter()
      assert.equal(firstReconcile.corrected, true)
      assert.equal(firstReconcile.targetPage, 3)
      assert.equal(firstReconcile.needsRefetch, true)
      assert.equal(router.currentRoute.value.fullPath, '/accounts?channel=chatgpt&status=limited&page=3&page_size=20')

      // 持续缩减时不再无限补查
      const secondReconcile = await ctrl.reconcileTotal(20)
      await flushRouter()
      assert.equal(secondReconcile.corrected, true)
      assert.equal(secondReconcile.targetPage, 1)
      assert.equal(secondReconcile.needsRefetch, false)
      assert.equal(secondReconcile.exhaustedRetry, true)
      assert.equal(router.currentRoute.value.fullPath, '/accounts?channel=chatgpt&status=limited&page_size=20')
      assert.equal(events.length, 2, 'reconcileTotal replace must not trigger duplicate onChange')

      scope.stop()
    }

    // 3. /gallery 越界回正：服务端已返回有效末页时，URL replace 回正且不补查
    {
      const router = await makeRouter('/gallery?channel=igly&page=9&page_size=24')
      const route = createReactiveRouteProxy(router)
      const events = []
      const scope = effectScope()
      const ctrl = scope.run(() => listRouteMod.useListRouteState({
        policy: 'gallery',
        route,
        router,
        preferenceKey: 'gallery-page-size',
        onChange: (state, meta) => {
          events.push({ state: { ...state }, source: meta.source })
        },
      }))
      await flushRouter()
      assert.equal(events.length, 1)

      const rec = await ctrl.reconcileTotal(49, { serverReturnedPage: 3 })
      await flushRouter()
      assert.equal(rec.corrected, true)
      assert.equal(rec.targetPage, 3)
      assert.equal(rec.needsRefetch, false)
      assert.equal(router.currentRoute.value.fullPath, '/gallery?channel=igly&page=3&page_size=24')
      assert.equal(events.length, 1)

      scope.stop()
    }

    // 4. /logs 的 type=all 在 URL 中始终保留，不因省略退回默认 call
    {
      const router = await makeRouter('/logs')
      const route = createReactiveRouteProxy(router)
      const events = []
      const scope = effectScope()
      const ctrl = scope.run(() => listRouteMod.useListRouteState({
        policy: 'logs',
        route,
        router,
        preferenceKey: 'system-log-limit',
        onChange: (state, meta) => {
          events.push({ state: { ...state }, source: meta.source })
        },
      }))
      await flushRouter()
      assert.equal(router.currentRoute.value.fullPath, '/logs?page_size=20')

      await ctrl.setFilters({ type: 'all', channel: 'vivify', status: 'failed' })
      await flushRouter()
      assert.equal(router.currentRoute.value.fullPath, '/logs?type=all&channel=vivify&status=failed&page_size=20')
      assert.equal(events[events.length - 1].state.type, 'all')

      scope.stop()
    }

    // 5. 越界回正并落入有效页后重置重试配额，后续删光末页仍能再次补查回正
    {
      const router = await makeRouter('/logs?page=3&page_size=20')
      const route = createReactiveRouteProxy(router)
      const scope = effectScope()
      const ctrl = scope.run(() => listRouteMod.useListRouteState({
        policy: 'logs',
        route,
        router,
        preferenceKey: 'system-log-limit',
      }))
      await flushRouter()

      // 第 1 次越界：总数 40 → 回正第 2 页且需要补查
      const firstRec = await ctrl.reconcileTotal(40)
      await flushRouter()
      assert.equal(firstRec.corrected, true)
      assert.equal(firstRec.targetPage, 2)
      assert.equal(firstRec.needsRefetch, true)

      // 补查第 2 页成功落在有效页内 → 重置重试配额
      const validRec = await ctrl.reconcileTotal(40)
      assert.equal(validRec.corrected, false)

      // 随后删光第 2 页，总数降为 20 → 再次获得 1 次越界补查回正到第 1 页
      const afterDeleteRec = await ctrl.reconcileTotal(20)
      await flushRouter()
      assert.equal(afterDeleteRec.corrected, true)
      assert.equal(afterDeleteRec.targetPage, 1)
      assert.equal(afterDeleteRec.needsRefetch, true)
      assert.equal(afterDeleteRec.exhaustedRetry, false)

      scope.stop()
    }
  } finally {
    if (prevWindow === undefined) {
      delete globalThis.window
    } else {
      globalThis.window = prevWindow
    }
  }
})

function createDeferred() {
  let resolve
  let reject
  const promise = new Promise((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

test('useListRouteState concurrency & rollback regressions (W-6, W-7, W-8, N-1)', async () => {
  const storageMap = new Map()
  const prevWindow = globalThis.window
  globalThis.window = {
    localStorage: {
      getItem: (key) => (storageMap.has(key) ? storageMap.get(key) : null),
      setItem: (key, value) => { storageMap.set(key, String(value)) },
      removeItem: (key) => { storageMap.delete(key) },
    },
  }

  try {
    const Dummy = { template: '<div />' }
    const makeRouter = async (initialPath) => {
      const router = createRouter({
        history: createMemoryHistory(),
        routes: [
          { path: '/accounts', name: 'accounts', component: Dummy },
          { path: '/logs', name: 'logs', component: Dummy },
        ],
      })
      await router.push(initialPath)
      await router.isReady()
      return router
    }

    // W-6: 并发 setPage(2) 被 setPage(3) 取消时，旧失败分支不得清空新令牌而将第 3 页误判为 pop
    {
      const router = await makeRouter('/accounts?page_size=20')
      const route = createReactiveRouteProxy(router)
      const events = []
      const scope = effectScope()
      const ctrl = scope.run(() => listRouteMod.useListRouteState({
        policy: 'accounts',
        route,
        router,
        preferenceKey: 'accounts-page-size',
        onChange: (state, meta) => {
          events.push({ state: { ...state }, source: meta.source })
        },
      }))
      await flushRouter()
      assert.equal(events.length, 1)
      assert.equal(events[0].source, 'init')

      const gatePage2Entered = createDeferred()
      const gatePage2 = createDeferred()
      const gatePage3Entered = createDeferred()
      const gatePage3 = createDeferred()
      const removeGuard = router.beforeEach(async (to) => {
        if (to.query.page === '2') {
          gatePage2Entered.resolve()
          await gatePage2.promise
        } else if (to.query.page === '3') {
          gatePage3Entered.resolve()
          await gatePage3.promise
        }
        return true
      })

      const p2Promise = ctrl.setPage(2)
      await gatePage2Entered.promise

      const p3Promise = ctrl.setPage(3)
      await gatePage3Entered.promise

      // 先让被取代的 setPage(2) 结束并落入 failure 分支，确认不会清空 setPage(3) 的 pendingNav 令牌
      gatePage2.resolve()
      const ok2 = await p2Promise
      assert.equal(ok2, false)

      gatePage3.resolve()
      const ok3 = await p3Promise
      assert.equal(ok3, true)
      await flushRouter()

      removeGuard()
      assert.equal(router.currentRoute.value.fullPath, '/accounts?page=3&page_size=20')
      assert.equal(events.length, 2)
      assert.equal(events[1].state.page, 3)
      assert.equal(events[1].source, 'push', 'superseded setPage failure must not wipe newer push token into pop')

      scope.stop()
    }

    // W-7 (A): 首屏非规范路由规范化 replace 期间并发触发同键规范导航，被取消的首屏同步仍应触发一次 onChange
    {
      storageMap.clear()
      const router = await makeRouter('/accounts')
      const route = createReactiveRouteProxy(router)
      const events = []

      let canonicalReplaceCalls = 0
      const firstReplaceEntered = createDeferred()
      const firstReplaceGate = createDeferred()
      const removeGuard = router.beforeEach(async (to) => {
        if (to.fullPath === '/accounts?page_size=20') {
          canonicalReplaceCalls += 1
          if (canonicalReplaceCalls === 1) {
            firstReplaceEntered.resolve()
            await firstReplaceGate.promise
          }
        }
        return true
      })

      const scope = effectScope()
      const ctrl = scope.run(() => listRouteMod.useListRouteState({
        policy: 'accounts',
        route,
        router,
        preferenceKey: 'accounts-page-size',
        onChange: (state, meta) => {
          events.push({ state: { ...state }, source: meta.source })
        },
      }))

      await firstReplaceEntered.promise
      // 并发发起同键规范导航，使路由先行落地为 /accounts?page_size=20，同时取消首个 replace
      await router.replace({ name: 'accounts', query: { page_size: '20' } })
      await flushRouter()

      firstReplaceGate.resolve()
      await flushRouter()
      removeGuard()

      assert.equal(router.currentRoute.value.fullPath, '/accounts?page_size=20')
      assert.equal(ctrl.state.value.page, 1)
      assert.equal(ctrl.state.value.pageSize, 20)
      assert.equal(events.length, 1, 'concurrent same-key replace must not drop initial onChange')
      assert.equal(events[0].source, 'init')
      assert.equal(events[0].state.pageSize, 20)

      scope.stop()
    }

    // W-7 (B): 非规范路由 replace 被守卫拦截拒绝时，同步回滚 lastAppliedKey、lastAppliedState 与 state.value
    {
      storageMap.clear()
      const router = await makeRouter('/accounts?page_size=20')
      const route = createReactiveRouteProxy(router)
      const events = []
      const scope = effectScope()
      const ctrl = scope.run(() => listRouteMod.useListRouteState({
        policy: 'accounts',
        route,
        router,
        preferenceKey: 'accounts-page-size',
        onChange: (state, meta) => {
          events.push({ state: { ...state }, source: meta.source })
        },
      }))
      await flushRouter()
      assert.equal(events.length, 1)
      assert.deepEqual(ctrl.state.value, { channel: 'all', status: 'all', page: 1, pageSize: 20 })

      let blockCanonical = true
      const removeGuard = router.beforeEach((to) => {
        if (blockCanonical && to.fullPath === '/accounts?channel=chatgpt&page=2&page_size=20') {
          return false
        }
        return true
      })

      // 进入非规范查询（缺 page_size），其自动 replace 被守卫拒绝
      await router.push('/accounts?channel=chatgpt&page=2')
      await flushRouter()

      assert.equal(router.currentRoute.value.fullPath, '/accounts?channel=chatgpt&page=2')
      assert.equal(events.length, 1, 'rejected canonical replace must not fire onChange')
      assert.deepEqual(
        ctrl.state.value,
        { channel: 'all', status: 'all', page: 1, pageSize: 20 },
        'rejected canonical replace must roll back state.value to previousState',
      )

      // 放行守卫后再次同步：因 lastAppliedKey 已回滚，可正常落地并触发 onChange
      blockCanonical = false
      removeGuard()
      await ctrl.syncFromRoute()
      await flushRouter()

      assert.equal(router.currentRoute.value.fullPath, '/accounts?channel=chatgpt&page=2&page_size=20')
      assert.equal(events.length, 2)
      assert.deepEqual(ctrl.state.value, { channel: 'chatgpt', status: 'all', page: 2, pageSize: 20 })

      scope.stop()
    }

    // W-8: 守卫拦截取消 setPageSize 时，不得提前写入 localStorage 偏好；放行后才持久化
    {
      storageMap.clear()
      storageMap.set('accounts-page-size', '20')
      const router = await makeRouter('/accounts?page_size=20')
      const route = createReactiveRouteProxy(router)
      const scope = effectScope()
      const ctrl = scope.run(() => listRouteMod.useListRouteState({
        policy: 'accounts',
        route,
        router,
        preferenceKey: 'accounts-page-size',
      }))
      await flushRouter()

      let blockSizeChange = true
      const removeGuard = router.beforeEach((to) => {
        if (blockSizeChange && to.query.page_size === '50') {
          return false
        }
        return true
      })

      const blockedOk = await ctrl.setPageSize(50)
      await flushRouter()
      assert.equal(blockedOk, false)
      assert.equal(router.currentRoute.value.fullPath, '/accounts?page_size=20')
      assert.equal(storageMap.get('accounts-page-size'), '20', 'blocked setPageSize must not pollute localStorage preference')

      blockSizeChange = false
      removeGuard()
      const allowedOk = await ctrl.setPageSize(50)
      await flushRouter()
      assert.equal(allowedOk, true)
      assert.equal(router.currentRoute.value.fullPath, '/accounts?page_size=50')
      assert.equal(storageMap.get('accounts-page-size'), '50', 'confirmed setPageSize must persist preference')

      scope.stop()
    }

    // N-1: reconcileTotal 在 router.replace 抛异常或被守卫取消时统一回滚 state.value / 去重键 / pendingNav
    {
      storageMap.clear()
      const router = await makeRouter('/accounts?page=5&page_size=20')
      const route = createReactiveRouteProxy(router)
      const events = []
      const scope = effectScope()
      const ctrl = scope.run(() => listRouteMod.useListRouteState({
        policy: 'accounts',
        route,
        router,
        preferenceKey: 'accounts-page-size',
        onChange: (state, meta) => {
          events.push({ state: { ...state }, source: meta.source })
        },
      }))
      await flushRouter()
      assert.equal(ctrl.state.value.page, 5)
      assert.equal(events.length, 1)

      // 1) router.replace 抛出异常
      const origReplace = router.replace.bind(router)
      router.replace = async () => {
        throw new Error('simulated replace exception')
      }
      const recThrow = await ctrl.reconcileTotal(45)
      router.replace = origReplace

      assert.deepEqual(recThrow, {
        corrected: false,
        targetPage: 5,
        needsRefetch: false,
        exhaustedRetry: false,
      })
      assert.equal(ctrl.state.value.page, 5, 'reconcileTotal exception must roll back state.value')
      assert.equal(router.currentRoute.value.fullPath, '/accounts?page=5&page_size=20')

      // 2) router.replace 被守卫取消返回 failure
      let blockReconcile = true
      const removeGuard = router.beforeEach((to) => {
        if (blockReconcile && to.query.page === '3') {
          return false
        }
        return true
      })
      const recFailure = await ctrl.reconcileTotal(45)
      blockReconcile = false
      removeGuard()

      assert.deepEqual(recFailure, {
        corrected: false,
        targetPage: 5,
        needsRefetch: false,
        exhaustedRetry: false,
      })
      assert.equal(ctrl.state.value.page, 5, 'reconcileTotal guard failure must roll back state.value')

      // 回滚后再次回正仍可正常生效，且不会遗留脏 pendingNav 影响后续 push 判定
      const recRecovered = await ctrl.reconcileTotal(45)
      await flushRouter()
      assert.equal(recRecovered.corrected, true)
      assert.equal(recRecovered.targetPage, 3)
      assert.equal(recRecovered.needsRefetch, true)
      assert.equal(ctrl.state.value.page, 3)
      assert.equal(router.currentRoute.value.fullPath, '/accounts?page=3&page_size=20')

      const pushed = await ctrl.setPage(2)
      await flushRouter()
      assert.equal(pushed, true)
      assert.equal(events[events.length - 1].state.page, 2)
      assert.equal(events[events.length - 1].source, 'push')

      scope.stop()
    }
  } finally {
    if (prevWindow === undefined) {
      delete globalThis.window
    } else {
      globalThis.window = prevWindow
    }
  }
})
