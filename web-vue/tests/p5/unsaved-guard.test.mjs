import test from 'node:test'
import assert from 'node:assert/strict'
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { registerHooks } from 'node:module'
import { createRenderer, defineComponent, h, nextTick, ref, watch } from 'vue'
import { createMemoryHistory, createRouter, RouterView } from 'vue-router'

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
})

const { useConfirmDialog } = await import('../../src/composables/useConfirmDialog.ts')
const {
  isForcedNavigationBypassActive,
  runWithForcedNavigationBypass,
  useUnsavedGuard,
} = await import('../../src/composables/useUnsavedGuard.ts')

/**
 * 轻量无头 Vue 3 自定义渲染器：在纯 Node 进程内真实挂载组件树与 RouterView，
 * 完整执行 setup / onMounted / onBeforeUnmount / onBeforeRouteLeave / onBeforeRouteUpdate。
 */
function createHeadlessNode(type, text = '') {
  return {
    type,
    text,
    parentNode: null,
    children: [],
  }
}

const headlessRenderer = createRenderer({
  patchProp() {},
  insert(child, parent, anchor = null) {
    if (!child || !parent) return
    if (child.parentNode) {
      const oldIdx = child.parentNode.children.indexOf(child)
      if (oldIdx >= 0) child.parentNode.children.splice(oldIdx, 1)
    }
    child.parentNode = parent
    if (anchor) {
      const idx = parent.children.indexOf(anchor)
      if (idx >= 0) {
        parent.children.splice(idx, 0, child)
        return
      }
    }
    parent.children.push(child)
  },
  remove(child) {
    if (!child?.parentNode) return
    const idx = child.parentNode.children.indexOf(child)
    if (idx >= 0) child.parentNode.children.splice(idx, 1)
    child.parentNode = null
  },
  createElement(tag) {
    return createHeadlessNode(tag)
  },
  createText(text) {
    return createHeadlessNode('#text', text)
  },
  createComment(text) {
    return createHeadlessNode('#comment', text)
  },
  setText(node, text) {
    node.text = text
  },
  setElementText(node, text) {
    node.children = []
    node.text = text
  },
  parentNode(node) {
    return node.parentNode
  },
  nextSibling(node) {
    if (!node?.parentNode) return null
    const siblings = node.parentNode.children
    const idx = siblings.indexOf(node)
    return idx >= 0 && idx + 1 < siblings.length ? siblings[idx + 1] : null
  },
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

async function flushTicks(delayMs = 10) {
  await nextTick()
  await new Promise((resolve) => setTimeout(resolve, delayMs))
  await nextTick()
}

function withMockWindow(fn) {
  const prevWindow = globalThis.window
  const listenersByType = new Map()

  const getSet = (type) => {
    let set = listenersByType.get(type)
    if (!set) {
      set = new Set()
      listenersByType.set(type, set)
    }
    return set
  }

  globalThis.window = {
    addEventListener(type, listener) {
      getSet(type).add(listener)
    },
    removeEventListener(type, listener) {
      getSet(type).delete(listener)
    },
  }

  const getListeners = (type) => Array.from(getSet(type))

  return Promise.resolve()
    .then(() => fn({ getListeners }))
    .finally(() => {
      // 确保全局单例确认框在每个用例结束后复位干净
      useConfirmDialog().cancel(true)
      if (prevWindow === undefined) {
        delete globalThis.window
      } else {
        globalThis.window = prevWindow
      }
    })
}

async function mountRouterApp(routes, initialPath) {
  const router = createRouter({
    history: createMemoryHistory(),
    routes,
  })
  const Root = defineComponent({
    name: 'TestRoot',
    setup() {
      return () => h(RouterView)
    },
  })
  const app = headlessRenderer.createApp(Root)
  app.use(router)
  await router.push(initialPath)
  await router.isReady()
  const container = createHeadlessNode('root')
  app.mount(container)
  await flushTicks()
  return {
    router,
    app,
    unmount: async () => {
      app.unmount()
      await flushTicks()
    },
  }
}

const PlainView = defineComponent({
  name: 'PlainView',
  setup() {
    return () => h('div', 'plain')
  },
})

test('W-13: dirty onBeforeRouteLeave cancel preserves route & draft, confirm discards only in afterEach', async () => {
  await withMockWindow(async () => {
    const confirmDialog = useConfirmDialog()
    const dirty = ref(false)
    const draft = ref('initial-draft')
    let discardCount = 0

    const EditorView = defineComponent({
      name: 'EditorView',
      setup() {
        useUnsavedGuard({
          isDirty: () => dirty.value,
          leaveMessage: '离开编辑页确认文案',
          onDiscard: () => {
            discardCount += 1
            dirty.value = false
            draft.value = ''
          },
        })
        return () => h('div', draft.value)
      },
    })

    let blockedGate = null
    let allowDelayedGate = null

    const { router, unmount } = await mountRouterApp(
      [
        { path: '/editor', name: 'editor', component: EditorView },
        { path: '/other', name: 'other', component: PlainView },
        { path: '/blocked', name: 'blocked', component: PlainView },
        { path: '/delayed', name: 'delayed', component: PlainView },
      ],
      '/editor',
    )

    router.beforeEach(async (to) => {
      if (to.path === '/blocked' && blockedGate) {
        await blockedGate.promise
        return false
      }
      if (to.path === '/delayed' && allowDelayedGate) {
        await allowDelayedGate.promise
        return true
      }
      return true
    })

    try {
      // 1. 干净状态离开不弹确认框
      await router.push('/other')
      await flushTicks()
      assert.equal(router.currentRoute.value.fullPath, '/other')
      assert.equal(confirmDialog.open.value, false)

      // 回到编辑页并置脏
      await router.push('/editor')
      await flushTicks()
      dirty.value = true
      draft.value = 'unsaved-content'

      // 2. 脏态离开点「取消」：停留在 /editor，草稿与脏态保持不变
      const cancelNav = router.push('/other')
      await flushTicks()
      assert.equal(confirmDialog.open.value, true)
      assert.equal(confirmDialog.message.value, '离开编辑页确认文案')

      confirmDialog.cancel()
      await cancelNav
      await flushTicks()
      assert.equal(router.currentRoute.value.fullPath, '/editor')
      assert.equal(dirty.value, true)
      assert.equal(draft.value, 'unsaved-content')
      assert.equal(discardCount, 0)

      // 3. 脏态点「确认」但后续 beforeEach 中止导航：afterEach 带 failure，绝不丢弃草稿
      blockedGate = createDeferred()
      const blockedNav = router.push('/blocked')
      await flushTicks()
      assert.equal(confirmDialog.open.value, true)

      confirmDialog.confirm()
      await flushTicks()
      assert.equal(discardCount, 0, 'must not discard before navigation commits')
      assert.equal(draft.value, 'unsaved-content')

      blockedGate.resolve()
      await blockedNav
      await flushTicks()
      assert.equal(router.currentRoute.value.fullPath, '/editor')
      assert.equal(discardCount, 0, 'aborted navigation after confirm must NOT discard draft')
      assert.equal(dirty.value, true)
      assert.equal(draft.value, 'unsaved-content')

      // 4. 脏态点「确认」且导航最终提交：仅在 afterEach 落地后丢弃草稿
      allowDelayedGate = createDeferred()
      const delayedNav = router.push('/delayed')
      await flushTicks()
      assert.equal(confirmDialog.open.value, true)

      confirmDialog.confirm()
      await flushTicks()
      // beforeEach 尚未放行，此时仍未到 afterEach，不得提前清空草稿
      assert.equal(discardCount, 0, 'draft must stay intact until router.afterEach')
      assert.equal(draft.value, 'unsaved-content')

      allowDelayedGate.resolve()
      await delayedNav
      await flushTicks()
      assert.equal(router.currentRoute.value.fullPath, '/delayed')
      assert.equal(discardCount, 1, 'draft must be discarded once in afterEach')
      assert.equal(dirty.value, false)
      assert.equal(draft.value, '')
    } finally {
      await unmount()
    }
  })
})

test('W-13: beforeEach redirect reuses single confirmation without prompting twice', async () => {
  await withMockWindow(async () => {
    const confirmDialog = useConfirmDialog()
    const dirty = ref(true)
    const draft = ref('redirect-draft')
    let discardCount = 0
    let dialogOpenCount = 0

    const stopOpenWatch = watch(
      () => confirmDialog.open.value,
      (isOpen) => {
        if (isOpen) dialogOpenCount += 1
      },
    )

    const EditorView = defineComponent({
      name: 'RedirectEditorView',
      setup() {
        useUnsavedGuard({
          isDirty: () => dirty.value,
          onDiscard: () => {
            discardCount += 1
            dirty.value = false
            draft.value = ''
          },
        })
        return () => h('div', draft.value)
      },
    })

    const { router, unmount } = await mountRouterApp(
      [
        { path: '/editor', name: 'editor', component: EditorView },
        { path: '/alias', name: 'alias', component: PlainView },
        { path: '/final', name: 'final', component: PlainView },
      ],
      '/editor',
    )

    router.beforeEach((to) => {
      if (to.path === '/alias') {
        return { path: '/final' }
      }
      return true
    })

    try {
      const navPromise = router.push('/alias')
      await flushTicks()
      assert.equal(confirmDialog.open.value, true)
      assert.equal(dialogOpenCount, 1)

      confirmDialog.confirm()
      await navPromise
      await flushTicks()

      assert.equal(router.currentRoute.value.fullPath, '/final')
      assert.equal(dialogOpenCount, 1, 'beforeEach redirect must NOT open a second confirmation dialog')
      assert.equal(discardCount, 1)
      assert.equal(dirty.value, false)
      assert.equal(draft.value, '')
    } finally {
      stopOpenWatch()
      await unmount()
    }
  })
})

test('W-13: guardRouteUpdate + guardQueryChange guards same-route query back while runInternalValidationNavigation bypasses without discarding', async () => {
  await withMockWindow(async () => {
    const confirmDialog = useConfirmDialog()
    const dirty = ref(false)
    const draft = ref('key-draft')
    let discardCount = 0
    let runInternal = null

    const KeysLikeView = defineComponent({
      name: 'KeysLikeView',
      setup() {
        const guard = useUnsavedGuard({
          guardRouteUpdate: true,
          guardQueryChange: true,
          updateMessage: '同页查询切换确认文案',
          isDirty: () => dirty.value,
          onDiscard: () => {
            discardCount += 1
            dirty.value = false
            draft.value = ''
          },
        })
        runInternal = guard.runInternalValidationNavigation
        return () => h('div', draft.value)
      },
    })

    const { router, unmount } = await mountRouterApp(
      [
        { path: '/keys', name: 'keys', component: KeysLikeView },
        { path: '/other', name: 'other', component: PlainView },
      ],
      '/keys?status=all&page=1',
    )

    try {
      // 干净态推进历史记录到第 2 页
      await router.push('/keys?status=enabled&page=2')
      await flushTicks()
      assert.equal(router.currentRoute.value.fullPath, '/keys?status=enabled&page=2')

      // 置脏后点击浏览器后退：同路由 query 变化必须触发守护确认
      dirty.value = true
      draft.value = 'editing-key-ip'

      router.back()
      await flushTicks(20)
      assert.equal(confirmDialog.open.value, true)
      assert.equal(confirmDialog.message.value, '同页查询切换确认文案')

      // 取消后退：保留第 2 页地址与草稿
      confirmDialog.cancel()
      await flushTicks(20)
      assert.equal(router.currentRoute.value.fullPath, '/keys?status=enabled&page=2')
      assert.equal(dirty.value, true)
      assert.equal(draft.value, 'editing-key-ip')
      assert.equal(discardCount, 0)

      // 内部校验/回正导航经 runInternalValidationNavigation 旁路放行，不弹窗也不丢草稿
      assert.ok(runInternal)
      await runInternal(() => router.replace('/keys?status=enabled&page=1'))
      await flushTicks()
      assert.equal(confirmDialog.open.value, false)
      assert.equal(router.currentRoute.value.fullPath, '/keys?status=enabled&page=1')
      assert.equal(dirty.value, true, 'internal validation navigation must preserve dirty state')
      assert.equal(draft.value, 'editing-key-ip', 'internal validation navigation must preserve draft')
      assert.equal(discardCount, 0)

      // 再次触发后退并确认：成功回到第 1 条历史并丢弃草稿
      router.back()
      await flushTicks(20)
      assert.equal(confirmDialog.open.value, true)

      confirmDialog.confirm()
      await flushTicks(20)
      assert.equal(router.currentRoute.value.fullPath, '/keys?status=all&page=1')
      assert.equal(discardCount, 1)
      assert.equal(dirty.value, false)
      assert.equal(draft.value, '')
    } finally {
      await unmount()
    }
  })
})

test('W-13: beforeunload listener attaches only while dirty and detaches on clean or unmount', async () => {
  await withMockWindow(async ({ getListeners }) => {
    const dirty = ref(false)

    const GuardedView = defineComponent({
      name: 'BeforeUnloadView',
      setup() {
        useUnsavedGuard({
          isDirty: () => dirty.value,
          onDiscard: () => {
            dirty.value = false
          },
        })
        return () => h('div', 'form')
      },
    })

    const { unmount } = await mountRouterApp(
      [{ path: '/form', name: 'form', component: GuardedView }],
      '/form',
    )

    // 初始干净态：不挂载 beforeunload，保持 BFCache 友好
    assert.equal(getListeners('beforeunload').length, 0)

    // 变脏后挂载 1 个监听器，且触发事件时调用 preventDefault 并设置 returnValue = ''
    dirty.value = true
    await flushTicks()
    const attached = getListeners('beforeunload')
    assert.equal(attached.length, 1)

    const fakeEvent = {
      prevented: false,
      returnValue: undefined,
      preventDefault() {
        this.prevented = true
      },
    }
    attached[0](fakeEvent)
    assert.equal(fakeEvent.prevented, true)
    assert.equal(fakeEvent.returnValue, '')

    // 恢复干净态后立即卸载监听器
    dirty.value = false
    await flushTicks()
    assert.equal(getListeners('beforeunload').length, 0)

    // 脏态下组件卸载也必须彻底清理监听器
    dirty.value = true
    await flushTicks()
    assert.equal(getListeners('beforeunload').length, 1)

    await unmount()
    assert.equal(getListeners('beforeunload').length, 0)
  })
})

test('W-13: runWithForcedNavigationBypass bypasses dirty guard, cancels active confirm dialog, and triggers cleanup', async () => {
  await withMockWindow(async ({ getListeners }) => {
    const confirmDialog = useConfirmDialog()
    const dirty = ref(true)
    const draft = ref('secret-token-draft')
    let forcedCleanupCalls = 0
    let discardCalls = 0

    const EditorView = defineComponent({
      name: 'ForcedBypassEditorView',
      setup() {
        useUnsavedGuard({
          isDirty: () => dirty.value,
          onDiscard: () => {
            discardCalls += 1
          },
          onForcedCleanup: () => {
            forcedCleanupCalls += 1
            dirty.value = false
            draft.value = ''
          },
        })
        return () => h('div', draft.value)
      },
    })

    const { router, unmount } = await mountRouterApp(
      [
        { path: '/editor', name: 'editor', component: EditorView },
        { path: '/other', name: 'other', component: PlainView },
        { path: '/login', name: 'login', component: PlainView },
      ],
      '/editor',
    )

    try {
      // 场景 1: 直接在脏态下执行强制登出跳转，绕过弹窗并立即触发清理与卸载 beforeunload
      assert.equal(getListeners('beforeunload').length, 1)
      await runWithForcedNavigationBypass(async () => {
        assert.equal(isForcedNavigationBypassActive(), true)
        await router.replace('/login')
      })
      await flushTicks()

      assert.equal(isForcedNavigationBypassActive(), false)
      assert.equal(confirmDialog.open.value, false)
      assert.equal(router.currentRoute.value.fullPath, '/login')
      assert.equal(forcedCleanupCalls, 1)
      assert.equal(discardCalls, 0)
      assert.equal(draft.value, '')
      assert.equal(getListeners('beforeunload').length, 0)

      // 场景 2: 确认弹层已经打开等待用户响应时，发生 401 强制会话失效，立即关闭弹层并放行跳登录
      await router.push('/editor')
      await flushTicks()
      dirty.value = true
      draft.value = 'secret-while-modal-open'
      await flushTicks()
      assert.equal(getListeners('beforeunload').length, 1)

      const pendingUserLeave = router.push('/other')
      await flushTicks()
      assert.equal(confirmDialog.open.value, true)

      await runWithForcedNavigationBypass(async () => {
        await router.replace('/login')
      })
      await pendingUserLeave
      await flushTicks()

      assert.equal(isForcedNavigationBypassActive(), false)
      assert.equal(confirmDialog.open.value, false, 'forced cleanup must immediately dismiss open confirm dialog')
      assert.equal(router.currentRoute.value.fullPath, '/login')
      assert.equal(forcedCleanupCalls, 2)
      assert.equal(draft.value, '')
      assert.equal(getListeners('beforeunload').length, 0)
    } finally {
      await unmount()
    }
  })
})
