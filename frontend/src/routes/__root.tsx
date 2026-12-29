import type { QueryClient } from '@tanstack/react-query'
import {
  Navigate,
  Outlet,
  createRootRouteWithContext,
  redirect,
} from '@tanstack/react-router'
import { Toaster } from 'sonner'
import type { ConsoleAuthService } from '@/contracts/console'
import { useAuthSession } from '@/hooks/useAuthSession'
import { useTheme } from '@/hooks/useTheme'

export interface ConsoleRouterContext {
  auth: ConsoleAuthService
  queryClient: QueryClient
}

function RootLayout() {
  const { resolved } = useTheme()

  return (
    <>
      <Outlet />
      <Toaster
        position="top-center"
        theme={resolved}
        toastOptions={{
          style: {
            background: 'var(--popover)',
            color: 'var(--foreground)',
            border: '1px solid var(--border-strong)',
          },
        }}
      />
    </>
  )
}

function NotFoundRedirect() {
  const session = useAuthSession()
  if (session.authenticated) {
    return <Navigate to="/" replace />
  }
  return <Navigate to="/login" search={{}} replace />
}

export const Route = createRootRouteWithContext<ConsoleRouterContext>()({
  component: RootLayout,
  notFoundComponent: NotFoundRedirect,
  beforeLoad: ({ context, location }) => {
    // TanStack Router 已剥离一次 basepath，此处不再重复裁剪，防止双前缀如 /jovemage/jovemage 绕过重定向
    const pathname = location.pathname.replace(/\/+$/, '') || '/'
    if (pathname !== '/' && pathname !== '/accounts' && pathname !== '/login') {
      if (context.auth.getSession().authenticated) {
        throw redirect({ to: '/', replace: true })
      }
      throw redirect({ to: '/login', search: {}, replace: true })
    }
  },
})
