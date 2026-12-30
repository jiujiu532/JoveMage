import { createContext, useContext } from 'react'
import type { ConsoleAuthService, ConsoleDataSource } from './console'

export interface ConsoleServices {
  dataSource: ConsoleDataSource
  auth: ConsoleAuthService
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
