import { useQueryClient } from '@tanstack/react-query'
import {
  createFileRoute,
  redirect,
  useNavigate,
  useRouter,
} from '@tanstack/react-router'
import { ConsoleShell } from '@/components/layout/ConsoleShell'
import { useConsoleServices } from '@/contracts/context'
import { AccountsPage } from '@/features/accounts/AccountsPage'
import {
  parseAccountsSearch,
  sanitizeRedirectTarget,
} from '@/lib/routes'

function AccountsRouteComponent() {
  const search = Route.useSearch()
  const navigate = useNavigate()
  const router = useRouter()
  const queryClient = useQueryClient()
  const { auth } = useConsoleServices()
  const basePath = (router.basepath || '/').replace(/\/+$/, '') || '/'

  return (
    <ConsoleShell
      currentPath="/accounts"
      pageTitle="账号管理"
      resolveHref={(to) =>
        basePath === '/' ? to : `${basePath}${to === '/' ? '/' : to}`
      }
      onNavigate={(to) => {
        if (to === '/') {
          void navigate({ to: '/' })
        } else {
          void navigate({ to: '/accounts', search: {} })
        }
      }}
      onLogout={() => {
        auth.logout()
        void navigate({ to: '/login', search: {}, replace: true }).then(() => {
          queryClient.clear()
        })
      }}
    >
      <AccountsPage
        urlSearch={search}
        onUpdateUrlSearch={(next, options) =>
          navigate({
            to: '/accounts',
            search: next,
            replace: options?.replace ?? false,
          })
        }
      />
    </ConsoleShell>
  )
}

export const Route = createFileRoute('/accounts')({
  validateSearch: (search) => parseAccountsSearch(search),
  beforeLoad: ({ context, location }) => {
    if (!context.auth.getSession().authenticated) {
      const rawTarget = `${location.pathname}${location.searchStr || ''}`
      const safeTarget = sanitizeRedirectTarget(rawTarget)
      throw redirect({
        to: '/login',
        search: safeTarget === '/' ? {} : { redirect: safeTarget },
        replace: true,
      })
    }
  },
  component: AccountsRouteComponent,
})
