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
  consumePendingLogsSubTab,
  navigateFromConsoleNav,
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
  parseLogsUrlSearch,
  sanitizeRedirectTarget,
} from '@/lib/routes'

const LazyLogsPage = React.lazy(() =>
  import('@/features/logs/LogsPage').then((m) => ({ default: m.LogsPage })),
)

function LogsRouteComponent() {
  const search = Route.useSearch()
  const navigate = useNavigate()
  const router = useRouter()
  const queryClient = useQueryClient()
  const { auth } = useConsoleServices()
  const session = useAuthSession()
  const basePath = (router.basepath || '/').replace(/\/+$/, '') || '/'
  const [consumedSubTab, setConsumedSubTab] = React.useState<{
    sessionEpoch: number
    subTab: 'system' | 'runtime' | undefined
  } | null>(null)
  const [manualSubTab, setManualSubTab] = React.useState<{
    sessionEpoch: number
    subTab: 'system' | 'runtime'
  } | null>(null)

  // 仅在 session.authenticated === true 后的副作用中安全消费瞬态子页签（兼容 StrictMode 双挂载）
  React.useEffect(() => {
    if (!session.authenticated) {
      return
    }
    let cancelled = false
    const currentEpoch = session.sessionEpoch
    void Promise.resolve().then(() => {
      if (cancelled) return
      const next = consumePendingLogsSubTab(currentEpoch)
      setConsumedSubTab((prev) => {
        if (next) {
          return { sessionEpoch: currentEpoch, subTab: next }
        }
        if (prev && prev.sessionEpoch === currentEpoch) {
          return prev
        }
        return { sessionEpoch: currentEpoch, subTab: undefined }
      })
    })
    return () => {
      cancelled = true
    }
  }, [session.authenticated, session.sessionEpoch])

  const isSubTabResolved =
    session.authenticated &&
    consumedSubTab?.sessionEpoch === session.sessionEpoch

  const activeSubTab: 'system' | 'runtime' =
    manualSubTab?.sessionEpoch === session.sessionEpoch
      ? manualSubTab.subTab
      : isSubTabResolved && consumedSubTab.subTab === 'runtime'
        ? 'runtime'
        : 'system'

  if (!session.authenticated) {
    return null
  }

  const handleNavigate = (to: ConsoleNavPath) => {
    if (to === '/logs' && activeSubTab !== 'system') {
      setManualSubTab({
        sessionEpoch: session.sessionEpoch,
        subTab: 'system',
      })
    }
    navigateFromConsoleNav(navigate, to)
  }

  const handleTabChange = (next: LogsActiveTab) => {
    if (next === activeSubTab) return
    if (next === 'tasks') {
      void navigate({ to: '/logs/tasks', search: {} })
      return
    }
    // 在 /logs 页内切换 系统日志 ↔ 运行日志，绝不修改 URL 参数
    setManualSubTab({
      sessionEpoch: session.sessionEpoch,
      subTab: next,
    })
  }

  return (
    <ConsoleShell
      currentPath="/logs"
      pageTitle={LOG_TAB_PAGE_TITLES[activeSubTab]}
      headerRight={
        <LogsViewTabs value={activeSubTab} onChange={handleTabChange} />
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
            正在加载日志管理模块…
          </div>
        }
      >
        {isSubTabResolved ? (
          <LazyLogsPage
            activeTab={activeSubTab}
            hideInlineTabs
            logsUrlSearch={search}
            onUpdateLogsUrlSearch={(next, options) => {
              void navigate({
                to: '/logs',
                search: next,
                replace: options?.replace ?? false,
              })
            }}
            onNavigateToTasks={() => {
              void navigate({ to: '/logs/tasks', search: {} })
            }}
            onNavigateToLogs={(subTab) => {
              if (subTab === 'system' || subTab === 'runtime') {
                setManualSubTab({
                  sessionEpoch: session.sessionEpoch,
                  subTab,
                })
              }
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
        ) : (
          <div className="py-12 text-center text-sm text-[var(--muted-foreground)]">
            正在加载日志管理模块…
          </div>
        )}
      </React.Suspense>
    </ConsoleShell>
  )
}

export const Route = createFileRoute('/logs')({
  validateSearch: (search) => parseLogsUrlSearch(search),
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
  component: LogsRouteComponent,
})
