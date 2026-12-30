import { QueryClient } from '@tanstack/react-query'
import {
  createBrowserHistory,
  createRouter,
  type RouterHistory,
} from '@tanstack/react-router'
import {
  clearConsoleSessionEphemeralState,
  clearPendingLogsSubTabIfNotTargeting,
  setPendingLogsSubTabSessionEpochReader,
} from '@/components/layout/consoleRouteNav'
import type { ConsoleServices } from '@/contracts/context'
import { runWithForcedNavigationBypass } from '@/hooks/useUnsavedGuard'
import {
  clearOpsHandoffIfNotTargeting,
  setOpsHandoffSessionEpochReader,
} from '@/lib/opsHandoff'
import {
  computeInitialSanitizedLocation,
  getRouterBasePath,
  sanitizeBrowserLocationBeforeRouter,
  sanitizeLocationHref,
  sanitizeRedirectTarget,
} from '@/lib/routes'
import { routeTree } from './routeTree.gen'

export function createConsoleQueryClient(): QueryClient {
  return new QueryClient({
    defaultOptions: {
      queries: {
        retry: false,
        refetchOnWindowFocus: false,
      },
    },
  })
}

export function createConsoleRouter(
  services: ConsoleServices,
  queryClient: QueryClient,
  basepath = getRouterBasePath(),
  history?: RouterHistory,
) {
  setOpsHandoffSessionEpochReader(() => services.auth.getSession().sessionEpoch)
  setPendingLogsSubTabSessionEpochReader(
    () => services.auth.getSession().sessionEpoch,
  )

  const normalizeAccountsPageSize = services.auth.getSession().authenticated

  let resolvedHistory: RouterHistory
  if (history) {
    // 内存历史（单测/集成测试）：挂载路由器前执行旧 Hash 迁移、白名单清洗与 history.state 防污染
    const loc = history.location
    const sanitized = computeInitialSanitizedLocation({
      pathname: loc.pathname,
      search: loc.search,
      hash: loc.hash,
      historyState: loc.state,
      mountBase: basepath,
      normalizeAccountsPageSize,
    })
    if (sanitized.needsReplace) {
      history.replace(
        sanitized.targetUrl,
        (sanitized.sanitizedState ?? undefined) as
          | Record<string, unknown>
          | undefined,
      )
    }
    resolvedHistory = history
  } else {
    // 浏览器真实历史：在 createBrowserHistory() 读取前完成单次 replaceState，不复制不可信目标到 history.state
    sanitizeBrowserLocationBeforeRouter(basepath, {
      normalizeAccountsPageSize,
    })
    resolvedHistory = createBrowserHistory()
  }

  const router = createRouter({
    routeTree,
    basepath,
    history: resolvedHistory,
    defaultPreload: false,
    context: {
      auth: services.auth,
      queryClient,
      basepath,
    },
  })

  // 注册同代次受保护请求 401 单次合流跳转回调：仅携带经白名单清洗的受控业务目标，并强制绕过未保存草稿守卫
  services.auth.setUnauthorizedRedirectHandler?.(() => {
    clearConsoleSessionEphemeralState()
    const loc = router.state.location
    const pathname = loc.pathname.replace(/\/+$/, '') || '/'
    if (pathname === '/login' || pathname === '/setup') {
      return
    }
    const rawTarget = `${pathname}${loc.searchStr || ''}`
    const safeTarget = sanitizeRedirectTarget(rawTarget, basepath)
    void runWithForcedNavigationBypass(() =>
      router.navigate({
        to: '/login',
        search: safeTarget === '/' ? {} : { redirect: safeTarget },
        replace: true,
      }),
    )
  })

  // 导航开始若目标路径非当前跨页交接目标，立即清除陈旧交接与非 /logs 瞬态页签
  router.subscribe('onBeforeNavigate', (event) => {
    const targetPathname =
      event.toLocation?.pathname?.replace(/\/+$/, '') || '/'
    clearOpsHandoffIfNotTargeting(targetPathname)
    clearPendingLogsSubTabIfNotTargeting(targetPathname)
  })

  // 导航完成后兜底校验地址栏无非白名单敏感参数残留，并清理非目标路由上的跨页交接与瞬态页签
  router.subscribe('onResolved', (event) => {
    const resolvedPathname =
      event.toLocation?.pathname?.replace(/\/+$/, '') || '/'
    clearOpsHandoffIfNotTargeting(resolvedPathname)
    clearPendingLogsSubTabIfNotTargeting(resolvedPathname)

    const currentHref = resolvedHistory.location.href
    const cleaned = sanitizeLocationHref(currentHref, basepath, {
      normalizeAccountsPageSize: false,
    })
    if (cleaned !== currentHref) {
      resolvedHistory.replace(cleaned)
    }
  })

  return router
}

declare module '@tanstack/react-router' {
  interface Register {
    router: ReturnType<typeof createConsoleRouter>
  }
}
