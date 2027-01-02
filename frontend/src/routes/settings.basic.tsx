import * as React from 'react'
import { createFileRoute } from '@tanstack/react-router'

const LazySettingsBasicPage = React.lazy(() =>
  import('@/features/settings/SettingsBasicPage').then((m) => ({
    default: m.SettingsBasicPage,
  })),
)

export const Route = createFileRoute('/settings/basic')({
  validateSearch: () => ({}) as Record<string, never>,
  component: () => <LazySettingsBasicPage />,
})
