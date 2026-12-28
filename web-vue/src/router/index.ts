import { defineComponent } from 'vue'
import {
  createMemoryHistory,
  createRouter,
  createWebHistory,
  type NavigationGuardReturn,
  type RouteLocationNormalized,
  type RouteMeta,
  type RouteRecordRaw,
  type Router,
} from 'vue-router'
import { isForcedNavigationBypassActive } from '@/composables/useUnsavedGuard'
import { clearOpsHandoff, clearOpsHandoffIfNotTargeting } from '@/lib/opsHandoff'
import { useAuthStore } from '@/stores/auth'
import {
  CONSOLE_TOP_PAGES,
  getPageByName,
  LOGS_SUB_PAGES,
  SETTINGS_TAB_PAGES,
  STANDALONE_PAGES,
  type AppRouteName,
  type ConsolePageName,
  type ListQueryPolicyName,
  type PageDefinition,
  type SettingsTabId,
} from './pages.ts'
import {
  isRawQueryIdentical,
  parseListQuery,
  serializeListQuery,
} from './query.ts'
import {
  isSafeHashAnchor,
  resolveSafeLoginRedirect,
  safeTarget,
  sanitizeBrowserLocationBeforeRouter,
} from './target.ts'

declare module 'vue-router' {
  interface RouteMeta {
    requiresAuth?: boolean
    shellKey?: string
    parentNav?: ConsolePageName
    title?: string
    pageTitle?: string
    settingsTab?: SettingsTabId
    tabLabel?: string
    channelId?: 'chatgpt' | 'vivify' | 'igly'
    queryPolicy?: ListQueryPolicyName
    isSetup?: boolean
    isLogin?: boolean
  }
}

/**
 * `/settings/*` 九个固定子路由的轻量占位组件：
 * 面板渲染由父级 `Settings.vue` 容器按 `route.meta.settingsTab` 驱动，
 * 提供空渲染组件可消除 Vue Router 缺失 component 的开发期警告。
 */
const SettingsSubRouteOutlet = defineComponent({
  name: 'SettingsSubRouteOutlet',
  render: () => null,
})

function buildRouteMeta(page: PageDefinition): RouteMeta {
  const meta: RouteMeta = {
    requiresAuth: page.requiresAuth,
    shellKey: page.shellKey,
    title: page.title,
    pageTitle: page.pageTitle,
  }
  if (page.parentNav !== undefined) meta.parentNav = page.parentNav
  if (page.settingsTab !== undefined) meta.settingsTab = page.settingsTab
  if (page.tabLabel !== undefined) meta.tabLabel = page.tabLabel
  if (page.channelId !== undefined) meta.channelId = page.channelId
  if (page.queryPolicy !== undefined) meta.queryPolicy = page.queryPolicy
  if (page.isSetup !== undefined) meta.isSetup = page.isSetup
  if (page.isLogin !== undefined) meta.isLogin = page.isLogin
  return meta
}

function stripHash(rawFullPath: string): string {
  const hashIdx = rawFullPath.indexOf('#')
  return hashIdx >= 0 ? rawFullPath.slice(0, hashIdx) : rawFullPath
}

function readMountBase(): string {
  const env = (
    typeof import.meta !== 'undefined'
    && (import.meta as { env?: Record<string, string | undefined> }).env
  ) || {}
  return env.BASE_URL || '/'
}

/**
 * 从单一页面注册表 `router/pages.ts` 生成完整路由表（零手工重复声明）。
 */
export function buildAppRoutes(): RouteRecordRaw[] {
  const standaloneRecords: RouteRecordRaw[] = STANDALONE_PAGES.map((page) => ({
    path: page.routePath,
    name: page.name,
    component: page.loader!,
    meta: buildRouteMeta(page),
  }))

  const consoleChildren: RouteRecordRaw[] = CONSOLE_TOP_PAGES.map((page): RouteRecordRaw => {
    if (page.name === 'settings') {
      const settingsSubRoutes: RouteRecordRaw[] = SETTINGS_TAB_PAGES.map((tabPage) => ({
        path: tabPage.routePath,
        name: tabPage.name,
        component: SettingsSubRouteOutlet,
        meta: buildRouteMeta(tabPage),
      }))
      return {
        path: page.routePath,
        component: page.loader!,
        meta: buildRouteMeta(page),
        children: [
          {
            path: '',
            name: 'settings',
            redirect: { name: 'settings-basic', params: {}, query: {}, hash: '' },
          },
          ...settingsSubRoutes,
          {
            path: ':invalid(.*)*',
            redirect: { name: 'settings-basic', params: {}, query: {}, hash: '' },
          },
        ],
      }
    }

    return {
      path: page.routePath,
      name: page.name,
      component: page.loader!,
      meta: buildRouteMeta(page),
    }
  })

  const logsSubRecords: RouteRecordRaw[] = LOGS_SUB_PAGES.map((page) => ({
    path: page.routePath,
    name: page.name,
    component: page.loader!,
    meta: buildRouteMeta(page),
  }))

  return [
    ...standaloneRecords,
    {
      path: '/',
      component: () => import('@/layouts/AppShell.vue'),
      meta: { requiresAuth: true },
      children: [...consoleChildren, ...logsSubRecords],
    },
    {
      path: '/:pathMatch(.*)*',
      redirect: { name: 'dashboard', params: {}, query: {}, hash: '' },
    },
  ]
}

export interface AuthGuardStoreLike {
  readonly isLoggedIn: boolean
  readonly setupInterrupted: boolean
  checkSetup: (force?: boolean) => Promise<boolean>
  checkAuth: (force?: boolean) => Promise<boolean>
}

