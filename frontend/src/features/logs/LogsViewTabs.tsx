import { SegmentedControl } from '@/components/ui/segmented-control'
import { LOG_TAB_OPTIONS, type LogsActiveTab } from './logsTabs'

export type { LogsActiveTab }

export interface LogsViewTabsProps {
  value: LogsActiveTab
  onChange: (next: LogsActiveTab) => void
  className?: string
}

/**
 * DawmUI 多 Tab 页面级分段切换（挂载于 ConsoleShell 吸顶页头右侧 `.dk-seg-page`）：
 * 承接「系统日志 / 运行日志 / 图片任务」三视图切换，绝不挤占工具栏第一行空间。
 */
export function LogsViewTabs({
  value,
  onChange,
  className,
}: LogsViewTabsProps) {
  return (
    <SegmentedControl
      value={value}
      onValueChange={onChange}
      options={LOG_TAB_OPTIONS}
      ariaLabel="日志管理视图切换"
      variant="page"
      className={className}
    />
  )
}
