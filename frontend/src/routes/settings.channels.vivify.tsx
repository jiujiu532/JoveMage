import * as React from 'react'
import { createFileRoute } from '@tanstack/react-router'

const LazySettingsVivifyPage = React.lazy(() =>
  import('@/features/settings/SettingsVivifyPage').then((m) => ({
    default: m.SettingsVivifyPage,
  })),
)

export const Route = createFileRoute('/settings/channels/vivify')({
  validateSearch: () => ({}) as Record<string, never>,
  component: () => <LazySettingsVivifyPage />,
})
