import * as React from 'react'
import { useQueryClient } from '@tanstack/react-query'
import {
  createFileRoute,
  redirect,
  useNavigate,
  useRouter,
} from '@tanstack/react-router'
import { toast } from 'sonner'
import { ImageTaskDetailModal } from '@/components/console/ImageTaskDetailModal'
import {
  clearConsoleSessionEphemeralState,
  navigateFromConsoleNav,
} from '@/components/layout/consoleRouteNav'
import {
  ConsoleShell,
  type ConsoleNavPath,
} from '@/components/layout/ConsoleShell'
import { useConsoleServices } from '@/contracts/context'
import type { DebugCenterPageHandle } from '@/features/diagnostics/DebugCenterPage'
import {
  DebugViewTabs,
  type DebugActiveTab,
} from '@/features/diagnostics/DebugViewTabs'
import { DEBUG_TAB_PAGE_TITLES } from '@/features/diagnostics/diagnosticsHelpers'
import { useAuthSession } from '@/hooks/useAuthSession'
import { runWithForcedNavigationBypass } from '@/hooks/useUnsavedGuard'
import {
  publishConsoleHandoff,
  saveConsoleReturnSnapshot,
} from '@/lib/consoleHandoff'
import { sanitizeRedirectTarget } from '@/lib/routes'

const LazyDebugCenterPage = React.lazy(() =>
  import('@/features/diagnostics/DebugCenterPage').then((m) => ({
    default: m.DebugCenterPage,
  })),
)

function DebugRouteComponent() {
  const navigate = useNavigate()
  const router = useRouter()
  const queryClient = useQueryClient()
  const { auth } = useConsoleServices()
  const session = useAuthSession()
  const basePath = (router.basepath || '/').replace(/\/+$/, '') || '/'
  const debugPageRef = React.useRef<DebugCenterPageHandle | null>(null)
  const [inspecting, setInspecting] = React.useState<{
    taskId: string
    sessionEpoch: number
  } | null>(null)
  const [tabState, setTabState] = React.useState<{
    tab: DebugActiveTab
    sessionEpoch: number
  } | null>(null)
  const [pendingCountState, setPendingCountState] = React.useState<{
    count: number | null
    sessionEpoch: number
  } | null>(null)

  const activeTab: DebugActiveTab =
    tabState?.sessionEpoch === session.sessionEpoch ? tabState.tab : 'diagnose'

  const pendingCount: number | null =
    pendingCountState?.sessionEpoch === session.sessionEpoch
      ? pendingCountState.count
      : null

  const inspectingTaskId =
    session.authenticated &&
    inspecting &&
    inspecting.sessionEpoch === session.sessionEpoch
      ? inspecting.taskId
      : null

  const handleTabChange = React.useCallback(
    (next: DebugActiveTab) => {
      setTabState({ tab: next, sessionEpoch: session.sessionEpoch })
    },
    [session.sessionEpoch],
  )

  const handlePendingCountChange = React.useCallback(
    (count: number | null) => {
      setPendingCountState({ count, sessionEpoch: session.sessionEpoch })
    },
    [session.sessionEpoch],
  )

  if (!session.authenticated) {
    return null
  }

  const handleNavigate = (to: ConsoleNavPath) => {
    if (to === '/debug' && activeTab !== 'diagnose') {
      setTabState({ tab: 'diagnose', sessionEpoch: session.sessionEpoch })
    }
    navigateFromConsoleNav(navigate, to)
  }

  const handleHandoffToGallery = (taskId: string, imageIndex?: number) => {
    const canvas = document.querySelector<HTMLElement>(
      '[data-slot="app-canvas"]',
    )
    saveConsoleReturnSnapshot(
      '/debug',
      {
        filters: { tab: activeTab },
        scrollTop: canvas?.scrollTop ?? 0,
        scrollContainerSelector: '[data-slot="app-canvas"]',
      },
      { sessionEpoch: session.sessionEpoch },
    )
    const published = publishConsoleHandoff(
      imageIndex !== undefined
        ? { flowId: 'J11', taskId, imageIndex }
        : { flowId: 'J11', taskId },
      { sessionEpoch: session.sessionEpoch },
    )
    if (published) {
      setInspecting(null)
      void navigate({ to: '/gallery', search: {} })
    }
  }

  return (
    <ConsoleShell
      currentPath="/debug"
      pageTitle={DEBUG_TAB_PAGE_TITLES[activeTab]}
      headerRight={
        <DebugViewTabs
          value={activeTab}
          pendingCount={pendingCount}
          onChange={handleTabChange}
        />
      }
      resolveHref={(to) =>
        basePath === '/' ? to : `${basePath}${to === '/' ? '/' : to}`
      }
      onNavigate={handleNavigate}
      onLogout={async () => {
        const result = await auth.logout()
        if (result.status === 'logged_out') {
          setInspecting(null)
          setTabState(null)
          setPendingCountState(null)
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
        setInspecting(null)
        setTabState(null)
        setPendingCountState(null)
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
            正在加载单图检测模块…
          </div>
        }
      >
        <LazyDebugCenterPage
          ref={debugPageRef}
          activeTab={activeTab}
          onTabChange={handleTabChange}
          onPendingCountChange={handlePendingCountChange}
          hideInlineTabs
          onOpenTaskDetail={(taskId) =>
            setInspecting({ taskId, sessionEpoch: session.sessionEpoch })
          }
          onNavigateToImageTasks={() => {
            void navigate({ to: '/logs', search: { operation: 'image' } })
          }}
          onOpenTaskInGallery={handleHandoffToGallery}
          onViewResolutionHistory={() => {
            void navigate({ to: '/task-logs', search: {} })
          }}
        />
      </React.Suspense>

      <ImageTaskDetailModal
        open={inspectingTaskId !== null}
        taskId={inspectingTaskId}
        onOpenChange={(nextOpen) => {
          if (!nextOpen) setInspecting(null)
        }}
        onOpenInGallery={handleHandoffToGallery}
        onOpenInPendingVerification={(taskId) => {
          setInspecting(null)
          debugPageRef.current?.focusPendingTask(taskId)
        }}
      />
    </ConsoleShell>
  )
}

export const Route = createFileRoute('/debug')({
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
      // 调试路由严禁携带任何查询参数，经白名单清洗后固定保留 /debug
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
  component: DebugRouteComponent,
})
