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
  clearConsoleSessionEphemeralState,
  navigateFromConsoleNav,
} from '@/components/layout/consoleRouteNav'
import {
  ConsoleShell,
  type ConsoleNavPath,
} from '@/components/layout/ConsoleShell'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import { runWithForcedNavigationBypass } from '@/hooks/useUnsavedGuard'
import { publishConsoleHandoff } from '@/lib/consoleHandoff'
import { sanitizeRedirectTarget } from '@/lib/routes'

const LazyBackupsWorkspacePage = React.lazy(() =>
  import('@/features/backups/BackupsWorkspacePage').then((m) => ({
    default: m.BackupsWorkspacePage,
  })),
)

function BackupsRouteComponent() {
  const navigate = useNavigate()
  const router = useRouter()
  const queryClient = useQueryClient()
  const { auth } = useConsoleServices()
  const session = useAuthSession()
  const basePath = (router.basepath || '/').replace(/\/+$/, '') || '/'

  if (!session.authenticated) {
    return null
  }

  const handleNavigate = (to: ConsoleNavPath) => {
    navigateFromConsoleNav(navigate, to)
  }

  const handleJumpToOperation = (operationId: string) => {
    const trimmed = operationId.trim()
    if (!trimmed) return
    const published = publishConsoleHandoff(
      { flowId: 'J14', operationId: trimmed },
      { sessionEpoch: session.sessionEpoch },
    )
    if (!published) {
      toast.error('操作标识格式无效或任务日志页未开放，无法跳转定位。')
      return
    }
    void navigate({ to: '/task-logs', search: {} })
  }

  return (
    <ConsoleShell
      currentPath="/backups"
      pageTitle="备份恢复"
      resolveHref={(to) =>
        basePath === '/' ? to : `${basePath}${to === '/' ? '/' : to}`
      }
      onNavigate={handleNavigate}
      onLogout={async () => {
        const result = await auth.logout()
        if (result.status === 'logged_out') {
          clearConsoleSessionEphemeralState()
          queryClient.clear()
          await runWithForcedNavigationBypass(() =>
            navigate({ to: '/login', search: {}, replace: true }),
          )
        } else if (result.status === 'rejected') {
          toast.error(result.error?.message || '退出登录失败，请稍后重试')
        }
      }}
      onPasswordChanged={() => {
        clearConsoleSessionEphemeralState()
        queryClient.clear()
        void runWithForcedNavigationBypass(() =>
          navigate({ to: '/login', search: {}, replace: true }),
        )
      }}
    >
      <React.Suspense
        fallback={
          <div className="py-12 text-center text-sm text-[var(--muted-foreground)]">
            正在加载备份恢复工作区…
          </div>
        }
      >
        <LazyBackupsWorkspacePage
          onJumpToOperation={handleJumpToOperation}
        />
      </React.Suspense>
    </ConsoleShell>
  )
}

export const Route = createFileRoute('/backups')({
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
  component: BackupsRouteComponent,
})
