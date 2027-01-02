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
import { useIsMobileViewport } from '@/hooks/useMediaQuery'
import { runWithForcedNavigationBypass } from '@/hooks/useUnsavedGuard'
import {
  publishConsoleHandoff,
  saveConsoleReturnSnapshot,
} from '@/lib/consoleHandoff'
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
  const isMobile = useIsMobileViewport()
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
            const scrollContainerSelector = isMobile
              ? '[data-slot="app-canvas"]'
              : '[data-slot="table-scroll"]'
            const scrollEl = document.querySelector<HTMLElement>(
              scrollContainerSelector,
            )
            saveConsoleReturnSnapshot(
              '/gallery',
              {
                filters: {
                  ...(search.channel ? { channel: search.channel } : {}),
                  ...(search.start_date
                    ? { start_date: search.start_date }
                    : {}),
                  ...(search.end_date ? { end_date: search.end_date } : {}),
                },
                page: search.page,
                pageSize: search.page_size,
                scrollTop: scrollEl?.scrollTop ?? 0,
                scrollContainerSelector,
              },
              { sessionEpoch: session.sessionEpoch },
            )
            const published = publishConsoleHandoff(
              { flowId: 'J12', taskId },
              { sessionEpoch: session.sessionEpoch },
            )
            if (published) {
              void navigate({ to: '/debug' })
            }
          }}
          onViewImageSource={() => {
            void navigate({ to: '/logs', search: {} })
          }}
          onOpenStorage={() => {
            void navigate({ to: '/storage' })
          }}
          onInspectStorageSync={() => {
            void navigate({ to: '/storage/sync', search: {} })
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