export function createAuthBeforeEachGuard(
  getAuthStore: () => AuthGuardStoreLike = () => useAuthStore(),
  isForcedBypass: () => boolean = isForcedNavigationBypassActive,
): (to: RouteLocationNormalized) => Promise<NavigationGuardReturn> {
  return async (to) => {
    const authStore = getAuthStore()

    // 1. 首装门禁优先于会话探测：全新未安装或写盘中断锁定实例只开放 /setup，绝不触发 /auth/status。
    const needsSetup = await authStore.checkSetup(false)
    if (needsSetup || authStore.setupInterrupted) {
      if (to.name === 'setup') {
        if (to.path !== '/setup' || Object.keys(to.query).length > 0 || Boolean(to.hash)) {
          return { name: 'setup', query: {}, hash: '', replace: true }
        }
        return true
      }
      return { name: 'setup', query: {}, hash: '', replace: true }
    }

    // 2. 已安装实例禁止停留在 /setup
    if (to.name === 'setup') {
      if (authStore.isLoggedIn) {
        return { name: 'dashboard', query: {}, hash: '', replace: true }
      }
      return { name: 'login', query: {}, hash: '', replace: true }
    }

    // 3. 登录页守卫：已认证则以 replace 消费安全回跳；未认证则清洗非法/多余 query、大小写路径或 hash
    if (to.name === 'login') {
      const isAuthenticated = authStore.isLoggedIn
        || (!isForcedBypass() && await authStore.checkAuth())
      if (isAuthenticated) {
        const target = resolveSafeLoginRedirect(to.query.redirect)
        return { name: target.name, query: target.query, replace: true }
      }

      const normalized = safeTarget(stripHash(to.fullPath), { allowPublicRoutes: true })
      const cleanQuery = normalized.valid && normalized.name === 'login' ? normalized.query : {}
      if (to.path !== '/login' || Boolean(to.hash) || !isRawQueryIdentical(to.query, cleanQuery)) {
        return { name: 'login', query: cleanQuery, hash: '', replace: true }
      }
      return true
    }

    // 4. 受保护管理页鉴权
    const requiresAuth = to.matched.some((record) => record.meta.requiresAuth !== false)
    if (!requiresAuth) {
      return true
    }

    const loggedIn = authStore.isLoggedIn || await authStore.checkAuth()
    if (!loggedIn) {
      const safe = resolveSafeLoginRedirect(stripHash(to.fullPath))
      if (safe.valid && safe.fullPath !== '/') {
        return { name: 'login', query: { redirect: safe.fullPath }, replace: true }
      }
      return { name: 'login', replace: true }
    }

    // 5. 应用内导航 fail-closed 白名单约束：剥离非列表页多余参数、列表页未知/敏感参数、非规范路径及非安全 hash（不提前注入 page_size）
    const cleanHash = isSafeHashAnchor(to.hash) ? to.hash : ''
    const hashDirty = to.hash !== cleanHash
    if (to.meta.queryPolicy) {
      const safe = safeTarget(stripHash(to.fullPath), { allowPublicRoutes: false })
      if (safe.valid) {
        if (!isRawQueryIdentical(to.query, safe.query) || hashDirty || to.path !== safe.path) {
          return { name: safe.name, query: safe.query, hash: cleanHash, replace: true }
        }
      } else {
        // fail-closed：绝不对 `!safe.valid`（如大小写 /ACCOUNTS、尾空白等）原样放行，强制按当前策略重写规范路由
        const parsed = parseListQuery(to.meta.queryPolicy, to.query)
        const cleanQuery = serializeListQuery(to.meta.queryPolicy, parsed.state, {
          pageSizeMode: 'preserve-explicit',
          includeExplicitPageSize: parsed.hasExplicitPageSize,
        })
        if (typeof to.name === 'string' && getPageByName(to.name)) {
          return { name: to.name as AppRouteName, query: cleanQuery, hash: cleanHash, replace: true }
        }
        return { name: 'dashboard', query: {}, hash: '', replace: true }
      }
    } else if (typeof to.name === 'string') {
      const canonicalPath = getPageByName(to.name)?.canonicalPath
      if ((canonicalPath && to.path !== canonicalPath) || Object.keys(to.query).length > 0 || hashDirty) {
        return { name: to.name as AppRouteName, query: {}, hash: cleanHash, replace: true }
      }
    }

    return true
  }
}

/**
 * 注册一次性内存跨页交接的路由清理钩子：
 * - 导航被取消、重定向至非目标页或抛出异常时立即焚毁挂起交接，杜绝脏状态跨页残留。
 */
export function attachOpsHandoffCleanupHooks(
  targetRouter: Pick<Router, 'afterEach' | 'onError'>,
): () => void {
  const stopAfterEach = targetRouter.afterEach((to, _from, failure) => {
    if (failure) {
      clearOpsHandoff()
      return
    }
    clearOpsHandoffIfNotTargeting(to.name)
  })
  const stopOnError = targetRouter.onError(() => {
    clearOpsHandoff()
  })
  return () => {
    stopAfterEach()
    stopOnError()
  }
}

const mountBase = readMountBase()

// 构造 History 前先单次同源预清洗（design.md §2.1 / T3）：
// 迁移旧 `#/...` 书签、剥离敏感参数并校验/重建 `history.state`，防止 Vue Router 首次写入污染历史栈。
sanitizeBrowserLocationBeforeRouter(mountBase)

const router = createRouter({
  history: typeof window !== 'undefined'
    ? createWebHistory(mountBase)
    : createMemoryHistory(mountBase),
  routes: buildAppRoutes(),
})

router.beforeEach(createAuthBeforeEachGuard())
attachOpsHandoffCleanupHooks(router)

export default router
