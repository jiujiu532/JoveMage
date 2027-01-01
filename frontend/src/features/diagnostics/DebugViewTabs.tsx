import * as React from 'react'
import { ShieldAlert, Sparkles } from 'lucide-react'
import {
  SegmentedControl,
  type SegmentedOption,
} from '@/components/ui/segmented-control'
import type { DebugActiveTab } from './diagnosticsHelpers'

export type { DebugActiveTab }

function createTabIcon(
  Icon: React.ComponentType<{
    className?: string
    strokeWidth?: number
    'aria-hidden'?: boolean
  }>,
) {
  return function DebugTabIcon({ className }: { className?: string }) {
    return React.createElement(Icon, {
      className,
      strokeWidth: 1.75,
      'aria-hidden': true,
    })
  }
}

const DiagnoseTabIcon = createTabIcon(Sparkles)
const PendingTabIcon = createTabIcon(ShieldAlert)

export interface DebugViewTabsProps {
  value: DebugActiveTab
  onChange: (next: DebugActiveTab) => void
  /** 待核验积压数；仅在 > 0 时展示醒目琥珀色数字徽标，为 0 或未知时保持静默 */
  pendingCount?: number | null
  disabled?: boolean
  className?: string
}

/**
 * DawmUI 多 Tab 页面级分段切换（挂载于 ConsoleShell 吸顶页头右侧 `.dk-seg-page`）：
 * 承接「单图检测 / 待核验」二段视图切换，待核验存在积压时展示琥珀色计数徽标。
 */
export function DebugViewTabs({
  value,
  onChange,
  pendingCount,
  disabled = false,
  className,
}: DebugViewTabsProps) {
  const options = React.useMemo<readonly SegmentedOption<DebugActiveTab>[]>(
    () => [
      {
        value: 'diagnose',
        label: '单图检测',
        icon: DiagnoseTabIcon,
      },
      {
        value: 'pending',
        label: '待核验',
        icon: PendingTabIcon,
        ...(typeof pendingCount === 'number' && pendingCount > 0
          ? { count: pendingCount, countTone: 'warning' as const }
          : {}),
      },
    ],
    [pendingCount],
  )

  return (
    <SegmentedControl
      value={value}
      onValueChange={onChange}
      options={options}
      ariaLabel="单图检测视图切换"
      variant="page"
      disabled={disabled}
      className={className}
    />
  )
}
