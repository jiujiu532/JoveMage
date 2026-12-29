import { useSyncExternalStore } from 'react'
import { useConsoleServices } from '@/contracts/context'

export function useAuthSession() {
  const { auth } = useConsoleServices()
  return useSyncExternalStore(auth.subscribe, auth.getSession)
}
