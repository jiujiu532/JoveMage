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
  parseKeysSearch,
  resolveConsoleNavDestination,
  sanitizeRedirectTarget,
} from '@/lib/routes'

const LazyKeysPage = React.lazy(() =>
  import('@/features/keys/KeysPage').then((m) => ({ default: m.KeysPage })),
)

function KeysRouteComponent() {
  const search = Route.useSearch()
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
      currentPath="/keys"
      pageTitle="API 密钥"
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
            正在加载 API 密钥模块…
          </div>
        }
      >
        <LazyKeysPage
          urlSearch={search}
          onUpdateUrlSearch={(next, options) =>
            navigate({
              to: '/keys',
              search: next,
              replace: options?.replace ?? false,
            })
          }
        />
      </React.Suspense>
    </ConsoleShell>
  )
}

export const Route = createFileRoute('/keys')({
  validateSearch: (search) => parseKeysSearch(search),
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
      const rawTarget = `${location.pathname}${location.searchStr || ''}`
      const safeTarget = sanitizeRedirectTarget(rawTarget, context.basepath)
      throw redirect({
        to: '/login',
        search: safeTarget === '/' ? {} : { redirect: safeTarget },
        replace: true,
      })
    }
  },
  component: KeysRouteComponent,
})
