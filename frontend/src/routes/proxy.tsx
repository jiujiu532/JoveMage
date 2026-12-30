import * as React from 'react'
import { useQueryClient } from '@tanstack/react-query'
import {
  createFileRoute,
  redirect,
  useNavigate,
  useRouter,
} from '@tanstack/react-router'
import { toast } from 'sonner'
import {
  ConsoleShell,
  type ConsoleNavPath,
} from '@/components/layout/ConsoleShell'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import { runWithForcedNavigationBypass } from '@/hooks/useUnsavedGuard'
import {
  resolveConsoleNavDestination,
  sanitizeRedirectTarget,
} from '@/lib/routes'

const LazyProxyPage = React.lazy(() =>
  import('@/features/proxy/ProxyPage').then((m) => ({ default: m.ProxyPage })),
)

function ProxyRouteComponent() {
  const navigate = useNavigate()
  const router = useRouter()
  const queryClient = useQueryClient()
  const { auth } = useConsoleServices()
  const session = useAuthSession()
  const basePath = (router.basepath || '/').replace(/\/+$/, '') || '/'

  // 身份失效或切换期间立即冻结受保护视图，阻断旧数据渲染与残余请求
  if (!session.authenticated) {
    return null
  }

  const handleNavigate = (to: ConsoleNavPath) => {
    const dest = resolveConsoleNavDestination(to)
    switch (dest.to) {
      case '/monitor':
        void navigate({ to: '/monitor' })
        break
      case '/accounts':
        void navigate({ to: '/accounts', search: dest.search })
        break
      case '/keys':
        void navigate({ to: '/keys', search: dest.search })
        break
      case '/proxy':
        void navigate({ to: '/proxy' })
        break
      default:
        void navigate({ to: '/' })
        break
    }
  }

  return (
    <ConsoleShell
      currentPath="/proxy"
      pageTitle="代理管理"
      resolveHref={(to) =>
        basePath === '/' ? to : `${basePath}${to === '/' ? '/' : to}`
      }
      onNavigate={handleNavigate}
      onLogout={async () => {
        const result = await auth.logout()
        if (result.status === 'logged_out') {
          queryClient.clear()
          await runWithForcedNavigationBypass(() =>
            navigate({ to: '/login', search: {}, replace: true }),
          )
        } else if (result.status === 'rejected') {
          toast.error(result.error?.message || '退出登录失败，请稍后重试')
        }
      }}
      onPasswordChanged={() => {
        queryClient.clear()
        void runWithForcedNavigationBypass(() =>
          navigate({ to: '/login', search: {}, replace: true }),
        )
      }}
    >
      <React.Suspense
        fallback={
          <div className="py-12 text-center text-sm text-[var(--muted-foreground)]">
            正在加载代理管理模块…
          </div>
        }
      >
        <LazyProxyPage />
      </React.Suspense>
    </ConsoleShell>
  )
}

export const Route = createFileRoute('/proxy')({
  validateSearch: () => ({}) as Record<string, never>,
  beforeLoad: async ({ context, location }) => {
    const session = await context.auth.initialize()
    if (session.phase === 'error' || session.phase === 'session_uncertain') {
      return
    }
    if (
      session.phase === 'setup_required' ||
      session.phase === 'setup_interrupted'
    ) {
      throw redirect({ to: '/setup', replace: true })
    }
    if (!session.authenticated) {
      // 代理路由严禁携带任何查询参数，经白名单清洗后固定保留 /proxy
      const safeTarget = sanitizeRedirectTarget(
        location.pathname,
        context.basepath,
      )
      throw redirect({
        to: '/login',
        search: safeTarget === '/' ? {} : { redirect: safeTarget },
        replace: true,
      })
    }
  },
  component: ProxyRouteComponent,
})
