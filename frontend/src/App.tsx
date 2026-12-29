import { useMemo } from 'react'
import { QueryClientProvider, type QueryClient } from '@tanstack/react-query'
import { RouterProvider } from '@tanstack/react-router'
import { TooltipProvider } from '@/components/ui/tooltip'
import {
  ConsoleServicesProvider,
  type ConsoleServices,
} from '@/contracts/context'
import { createConsoleRouter } from './router'

export interface AppProps {
  services: ConsoleServices
  queryClient: QueryClient
  basepath?: string
}

export function App({ services, queryClient, basepath }: AppProps) {
  const router = useMemo(
    () => createConsoleRouter(services, queryClient, basepath),
    [services, queryClient, basepath],
  )

  return (
    <QueryClientProvider client={queryClient}>
      <ConsoleServicesProvider value={services}>
        <TooltipProvider delayDuration={180}>
          <RouterProvider router={router} />
        </TooltipProvider>
      </ConsoleServicesProvider>
    </QueryClientProvider>
  )
}
