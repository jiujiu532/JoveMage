import { Navigate, createFileRoute, redirect } from '@tanstack/react-router'

export const Route = createFileRoute('/settings/')({
  beforeLoad: () => {
    throw redirect({ to: '/settings/basic', replace: true })
  },
  component: () => <Navigate to="/settings/basic" replace />,
})
