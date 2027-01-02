import * as React from 'react'
import { useQueryClient } from '@tanstack/react-query'
import {
  Outlet,
  createFileRoute,
  redirect,
  useNavigate,
  useRouter,
  useRouterState,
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
import { SettingsConfigDomainProvider } from '@/features/settings/SettingsConfigDomainContext'
import {
  resolveSettingsPageTitle,
  resolveSettingsSubRoutePath,
  resolveSettingsTopTab,
  type SettingsTopTabId,
} from '@/features/settings/settingsHelpers'
import { SettingsSubNavTabs } from '@/features/settings/SettingsSubNavTabs'
import { useAuthSession } from '@/hooks/useAuthSession'
import { runWithForcedNavigationBypass } from '@/hooks/useUnsavedGuard'
import { sanitizeRedirectTarget } from '@/lib/routes'

function SettingsLayoutRouteComponent() {
  const navigate = useNavigate()
  const router = useRouter()
  const queryClient = useQueryClient()
  const { auth } = useConsoleServices()
  const session = useAuthSession()
  const basePath = (router.basepath || '/').replace(/\/+$/, '') || '/'
  const pathname = useRouterState({
    select: (state) => state.location.pathname.replace(/\/+$/, '') || '/',
  })

  if (!session.authenticated) {
    return null
  }

  const activeSubPath = resolveSettingsSubRoutePath(pathname)
  const activeTopTab = resolveSettingsTopTab(activeSubPath)
  const pageTitle = resolveSettingsPageTitle(activeSubPath)

  const handleNavigate = (to: ConsoleNavPath) => {
    navigateFromConsoleNav(navigate, to)
  }

  const handleSwitchTopTab = (next: SettingsTopTabId) => {
    if (next === activeTopTab) return
    switch (next) {
      case 'basic':
        void navigate({ to: '/settings/basic' })
        return
      case 'channels':
        void navigate({ to: '/settings/channels/chatgpt' })
        return
      case 'api-docs':
        void navigate({ to: '/settings/api-docs' })
        return
      case 'image-errors':
        void navigate({ to: '/settings/image-errors' })
        return
      case 'security':
        void navigate({ to: '/settings/security' })
        return
    }
  }

  return (
    <ConsoleShell
      currentPath={activeSubPath}
      pageTitle={pageTitle}
      headerRight={
        <SettingsSubNavTabs
          value={activeTopTab}
          onChange={handleSwitchTopTab}
        />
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
      <SettingsConfigDomainProvider activeSubPath={activeSubPath}>
        <React.Suspense
          fallback={
            <div className="py-12 text-center text-sm text-[var(--muted-foreground)]">
              正在加载系统设置模块…
            </div>
          }
        >
          <Outlet />
        </React.Suspense>
      </SettingsConfigDomainProvider>
    </ConsoleShell>
  )
}

export const Route = createFileRoute('/settings')({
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
      const safe = sanitizeRedirectTarget(location.pathname, context.basepath)
      throw redirect({
        to: '/login',
        search: safe === '/' ? {} : { redirect: safe },
        replace: true,
      })
    }
  },
  component: SettingsLayoutRouteComponent,
})
