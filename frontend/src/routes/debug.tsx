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
import { useAuthSession } from '@/hooks/useAuthSession'
import { runWithForcedNavigationBypass } from '@/hooks/useUnsavedGuard'
import { setOpsHandoff } from '@/lib/opsHandoff'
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

  const inspectingTaskId =
    session.authenticated &&
    inspecting &&
    inspecting.sessionEpoch === session.sessionEpoch
      ? inspecting.taskId
      : null

  if (!session.authenticated) {
    return null
  }

  const handleNavigate = (to: ConsoleNavPath) => {
    navigateFromConsoleNav(navigate, to)
  }

  const handleHandoffToGallery = (taskId: string, imageIndex?: number) => {
    const ok = setOpsHandoff(
      imageIndex !== undefined
        ? { kind: 'gallery_task', taskId, imageIndex }
        : { kind: 'gallery_task', taskId },
      { sessionEpoch: session.sessionEpoch },
    )
    if (ok) {
      setInspecting(null)
      void navigate({ to: '/gallery', search: {} })
    }
  }

  return (
    <ConsoleShell
      currentPath="/debug"
      pageTitle="单图检测"
      resolveHref={(to) =>
        basePath === '/' ? to : `${basePath}${to === '/' ? '/' : to}`
      }
      onNavigate={handleNavigate}
      onLogout={async () => {
        const result = await auth.logout()
        if (result.status === 'logged_out') {
          setInspecting(null)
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
          onOpenTaskDetail={(taskId) =>
            setInspecting({ taskId, sessionEpoch: session.sessionEpoch })
          }
          onNavigateToImageTasks={() => {
            void navigate({ to: '/logs/tasks', search: {} })
          }}
          onOpenTaskInGallery={handleHandoffToGallery}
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
