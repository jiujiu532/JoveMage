import { FileText, Images, Terminal } from 'lucide-react'
import type { SegmentedOption } from '@/components/ui/segmented-control'

export type LogsActiveTab = 'system' | 'runtime' | 'tasks'

export const LOG_TAB_OPTIONS: readonly SegmentedOption<LogsActiveTab>[] = [
  { value: 'system', label: '系统日志', icon: FileText },
  { value: 'runtime', label: '运行日志', icon: Terminal },
  { value: 'tasks', label: '图片任务', icon: Images },
]

export const LOG_TAB_PAGE_TITLES: Record<LogsActiveTab, string> = {
  system: '日志管理 · 系统日志',
  runtime: '日志管理 · 运行日志',
  tasks: '日志管理 · 图片任务',
}
