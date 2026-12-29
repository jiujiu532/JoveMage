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
 * 仅装配同源会话引擎与只读真实数据源，绝不导入任何 `src/demo/*` 模块，
 * 返回的 ConsoleServices 不包含 `demoControls`。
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
