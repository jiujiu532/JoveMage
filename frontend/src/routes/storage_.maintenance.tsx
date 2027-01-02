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
import { StorageSubNavTabs } from '@/features/storage/StorageSubNavTabs'
import type { StorageActiveTab } from '@/features/storage/storageHelpers'
import { useAuthSession } from '@/hooks/useAuthSession'
import { runWithForcedNavigationBypass } from '@/hooks/useUnsavedGuard'
import { sanitizeRedirectTarget } from '@/lib/routes'

const LazyStorageMaintenancePage = React.lazy(() =>
  import('@/features/storage/StorageMaintenancePage').then((m) => ({
    default: m.StorageMaintenancePage,
  })),
)

function StorageMaintenanceRouteComponent() {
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

  const handleSwitchTab = (next: StorageActiveTab) => {
    if (next === 'maintenance') return
    if (next === 'nodes') {
      void navigate({ to: '/storage' })
      return
    }
    void navigate({ to: '/storage/sync', search: {} })
  }

  return (
    <ConsoleShell
      currentPath="/storage/maintenance"
      pageTitle="清理与核验"
      headerRight={
        <StorageSubNavTabs value="maintenance" onChange={handleSwitchTab} />
      }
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
            正在加载清理与核验模块…
          </div>
        }
      >
        <LazyStorageMaintenancePage
          onNavigateToNodes={() => void navigate({ to: '/storage' })}
          onNavigateToTaskLogs={() =>
            void navigate({ to: '/task-logs', search: {} })
          }
        />
      </React.Suspense>
    </ConsoleShell>
  )
}

export const Route = createFileRoute('/storage_/maintenance')({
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
  component: StorageMaintenanceRouteComponent,
})
