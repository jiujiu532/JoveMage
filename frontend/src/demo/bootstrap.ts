import type { QueryClient } from '@tanstack/react-query'
import type { ConsoleServices } from '@/contracts/context'
import { createDemoServices } from './demoServices'

/**
 * F0 显式演示引导入口：
 * 仅由 `main.tsx` 在 `MODE === 'demo'` 时调用，页面与业务组件禁止直接导入 `src/demo/*`。
 */
export function bootstrapDemoConsoleServices(
  queryClient: QueryClient,
): ConsoleServices {
  const { auth, dataSource, demoControls } = createDemoServices(queryClient)
  return {
    auth,
    dataSource,
    demoControls,
  }
}
