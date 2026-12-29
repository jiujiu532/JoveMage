import { QueryClient } from '@tanstack/react-query'
import {
  createBrowserHistory,
  createRouter,
  type RouterHistory,
} from '@tanstack/react-router'
import type { ConsoleServices } from '@/contracts/context'
import { getRouterBasePath, sanitizeLocationHref } from '@/lib/routes'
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
  const resolvedHistory = history ?? createBrowserHistory()

  // 挂载路由前执行单次白名单 URL 清洗，杜绝敏感参数残留于地址栏或历史记录
  const initialHref = resolvedHistory.location.href
  const sanitizedInitial = sanitizeLocationHref(initialHref, basepath, {
    normalizeAccountsPageSize: services.auth.getSession().authenticated,
  })
  if (sanitizedInitial !== initialHref) {
    resolvedHistory.replace(sanitizedInitial)
  }

  const router = createRouter({
    routeTree,
    basepath,
    history: resolvedHistory,
    defaultPreload: false,
    context: {
      auth: services.auth,
      queryClient,
    },
  })

  // 导航完成后兜底校验地址栏无非白名单敏感参数残留
  router.subscribe('onResolved', () => {
    const currentHref = resolvedHistory.location.href
    const cleaned = sanitizeLocationHref(currentHref, basepath, {
      normalizeAccountsPageSize: false,
    })
    if (cleaned !== currentHref) {
      resolvedHistory.replace(cleaned, resolvedHistory.location.state)
    }
  })

  return router
}

declare module '@tanstack/react-router' {
  interface Register {
    router: ReturnType<typeof createConsoleRouter>
  }
}
