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
  setPendingLogsSubTab,
} from '@/components/layout/consoleRouteNav'
import {
  ConsoleShell,
  type ConsoleNavPath,
} from '@/components/layout/ConsoleShell'
import { useConsoleServices } from '@/contracts/context'
import { LOG_TAB_PAGE_TITLES, type LogsActiveTab } from '@/features/logs/logsTabs'
import { LogsViewTabs } from '@/features/logs/LogsViewTabs'
import { useAuthSession } from '@/hooks/useAuthSession'
import { runWithForcedNavigationBypass } from '@/hooks/useUnsavedGuard'
import { setOpsHandoff } from '@/lib/opsHandoff'
import {
  parseImageTasksUrlSearch,
  sanitizeRedirectTarget,
} from '@/lib/routes'

const LazyLogsPage = React.lazy(() =>
  import('@/features/logs/LogsPage').then((m) => ({ default: m.LogsPage })),
)

function ImageTasksRouteComponent() {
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

  const handleTabChange = (next: LogsActiveTab) => {
    if (next === 'tasks') return
    setPendingLogsSubTab(next, session.sessionEpoch)
    void navigate({ to: '/logs', search: {} })
  }

  return (
    <ConsoleShell
      currentPath="/logs/tasks"
      pageTitle={LOG_TAB_PAGE_TITLES.tasks}
      headerRight={
        <LogsViewTabs value="tasks" onChange={handleTabChange} />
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
            正在加载图片任务模块…
          </div>
        }
      >
        <LazyLogsPage
          activeTab="tasks"
          hideInlineTabs
          tasksUrlSearch={search}
          onUpdateTasksUrlSearch={(next, options) => {
            void navigate({
              to: '/logs/tasks',
              search: next,
              replace: options?.replace ?? false,
            })
          }}
          onNavigateToTasks={() => {
            // 已在 /logs/tasks 路由
          }}
          onNavigateToLogs={(subTab) => {
            setPendingLogsSubTab(
              subTab === 'runtime' ? 'runtime' : 'system',
              session.sessionEpoch,
            )
            void navigate({ to: '/logs', search: {} })
          }}
          onHandoffToGallery={(taskId, imageIndex) => {
            const ok = setOpsHandoff(
              imageIndex !== undefined
                ? { kind: 'gallery_task', taskId, imageIndex }
                : { kind: 'gallery_task', taskId },
              { sessionEpoch: session.sessionEpoch },
            )
            if (ok) {
              void navigate({ to: '/gallery', search: {} })
            }
          }}
          onHandoffToDebugPending={(taskId) => {
            const ok = setOpsHandoff(
              { kind: 'pending_task', taskId },
              { sessionEpoch: session.sessionEpoch },
            )
            if (ok) {
              void navigate({ to: '/debug' })
            }
          }}
        />
      </React.Suspense>
    </ConsoleShell>
  )
}

export const Route = createFileRoute('/logs_/tasks')({
  validateSearch: (search) => parseImageTasksUrlSearch(search),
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
  component: ImageTasksRouteComponent,
})
