import * as React from 'react'
import {
  AlertCircle,
  BookOpenText,
  Layers,
  ShieldCheck,
  SlidersHorizontal,
} from 'lucide-react'
import {
  SegmentedControl,
  type SegmentedOption,
} from '@/components/ui/segmented-control'
import type { SettingsTopTabId } from './settingsHelpers'

function createTabIcon(
  Icon: React.ComponentType<{
    className?: string
    strokeWidth?: number
    'aria-hidden'?: boolean
  }>,
) {
  return function SettingsTabIcon({ className }: { className?: string }) {
    return React.createElement(Icon, {
      className,
      strokeWidth: 1.75,
      'aria-hidden': true,
    })
  }
}

const BasicTabIcon = createTabIcon(SlidersHorizontal)
const ChannelsTabIcon = createTabIcon(Layers)
const ApiDocsTabIcon = createTabIcon(BookOpenText)
const ImageErrorsTabIcon = createTabIcon(AlertCircle)
const SecurityTabIcon = createTabIcon(ShieldCheck)

export interface SettingsSubNavTabsProps {
  value: SettingsTopTabId
  onChange: (next: SettingsTopTabId) => void
  disabled?: boolean
  className?: string
}

/**
 * DawmUI v4.4 系统设置五栏目顶栏分段导航（挂载于 ConsoleShell 吸顶页头右侧 `.dk-seg-page`）：
 * 基础配置 / 渠道设置 / 接口接入 / 图片错误提示 / 访问控制。
 */
export function SettingsSubNavTabs({
  value,
  onChange,
  disabled = false,
  className,
}: SettingsSubNavTabsProps) {
  const options = React.useMemo<readonly SegmentedOption<SettingsTopTabId>[]>(
    () => [
      { value: 'basic', label: '基础配置', icon: BasicTabIcon },
      { value: 'channels', label: '渠道设置', icon: ChannelsTabIcon },
      { value: 'api-docs', label: '接口接入', icon: ApiDocsTabIcon },
      { value: 'image-errors', label: '图片错误提示', icon: ImageErrorsTabIcon },
      { value: 'security', label: '访问控制', icon: SecurityTabIcon },
    ],
    [],
  )

  return (
    <SegmentedControl
      value={value}
      onValueChange={onChange}
      options={options}
      ariaLabel="系统设置栏目切换"
      variant="page"
      disabled={disabled}
      className={className}
    />
  )
}
