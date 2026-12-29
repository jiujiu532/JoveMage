import { createContext, useContext } from 'react'
import type {
  ConsoleAuthService,
  ConsoleDataSource,
  DemoControlHandle,
} from './console'

export interface ConsoleServices {
  dataSource: ConsoleDataSource
  auth: ConsoleAuthService
  /** 仅在显式 F0 演示入口下提供，F1 真实入口不包含此字段 */
  demoControls?: DemoControlHandle
}

const ConsoleServicesContext = createContext<ConsoleServices | null>(null)

export const ConsoleServicesProvider = ConsoleServicesContext.Provider

export function useConsoleServices(): ConsoleServices {
  const ctx = useContext(ConsoleServicesContext)
  if (!ctx) {
    throw new Error('ConsoleServicesProvider 未挂载，无法访问数据服务。')
  }
  return ctx
}
