import * as React from 'react'
import { createFileRoute } from '@tanstack/react-router'

const LazySettingsIglyPage = React.lazy(() =>
  import('@/features/settings/SettingsIglyPage').then((m) => ({
    default: m.SettingsIglyPage,
  })),
)

export const Route = createFileRoute('/settings/channels/igly')({
  validateSearch: () => ({}) as Record<string, never>,
  component: () => <LazySettingsIglyPage />,
})
