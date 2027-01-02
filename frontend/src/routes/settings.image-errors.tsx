import * as React from 'react'
import { createFileRoute } from '@tanstack/react-router'

const LazySettingsImageErrorsPage = React.lazy(() =>
  import('@/features/settings/SettingsImageErrorsPage').then((m) => ({
    default: m.SettingsImageErrorsPage,
  })),
)

export const Route = createFileRoute('/settings/image-errors')({
  validateSearch: () => ({}) as Record<string, never>,
  component: () => <LazySettingsImageErrorsPage />,
})
