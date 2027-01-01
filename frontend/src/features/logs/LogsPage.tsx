import * as React from 'react'
import { ImageTaskDetailModal } from '@/components/console/ImageTaskDetailModal'
import { ImageTasksPanel } from '@/features/image-tasks/ImageTasksPanel'
import { useAuthSession } from '@/hooks/useAuthSession'
import { useIsMobileViewport } from '@/hooks/useMediaQuery'
import type { ImageTasksUrlSearch, LogsUrlSearch } from '@/lib/routes'
import { cn } from '@/lib/utils'
import { LOG_TAB_PAGE_TITLES, type LogsActiveTab } from './logsTabs'
import { LogsViewTabs } from './LogsViewTabs'
import { RuntimeLogsPanel } from './RuntimeLogsPanel'
import { SystemLogsPanel } from './SystemLogsPanel'

export type { LogsActiveTab }

export interface LogsPageProps {
  activeTab: LogsActiveTab
  initialLogSubTab?: 'system' | 'runtime'
  /** 由路由外壳在 ConsoleShell 页头右侧挂载 LogsViewTabs 时传 true，避免正文重复渲染 */
  hideInlineTabs?: boolean
  logsUrlSearch?: LogsUrlSearch
  onUpdateLogsUrlSearch?: (
    next: LogsUrlSearch,
    options?: { replace?: boolean },
  ) => void
  tasksUrlSearch?: ImageTasksUrlSearch
  onUpdateTasksUrlSearch?: (
    next: ImageTasksUrlSearch,
    options?: { replace?: boolean },
  ) => void
  onNavigateToTasks: () => void
  onNavigateToLogs: (subTab?: 'system' | 'runtime') => void
  onHandoffToGallery: (taskId: string, imageIndex?: number) => void
  onHandoffToDebugPending: (taskId: string) => void
  onPageTitleChange?: (title: string) => void
}

interface TaskModalTarget {
  readonly viewScope: string
  readonly taskId: string
  readonly expectedChannel?: string
  readonly expectedCallerKind?: string
  /** 从图片任务台账打开时携带本页有序任务 ID 序列，支持抽屉顶栏连续翻阅 */
  readonly orderedTaskIds?: readonly string[]
}

const NOOP_UPDATE_LOGS = () => {}
const NOOP_UPDATE_TASKS = () => {}
const EMPTY_LOGS_SEARCH: LogsUrlSearch = {}
const EMPTY_TASKS_SEARCH: ImageTasksUrlSearch = {}

/**
 * 日志管理统一页面容器（承接 `/logs` 与 `/logs/tasks`）：
 * - 三段页签「系统日志 / 运行日志 / 图片任务」在真实路由中由 `ConsoleShell` 页头右侧挂载；
 * - 独立渲染（无 `ConsoleShell`）时在面板上方以紧凑独立行展示 `LogsViewTabs`，绝不挤入工具栏筛选行；
 * - 处于 `/logs` 时切换「系统日志 ↔ 运行日志」仅在页内切换，不把运行日志参数写入 URL；
 * - 冷开 `activeTab="tasks"` 时绝不挂载或请求 `/api/logs` 或 `/api/runtime-logs`；
 * - 切换任意页签立即卸载旧面板（取消在途请求与 8 秒定时器、关闭详情抽屉、清空勾选）并关闭共享任务详情弹窗。
 */
