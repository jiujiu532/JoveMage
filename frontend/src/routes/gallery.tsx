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
import { setOpsHandoff } from '@/lib/opsHandoff'
import {
  parseGalleryUrlSearch,
  sanitizeRedirectTarget,
} from '@/lib/routes'

const LazyGalleryPage = React.lazy(() =>
  import('@/features/gallery/GalleryPage').then((m) => ({
    default: m.GalleryPage,
  })),
)

function GalleryRouteComponent() {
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

  return (
    <ConsoleShell
      currentPath="/gallery"
      pageTitle="图片管理"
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
            正在加载图片管理模块…
          </div>
        }
      >
        <LazyGalleryPage
          urlSearch={search}
          onUpdateUrlSearch={(next, options) => {
            void navigate({
              to: '/gallery',
              search: next,
              replace: options?.replace ?? false,
            })
          }}
          onOpenTaskInPending={(taskId) => {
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

export const Route = createFileRoute('/gallery')({
  validateSearch: (search) => parseGalleryUrlSearch(search),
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
  component: GalleryRouteComponent,
})
