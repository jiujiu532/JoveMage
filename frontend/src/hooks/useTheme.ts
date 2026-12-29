import { useSyncExternalStore } from 'react'
import {
  getThemeSnapshot,
  setThemeMode,
  subscribeTheme,
  type ResolvedTheme,
} from '@/lib/theme'
import type { ThemeMode } from '@/lib/preferences'

let cachedSnapshot: { mode: ThemeMode; resolved: ResolvedTheme } | null = null

function getCachedThemeSnapshot() {
  const next = getThemeSnapshot()
  if (
    cachedSnapshot === null ||
    next.mode !== cachedSnapshot.mode ||
    next.resolved !== cachedSnapshot.resolved
  ) {
    cachedSnapshot = next
  }
  return cachedSnapshot
}

export function useTheme() {
  const snapshot = useSyncExternalStore(subscribeTheme, getCachedThemeSnapshot)

  return {
    mode: snapshot.mode,
    resolved: snapshot.resolved,
    setMode: (mode: ThemeMode, origin?: { x: number; y: number }) =>
      setThemeMode(mode, origin),
  }
}
