import { createFileRoute, redirect, useNavigate } from '@tanstack/react-router'
import { SetupPage } from '@/features/setup/SetupPage'

function SetupRouteComponent() {
  const navigate = useNavigate()

  const goLogin = () => {
    void navigate({ to: '/login', search: {}, replace: true })
  }

  return (
    <SetupPage onSetupCompleted={goLogin} onAlreadyInstalled={goLogin} />
  )
}

export const Route = createFileRoute('/setup')({
  beforeLoad: async ({ context }) => {
    const session = await context.auth.initialize()
    if (session.phase === 'error' || session.phase === 'session_uncertain') {
      return
    }
    if (
      session.phase !== 'setup_required' &&
      session.phase !== 'setup_interrupted'
    ) {
      if (session.authenticated) {
        throw redirect({ to: '/', replace: true })
      }
      throw redirect({ to: '/login', search: {}, replace: true })
    }
  },
  component: SetupRouteComponent,
})
