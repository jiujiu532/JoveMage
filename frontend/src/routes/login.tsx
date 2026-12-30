import {
  createFileRoute,
  redirect,
  useNavigate,
  useRouter,
} from '@tanstack/react-router'
import {
  navigateToTrustedDestination,
  throwTrustedRedirect,
} from '@/components/layout/consoleRouteNav'
import { LoginPage } from '@/features/auth/LoginPage'
import {
  parseLoginSearch,
  resolveTrustedRouterTarget,
  sanitizeRedirectTarget,
} from '@/lib/routes'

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
        void navigateToTrustedDestination(navigate, dest, true)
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