export function LogsPage({
  activeTab,
  initialLogSubTab,
  hideInlineTabs = false,
  logsUrlSearch = EMPTY_LOGS_SEARCH,
  onUpdateLogsUrlSearch = NOOP_UPDATE_LOGS,
  tasksUrlSearch = EMPTY_TASKS_SEARCH,
  onUpdateTasksUrlSearch = NOOP_UPDATE_TASKS,
  onNavigateToTasks,
  onNavigateToLogs,
  onHandoffToGallery,
  onHandoffToDebugPending,
  onPageTitleChange,
}: LogsPageProps) {
  const session = useAuthSession()
  const isMobile = useIsMobileViewport()

  // 当路由处于 /logs（activeTab !== 'tasks'）时，支持页内自由切换 system / runtime：
  // 收到新的显式 initialLogSubTab（如异步消费的 'runtime'）时自然切换，
  // 且绝不因无关重渲染或 initialLogSubTab 复位为 undefined 覆写用户后续手动切换。
  const baseSubTab: 'system' | 'runtime' =
    activeTab === 'runtime'
      ? 'runtime'
      : initialLogSubTab === 'runtime'
        ? 'runtime'
        : 'system'

  const [subTabOverride, setSubTabOverride] = React.useState<{
    activeTab: LogsActiveTab
    initialLogSubTab: 'system' | 'runtime' | undefined
    subTab: 'system' | 'runtime'
  } | null>(null)

  const overrideMatchesCurrentBase =
    subTabOverride !== null &&
    subTabOverride.activeTab === activeTab &&
    (initialLogSubTab === undefined ||
      subTabOverride.initialLogSubTab === initialLogSubTab)

  const effectiveTab: LogsActiveTab =
    activeTab === 'tasks'
      ? 'tasks'
      : overrideMatchesCurrentBase
        ? subTabOverride.subTab
        : baseSubTab

  const viewScope = `${session.sessionEpoch}|${effectiveTab}`

  // 共享图片任务详情弹窗目标（按 viewScope 隔离：切换页签或会话换代立即关闭且清空）
  const [modalTarget, setModalTarget] = React.useState<TaskModalTarget | null>(
    null,
  )

  const activeModalTarget =
    session.authenticated && modalTarget?.viewScope === viewScope
      ? modalTarget
      : null

  // 标题与面包屑联动回调
  React.useEffect(() => {
    onPageTitleChange?.(LOG_TAB_PAGE_TITLES[effectiveTab])
  }, [effectiveTab, onPageTitleChange])

  const handleSelectTab = (next: LogsActiveTab) => {
    if (next === effectiveTab) return
    // 切换页签立即关闭弹窗
    setModalTarget(null)

    if (next === 'tasks') {
      onNavigateToTasks()
      return
    }

    if (activeTab === 'tasks') {
      // 从 /logs/tasks 切回 /logs 时通知路由切换，并带上目标子页签
      onNavigateToLogs(next)
      return
    }

    // 在 /logs 页内切换 系统日志 ↔ 运行日志，绝不修改 URL 参数
    setSubTabOverride({ activeTab, initialLogSubTab, subTab: next })
  }

  const handleOpenImageTaskFromLog = React.useCallback(
    (
      taskId: string,
      expected?: {
        expectedChannel?: string
        expectedCallerKind?: string
      },
    ) => {
      setModalTarget({
        viewScope,
        taskId,
        ...(expected?.expectedChannel
          ? { expectedChannel: expected.expectedChannel }
          : {}),
        ...(expected?.expectedCallerKind
          ? { expectedCallerKind: expected.expectedCallerKind }
          : {}),
      })
    },
    [viewScope],
  )

  const handleOpenImageTaskFromList = React.useCallback(
    (taskId: string, orderedTaskIds?: readonly string[]) => {
      setModalTarget({
        viewScope,
        taskId,
        ...(orderedTaskIds && orderedTaskIds.length > 0
          ? { orderedTaskIds }
          : {}),
      })
    },
    [viewScope],
  )

  const handleSelectImageTaskInModal = React.useCallback((nextTaskId: string) => {
    setModalTarget((prev) =>
      prev
        ? {
            ...prev,
            taskId: nextTaskId,
          }
        : prev,
    )
  }, [])

  return (
    <div
      data-testid="logs-page"
      data-active-tab={effectiveTab}
      className={cn(
        'flex min-w-0 flex-col',
        !isMobile && 'h-full min-h-0 flex-1',
        !isMobile && effectiveTab === 'runtime' && 'overflow-hidden',
      )}
    >
      {!hideInlineTabs && (
        <div className="mb-2.5 flex shrink-0 items-center justify-end">
          <LogsViewTabs value={effectiveTab} onChange={handleSelectTab} />
        </div>
      )}

      {effectiveTab === 'system' && (
        <SystemLogsPanel
          urlSearch={logsUrlSearch}
          onUpdateUrlSearch={onUpdateLogsUrlSearch}
          onOpenImageTask={handleOpenImageTaskFromLog}
          hasUpperOverlay={Boolean(activeModalTarget)}
        />
      )}

      {effectiveTab === 'runtime' && <RuntimeLogsPanel />}

      {effectiveTab === 'tasks' && (
        <ImageTasksPanel
          urlSearch={tasksUrlSearch}
          onUpdateUrlSearch={onUpdateTasksUrlSearch}
          onOpenTaskDetail={handleOpenImageTaskFromList}
        />
      )}

      <ImageTaskDetailModal
        open={Boolean(activeModalTarget)}
        taskId={activeModalTarget?.taskId ?? null}
        expectedChannel={activeModalTarget?.expectedChannel ?? null}
        expectedCallerKind={activeModalTarget?.expectedCallerKind ?? null}
        orderedTaskIds={activeModalTarget?.orderedTaskIds}
        onSelectTaskId={handleSelectImageTaskInModal}
        onOpenChange={(nextOpen) => {
          if (!nextOpen) {
            setModalTarget(null)
          }
        }}
        onOpenInGallery={(taskId, imageIndex) => {
          setModalTarget(null)
          onHandoffToGallery(taskId, imageIndex)
        }}
        onOpenInPendingVerification={(taskId) => {
          setModalTarget(null)
          onHandoffToDebugPending(taskId)
        }}
      />
    </div>
  )
}
