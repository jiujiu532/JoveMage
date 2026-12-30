import {
  createFileRoute,
  redirect,
  useNavigate,
  useRouter,
} from '@tanstack/react-router'
import { LoginPage } from '@/features/auth/LoginPage'
import {
  parseAccountsSearch,
  parseLoginSearch,
  sanitizeRedirectTarget,
} from '@/lib/routes'

function parseTargetLocation(safeTarget: string) {
  const parsed = new URL(safeTarget, 'http://localhost.invalid')
  if (parsed.pathname === '/monitor') {
    return {
      to: '/monitor' as const,
      search: undefined,
    }
  }
  if (parsed.pathname === '/accounts') {
    const raw: Record<string, unknown> = {}
    parsed.searchParams.forEach((value, key) => {
      if (!(key in raw)) raw[key] = value
    })
    return {
      to: '/accounts' as const,
      search: parseAccountsSearch(raw),
    }
  }
  return {
    to: '/' as const,
    search: undefined,
  }
}

function LoginRouteComponent() {
  const search = Route.useSearch()
  const navigate = useNavigate()
  const router = useRouter()
  const safeTarget = sanitizeRedirectTarget(
    search.redirect,
    router.basepath || '/',
  )

  return (
    <LoginPage
      redirectTo={safeTarget}
      onLoginSuccess={(target) => {
        const dest = parseTargetLocation(
          sanitizeRedirectTarget(target, router.basepath || '/'),
        )
        if (dest.to === '/accounts') {
          void navigate({
            to: '/accounts',
            search: dest.search,
            replace: true,
          })
        } else if (dest.to === '/monitor') {
          void navigate({ to: '/monitor', replace: true })
        } else {
          void navigate({ to: '/', replace: true })
        }
      }}
    />
  )
}

export const Route = createFileRoute('/login')({
  validateSearch: (search) => parseLoginSearch(search),
  beforeLoad: async ({ context, search }) => {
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
    if (session.authenticated) {
      const dest = parseTargetLocation(
        sanitizeRedirectTarget(search.redirect, context.basepath),
      )
      if (dest.to === '/accounts') {
        throw redirect({
          to: '/accounts',
          search: dest.search,
          replace: true,
        })
      }
      if (dest.to === '/monitor') {
        throw redirect({ to: '/monitor', replace: true })
      }
      throw redirect({ to: '/', replace: true })
    }
  },
  component: LoginRouteComponent,
})
