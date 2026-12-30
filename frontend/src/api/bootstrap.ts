import type { QueryClient } from '@tanstack/react-query'
import type { ConsoleServices } from '@/contracts/context'
import {
  createRealAuthRuntime,
  type RealAuthServiceOptions,
} from './authService'
import {
  createRealDataSource,
  type RealDataSourceOptions,
} from './realDataSource'

export interface RealConsoleBootstrapOptions
  extends RealAuthServiceOptions,
    RealDataSourceOptions {}

/**
 * 正式真实管理端服务装配入口：
 * 仅装配同源会话引擎与真实后端数据源，与测试夹具（`src/test/*`）严格编译隔离。
 */
export function bootstrapRealConsoleServices(
  queryClient: QueryClient,
  options?: RealConsoleBootstrapOptions,
): ConsoleServices {
  const authRuntime = createRealAuthRuntime(queryClient, options)
  const dataSource = createRealDataSource(authRuntime, options)
  return {
    auth: authRuntime.auth,
    dataSource,
  }
}
