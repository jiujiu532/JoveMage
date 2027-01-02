import * as React from 'react'
import { createFileRoute } from '@tanstack/react-router'

const LazySettingsApiDocsPage = React.lazy(() =>
  import('@/features/settings/SettingsApiDocsPage').then((m) => ({
    default: m.SettingsApiDocsPage,
  })),
)

export const Route = createFileRoute('/settings/api-docs')({
  validateSearch: () => ({}) as Record<string, never>,
  component: () => <LazySettingsApiDocsPage />,
})
