import { useQueryClient } from '@tanstack/react-query'
import {
  createFileRoute,
  redirect,
  useNavigate,
  useRouter,
} from '@tanstack/react-router'
import { ConsoleShell } from '@/components/layout/ConsoleShell'
import { useConsoleServices } from '@/contracts/context'
import { OverviewPage } from '@/features/overview/OverviewPage'
import { buildAccountsSearch } from '@/lib/routes'

function OverviewRouteComponent() {
  const navigate = useNavigate()
  const router = useRouter()
  const queryClient = useQueryClient()
  const { auth } = useConsoleServices()
  const basePath = (router.basepath || '/').replace(/\/+$/, '') || '/'

  return (
    <ConsoleShell
      currentPath="/"
      pageTitle="概览"
      resolveHref={(to) =>
        basePath === '/' ? to : `${basePath}${to === '/' ? '/' : to}`
      }
      onNavigate={(to) => {
        if (to === '/accounts') {
          void navigate({ to: '/accounts', search: {} })
        } else {
          void navigate({ to: '/' })
        }
      }}
      onLogout={() => {
        auth.logout()
        void navigate({ to: '/login', search: {}, replace: true }).then(() => {
          queryClient.clear()
        })
      }}
    >
      <OverviewPage
        onDrilldownAccounts={({ channel, status }) => {
          void navigate({
            to: '/accounts',
            search: buildAccountsSearch({
              channel: channel ?? 'all',
              status: status ?? 'all',
            }),
          })
        }}
      />
    </ConsoleShell>
  )
}

export const Route = createFileRoute('/')({
  beforeLoad: ({ context }) => {
    if (!context.auth.getSession().authenticated) {
      throw redirect({
        to: '/login',
        search: {},
        replace: true,
      })
    }
  },
  component: OverviewRouteComponent,
})
