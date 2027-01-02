import { useEffect, useState } from 'react'
import type { QueryClient } from '@tanstack/react-query'
import {
  Navigate,
  Outlet,
  createRootRouteWithContext,
  redirect,
  useNavigate,
  useRouter,
  useRouterState,
} from '@tanstack/react-router'
import { Toaster } from '@/components/ui/sonner'
import type { ConsoleAuthService } from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import {
  AuthBootCheckingView,
  AuthBootErrorView,
  SessionUncertainView,
} from '@/features/auth/AuthGateViews'
import { useAuthSession } from '@/hooks/useAuthSession'
import { runWithForcedNavigationBypass } from '@/hooks/useUnsavedGuard'
import {
  clearConsoleSessionEphemeralState,
  navigateToTrustedDestination,
  setLegacyTasksRedirectNotice,
  throwTrustedRedirect,
} from '@/components/layout/consoleRouteNav'
import { resolveRegistryPath } from '@/lib/navRegistry'
import {
  resolveTrustedRouterTarget,
  safeTarget,
  sanitizeRedirectTarget,
} from '@/lib/routes'

export interface ConsoleRouterContext {
  auth: ConsoleAuthService
  queryClient: QueryClient
  basepath?: string
}

function RootLayout() {
  const { auth } = useConsoleServices()
  const session = useAuthSession()
  const navigate = useNavigate()
  const router = useRouter()
  const pathname = useRouterState({
    select: (state) => state.location.pathname.replace(/\/+$/, '') || '/',
  })
  const isRouteTransitioning = useRouterState({
    select: (state) => state.status === 'pending' || state.isLoading,
  })
  const [retryingBoot, setRetryingBoot] = useState(false)
  const [recheckingSession, setRecheckingSession] = useState(false)

  // 运行期若检测到实例进入首装态/中断态或未认证滞留在受保护路径，兜底收敛路由防白屏
  useEffect(() => {
    if (isRouteTransitioning || retryingBoot || recheckingSession) return
    if (
      (session.phase === 'setup_required' ||
        session.phase === 'setup_interrupted') &&
      pathname !== '/setup'
    ) {
      clearConsoleSessionEphemeralState()
      void runWithForcedNavigationBypass(() =>
        navigate({ to: '/setup', replace: true }),
      )
      return
    }
    if (
      session.phase === 'unauthenticated' &&
      pathname !== '/login' &&
      pathname !== '/setup'
    ) {
      clearConsoleSessionEphemeralState()
      void runWithForcedNavigationBypass(() =>
        navigate({ to: '/login', search: {}, replace: true }),
      )
    }
  }, [
    session.phase,
    pathname,
    isRouteTransitioning,
    retryingBoot,
    recheckingSession,
    navigate,
  ])

  const handleRetryBoot = async () => {
    if (retryingBoot) return
    const basePath = router.basepath || '/'
    const initialPathname =
      router.state.location.pathname.replace(/\/+$/, '') || '/'
    const initialSearchStr = router.state.location.searchStr || ''
    setRetryingBoot(true)
    try {
      const next = await auth.initialize({ force: true })
      if (
        next.phase === 'setup_required' ||
        next.phase === 'setup_interrupted'
      ) {
        await runWithForcedNavigationBypass(() =>
          navigate({ to: '/setup', replace: true }),
        )
      } else if (
        next.phase === 'unauthenticated' &&
        initialPathname !== '/login'
      ) {
        const rawTarget = `${initialPathname}${initialSearchStr}`
        const safeTarget = sanitizeRedirectTarget(rawTarget, basePath)
        await runWithForcedNavigationBypass(() =>
          navigate({
            to: '/login',
            search: safeTarget === '/' ? {} : { redirect: safeTarget },
            replace: true,
          }),
        )
      } else if (
        next.phase === 'authenticated' &&
        (initialPathname === '/login' || initialPathname === '/setup')
      ) {
        if (initialPathname === '/login') {
          const searchParams = new URLSearchParams(initialSearchStr)
          const dest = resolveTrustedRouterTarget(
            searchParams.get('redirect'),
            basePath,
          )
          await navigateToTrustedDestination(navigate, dest, true)
          return
        }
        await navigate({ to: '/', replace: true })
      }
    } finally {
      setRetryingBoot(false)
    }
  }

  const handleRecheckSession = async () => {
    if (recheckingSession) return
    setRecheckingSession(true)
    try {
      const next = await auth.recheckSession()
      if (
        next.phase === 'setup_required' ||
        next.phase === 'setup_interrupted'
      ) {
        await runWithForcedNavigationBypass(() =>
          navigate({ to: '/setup', replace: true }),
        )
      } else if (next.phase === 'unauthenticated') {
        await runWithForcedNavigationBypass(() =>
          navigate({ to: '/login', search: {}, replace: true }),
        )
      }
    } finally {
      setRecheckingSession(false)
    }
  }

  let content: React.ReactNode
  if (session.phase === 'idle' || session.phase === 'checking') {
    content = <AuthBootCheckingView />
  } else if (session.phase === 'error') {
    content = (
      <AuthBootErrorView
        error={session.bootError}
        isRetrying={retryingBoot}
        onRetry={() => void handleRetryBoot()}
      />
    )
  } else if (session.phase === 'session_uncertain') {
    content = (
      <SessionUncertainView
        reason={session.uncertainReason}
        isRechecking={recheckingSession}
        onRecheck={() => void handleRecheckSession()}
      />
    )
  } else {
    content = <Outlet />
  }

  return (
    <>
      {content}
      <Toaster />
    </>
  )
}

