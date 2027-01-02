import * as React from 'react'
import {
  Navigate,
  createFileRoute,
  redirect,
  useRouterState,
} from '@tanstack/react-router'
import { setLegacyTasksRedirectNotice } from '@/components/layout/consoleRouteNav'
import { useAuthSession } from '@/hooks/useAuthSession'
import {
  mapLegacyImageTasksSearchToCalls,
  parseImageTasksUrlSearch,
  sanitizeRedirectTarget,
} from '@/lib/routes'

/**
 * C04 旧 `/logs/tasks` 路由兼容重定向层：
 * - 统一 `replace` 重定向至 `/logs`（调用日志）并附加 `operation=image`；
 * - 映射 `channel`、`start_date`/`end_date`、`page`、`page_size`（兼容旧 20/100 归一到 50/200/500）与原始图片任务状态；
 * - 不可映射或被剥离参数仅通过内存一次性提示条告知，绝不映射到 `/task-logs`，绝不泄露敏感值。
 */
function LegacyImageTasksRedirectComponent() {
  const session = useAuthSession()
  const searchStr = useRouterState({
    select: (state) => state.location.searchStr || '',
  })

  const mapped = React.useMemo(
    () => mapLegacyImageTasksSearchToCalls(searchStr),
    [searchStr],
  )

  React.useEffect(() => {
    if (!session.authenticated) return
    if (
      mapped.unmappedParams.length > 0 ||
      mapped.normalizedNotes.length > 0 ||
      mapped.strippedSensitiveCount > 0
    ) {
      setLegacyTasksRedirectNotice(
        {
          unmappedParams: mapped.unmappedParams,
          normalizedNotes: mapped.normalizedNotes,
          strippedSensitiveCount: mapped.strippedSensitiveCount,
        },
        session.sessionEpoch,
      )
    }
  }, [mapped, session.authenticated, session.sessionEpoch])

  if (!session.authenticated) {
    return null
  }

  return <Navigate to="/logs" search={mapped.search} replace />
}

export const Route = createFileRoute('/logs_/tasks')({
  validateSearch: (search) => parseImageTasksUrlSearch(search),
  beforeLoad: async ({ context, location }) => {
    const session = await context.auth.initialize()
    if (session.phase === 'error' || session.phase === 'session_uncertain') {
      return
    }
    if (
      session.phase === 'setup_required' ||
      session.phase === 'setup_interrupted'
    ) {
      throw redirect({ to: '/setup', replace: true })
    }
    if (!session.authenticated) {
      const rawTarget = `${location.pathname}${location.searchStr || ''}`
      const safeTarget = sanitizeRedirectTarget(rawTarget, context.basepath)
      throw redirect({
        to: '/login',
        search: safeTarget === '/' ? {} : { redirect: safeTarget },
        replace: true,
      })
    }

    const mapped = mapLegacyImageTasksSearchToCalls(location.searchStr || '')
    if (
      mapped.unmappedParams.length > 0 ||
      mapped.normalizedNotes.length > 0 ||
      mapped.strippedSensitiveCount > 0
    ) {
      setLegacyTasksRedirectNotice(
        {
          unmappedParams: mapped.unmappedParams,
          normalizedNotes: mapped.normalizedNotes,
          strippedSensitiveCount: mapped.strippedSensitiveCount,
        },
        session.sessionEpoch,
      )
    }
    throw redirect({
      to: '/logs',
      search: mapped.search,
      replace: true,
    })
  },
  component: LegacyImageTasksRedirectComponent,
})
