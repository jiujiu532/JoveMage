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
import {
  parseStorageSyncUrlSearch,
  sanitizeRedirectTarget,
} from '@/lib/routes'

const LazyStorageSyncPage = React.lazy(() =>
  import('@/features/storage/StorageSyncPage').then((m) => ({
    default: m.StorageSyncPage,
  })),
)

function StorageSyncRouteComponent() {
  const search = Route.useSearch()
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
    if (next === 'sync') return
    if (next === 'nodes') {
      void navigate({ to: '/storage' })
      return
    }
    void navigate({ to: '/storage/maintenance' })
  }

  return (
    <ConsoleShell
      currentPath="/storage/sync"
      pageTitle="同步队列"
      headerRight={
        <StorageSubNavTabs value="sync" onChange={handleSwitchTab} />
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
            正在加载同步队列模块…
          </div>
        }
      >
        <LazyStorageSyncPage
          urlSearch={search}
          onUpdateUrlSearch={(next, options) => {
            void navigate({
              to: '/storage/sync',
              search: next,
              replace: options?.replace ?? false,
            })
          }}
          onReturnToGallery={() =>
            void navigate({ to: '/gallery', search: {} })
          }
          onOpenOperationInTaskLogs={() =>
            void navigate({ to: '/task-logs', search: {} })
          }
          onNavigateToNodes={() => void navigate({ to: '/storage' })}
        />
      </React.Suspense>
    </ConsoleShell>
  )
}

export const Route = createFileRoute('/storage_/sync')({
  validateSearch: (search) => parseStorageSyncUrlSearch(search),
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
  component: StorageSyncRouteComponent,
})