function NotFoundRedirect() {
  const session = useAuthSession()
  if (
    session.phase === 'setup_required' ||
    session.phase === 'setup_interrupted'
  ) {
    return <Navigate to="/setup" replace />
  }
  if (session.authenticated) {
    return <Navigate to="/" replace />
  }
  return <Navigate to="/login" search={{}} replace />
}

export const Route = createRootRouteWithContext<ConsoleRouterContext>()({
  component: RootLayout,
  notFoundComponent: NotFoundRedirect,
  beforeLoad: async ({ context, location }) => {
    const session = await context.auth.initialize()

    // 启动失败或结果未知时由 RootLayout 呈现门禁视图，绝不误跳首装或登录
    if (session.phase === 'error' || session.phase === 'session_uncertain') {
      return
    }

    const pathname = location.pathname.replace(/\/+$/, '') || '/'

    if (
      session.phase === 'setup_required' ||
      session.phase === 'setup_interrupted'
    ) {
      if (pathname !== '/setup' || Boolean(location.searchStr) || Boolean(location.hash)) {
        throw redirect({ to: '/setup', replace: true })
      }
      return
    }

    // TanStack Router 已剥离一次 basepath，此处依据单一静态注册表校验已开放路径与别名重定向
    const resolved = resolveRegistryPath(pathname)
    if (resolved.status !== 'available') {
      if (session.authenticated) {
        throw redirect({ to: '/', replace: true })
      }
      throw redirect({ to: '/login', search: {}, replace: true })
    }
    if (resolved.redirectedFromAlias) {
      if (!session.authenticated) {
        const rawTarget = `${pathname}${location.searchStr || ''}`
        const safe = sanitizeRedirectTarget(rawTarget, context.basepath)
        throw redirect({
          to: '/login',
          search: safe === '/' ? {} : { redirect: safe },
          replace: true,
        })
      }
      const mapped = safeTarget(`${pathname}${location.searchStr || ''}`, {
        allowPublicRoutes: false,
        basePath: null,
      })
      if (
        mapped.aliasedFrom === '/logs/tasks' &&
        ((mapped.unmappedParams?.length ?? 0) > 0 ||
          (mapped.normalizedNotes?.length ?? 0) > 0 ||
          (mapped.strippedSensitiveCount ?? 0) > 0)
      ) {
        setLegacyTasksRedirectNotice(
          {
            unmappedParams: mapped.unmappedParams ?? [],
            normalizedNotes: mapped.normalizedNotes ?? [],
            strippedSensitiveCount: mapped.strippedSensitiveCount ?? 0,
          },
          session.sessionEpoch,
        )
      }
      const dest = resolveTrustedRouterTarget(mapped.fullPath, context.basepath)
      throwTrustedRedirect(dest)
    }
  },
})
