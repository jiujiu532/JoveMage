import * as React from 'react'
import { FileText, Images, Terminal } from 'lucide-react'
import type { SegmentedOption } from '@/components/ui/segmented-control'

export type LogsActiveTab = 'system' | 'runtime' | 'tasks'

function createTabIcon(
  Icon: React.ComponentType<{
    className?: string
    strokeWidth?: number
    'aria-hidden'?: boolean
  }>,
) {
  return function LogsTabIcon({ className }: { className?: string }) {
    return React.createElement(Icon, {
      className,
      strokeWidth: 1.75,
      'aria-hidden': true,
    })
  }
}

const SystemLogsTabIcon = createTabIcon(FileText)
const RuntimeLogsTabIcon = createTabIcon(Terminal)
const ImageTasksTabIcon = createTabIcon(Images)

export const LOG_TAB_OPTIONS: readonly SegmentedOption<LogsActiveTab>[] = [
  { value: 'system', label: '系统日志', icon: SystemLogsTabIcon },
  { value: 'runtime', label: '运行日志', icon: RuntimeLogsTabIcon },
  { value: 'tasks', label: '图片任务', icon: ImageTasksTabIcon },
]

export const LOG_TAB_PAGE_TITLES: Record<LogsActiveTab, string> = {
  system: '系统日志',
  runtime: '运行日志',
  tasks: '图片任务',
}
