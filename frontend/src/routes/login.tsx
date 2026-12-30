import {
  createFileRoute,
  redirect,
  useNavigate,
  useRouter,
} from '@tanstack/react-router'
import { LoginPage } from '@/features/auth/LoginPage'
import {
  parseLoginSearch,
  resolveTrustedRouterTarget,
  sanitizeRedirectTarget,
  type TrustedRouterDestination,
} from '@/lib/routes'

function throwTrustedRedirect(dest: TrustedRouterDestination): never {
  switch (dest.to) {
    case '/monitor':
      throw redirect({ to: '/monitor', replace: true })
    case '/accounts':
      throw redirect({
        to: '/accounts',
        search: dest.search,
        replace: true,
      })
    case '/keys':
      throw redirect({
        to: '/keys',
        search: dest.search,
        replace: true,
      })
    case '/proxy':
      throw redirect({ to: '/proxy', replace: true })
    default:
      throw redirect({ to: '/', replace: true })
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
        const dest = resolveTrustedRouterTarget(target, router.basepath || '/')
        switch (dest.to) {
          case '/monitor':
            void navigate({ to: '/monitor', replace: true })
            break
          case '/accounts':
            void navigate({
              to: '/accounts',
              search: dest.search,
              replace: true,
            })
            break
          case '/keys':
            void navigate({
              to: '/keys',
              search: dest.search,
              replace: true,
            })
            break
          case '/proxy':
            void navigate({ to: '/proxy', replace: true })
            break
          default:
            void navigate({ to: '/', replace: true })
            break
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
      const dest = resolveTrustedRouterTarget(search.redirect, context.basepath)
      throwTrustedRedirect(dest)
    }
  },
  component: LoginRouteComponent,
})
