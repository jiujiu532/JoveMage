import * as React from 'react'
import { createFileRoute } from '@tanstack/react-router'

const LazySettingsChatGptPage = React.lazy(() =>
  import('@/features/settings/SettingsChatGptPage').then((m) => ({
    default: m.SettingsChatGptPage,
  })),
)

export const Route = createFileRoute('/settings/channels/chatgpt')({
  validateSearch: () => ({}) as Record<string, never>,
  component: () => <LazySettingsChatGptPage />,
})
