import * as React from 'react'
import { createFileRoute } from '@tanstack/react-router'

const LazySettingsSecurityPage = React.lazy(() =>
  import('@/features/settings/SettingsSecurityPage').then((m) => ({
    default: m.SettingsSecurityPage,
  })),
)

export const Route = createFileRoute('/settings/security')({
  validateSearch: () => ({}) as Record<string, never>,
  component: () => <LazySettingsSecurityPage />,
})
