import { useSyncExternalStore } from 'react'
import type { DemoControlState } from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'

const NOOP_SUBSCRIBE = () => () => {}
const EMPTY_STATE: DemoControlState | null = null

export function useDemoControls() {
  const { demoControls } = useConsoleServices()
  const state = useSyncExternalStore(
    demoControls ? demoControls.subscribe : NOOP_SUBSCRIBE,
    demoControls ? demoControls.getState : () => EMPTY_STATE,
  )
  return { controls: demoControls ?? null, state }
}
