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
import type { CallsReturnSourcePath } from '@/features/logs/CallsPage'
import { useAuthSession } from '@/hooks/useAuthSession'
import { useIsMobileViewport } from '@/hooks/useMediaQuery'
import { runWithForcedNavigationBypass } from '@/hooks/useUnsavedGuard'
import {
  publishConsoleHandoff,
  saveConsoleReturnSnapshot,
} from '@/lib/consoleHandoff'
import {
  parseCallsUrlSearch,
  sanitizeRedirectTarget,
} from '@/lib/routes'

const LazyCallsPage = React.lazy(() =>
  import('@/features/logs/CallsPage').then((m) => ({ default: m.CallsPage })),
)

function CallsRouteComponent() {
  const search = Route.useSearch()
  const navigate = useNavigate()
  const router = useRouter()
  const queryClient = useQueryClient()
  const { auth } = useConsoleServices()
  const session = useAuthSession()
  const isMobile = useIsMobileViewport()
  const basePath = (router.basepath || '/').replace(/\/+$/, '') || '/'

  // 消费并丢弃已失效的旧运行日志瞬态子页签偏好，确保 /logs 始终落于「调用日志」
  React.useEffect(() => {
    if (!session.authenticated) return
    consumePendingLogsSubTab(session.sessionEpoch)
  }, [session.authenticated, session.sessionEpoch])

  if (!session.authenticated) {
    return null
  }

  const handleNavigate = (to: ConsoleNavPath) => {
    navigateFromConsoleNav(navigate, to)
  }

  const handleNavigateBackToSource = (sourcePath: CallsReturnSourcePath) => {
    navigateFromConsoleNav(navigate, sourcePath)
  }

  const saveCurrentReturnSnapshot = (focusCallId?: string) => {
    const scrollContainerSelector = isMobile
      ? '[data-slot="app-canvas"]'
      : '[data-slot="table-scroll"]'
    const scrollEl = document.querySelector<HTMLElement>(
      scrollContainerSelector,
    )
    saveConsoleReturnSnapshot(
      '/logs',
      {
        filters: {
          ...(search.operation ? { operation: search.operation } : {}),
          ...(search.channel ? { channel: search.channel } : {}),
          ...(search.line ? { line: search.line } : {}),
          ...(search.status ? { status: search.status } : {}),
          ...(search.http_status !== undefined
            ? { http_status: search.http_status }
            : {}),
          ...(search.min_duration_ms !== undefined
            ? { min_duration_ms: search.min_duration_ms }
            : {}),
          ...(search.start_date ? { start_date: search.start_date } : {}),
          ...(search.end_date ? { end_date: search.end_date } : {}),
        },
        page: search.page,
        pageSize: search.page_size,
        scrollTop: scrollEl?.scrollTop ?? 0,
        scrollContainerSelector,
        ...(focusCallId
          ? { focusTargetId: `call-detail-trigger:${focusCallId}` }
          : {}),
      },
      { sessionEpoch: session.sessionEpoch },
    )
  }

  return (
    <ConsoleShell
      currentPath="/logs"
      pageTitle="调用日志"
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
            正在加载调用日志模块…
          </div>
        }
      >
        <LazyCallsPage
          urlSearch={search}
          onUpdateUrlSearch={(next, options) => {
            void navigate({
              to: '/logs',
              search: next,
              replace: options?.replace ?? false,
            })
          }}
          onHandoffToGallery={(taskId, imageIndex, focusCallId) => {
            saveCurrentReturnSnapshot(focusCallId)
            const published = publishConsoleHandoff(
              imageIndex !== undefined
                ? { flowId: 'J11', taskId, imageIndex }
                : { flowId: 'J11', taskId },
              { sessionEpoch: session.sessionEpoch },
            )
            if (published) {
              void navigate({ to: '/gallery', search: {} })
            }
          }}
          onHandoffToDebugPending={(taskId, focusCallId) => {
            saveCurrentReturnSnapshot(focusCallId)
            const published = publishConsoleHandoff(
              { flowId: 'J12', taskId },
              { sessionEpoch: session.sessionEpoch },
            )
            if (published) {
              void navigate({ to: '/debug' })
            }
          }}
          onNavigateBackToSource={handleNavigateBackToSource}
        />
      </React.Suspense>
    </ConsoleShell>
  )
}

export const Route = createFileRoute('/logs')({
  validateSearch: (search) => parseCallsUrlSearch(search),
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
  component: CallsRouteComponent,
})
