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
import { OverviewPage } from '@/features/overview/OverviewPage'
import { useAuthSession } from '@/hooks/useAuthSession'
import { runWithForcedNavigationBypass } from '@/hooks/useUnsavedGuard'
import {
  buildAccountsSearch,
  resolveConsoleNavDestination,
} from '@/lib/routes'

function OverviewRouteComponent() {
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
      currentPath="/"
      pageTitle="概览"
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
      <OverviewPage
        onDrilldownAccounts={({ channel, status }) => {
          void navigate({
            to: '/accounts',
            search: buildAccountsSearch({
              channel: channel ?? 'all',
              status: status ?? 'all',
            }),
          })
        }}
      />
    </ConsoleShell>
  )
}

export const Route = createFileRoute('/')({
  beforeLoad: async ({ context }) => {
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
      throw redirect({
        to: '/login',
        search: {},
        replace: true,
      })
    }
  },
  component: OverviewRouteComponent,
})
