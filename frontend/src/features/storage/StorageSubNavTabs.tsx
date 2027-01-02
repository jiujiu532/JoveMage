import * as React from 'react'
import { HardDrive, RefreshCw, ShieldCheck } from 'lucide-react'
import {
  SegmentedControl,
  type SegmentedOption,
} from '@/components/ui/segmented-control'
import type { StorageActiveTab } from './storageHelpers'

function createTabIcon(
  Icon: React.ComponentType<{
    className?: string
    strokeWidth?: number
    'aria-hidden'?: boolean
  }>,
) {
  return function StorageTabIcon({ className }: { className?: string }) {
    return React.createElement(Icon, {
      className,
      strokeWidth: 1.75,
      'aria-hidden': true,
    })
  }
}

const NodesTabIcon = createTabIcon(HardDrive)
const SyncTabIcon = createTabIcon(RefreshCw)
const MaintenanceTabIcon = createTabIcon(ShieldCheck)

export interface StorageSubNavTabsProps {
  value: StorageActiveTab
  onChange: (next: StorageActiveTab) => void
  /** 可选同步异常计数（失败 + 节点停用暂停）；仅 > 0 时显示提示徽标 */
  syncAlertCount?: number | null
  disabled?: boolean
  className?: string
}

/**
 * DawmUI v4.4 存储管理三子页顶栏分段切换（挂载于 ConsoleShell 吸顶页头右侧 `.dk-seg-page`）：
 * 对应 `/storage`（节点配置）、`/storage/sync`（同步队列）与 `/storage/maintenance`（清理与核验）。
 */
export function StorageSubNavTabs({
  value,
  onChange,
  syncAlertCount,
  disabled = false,
  className,
}: StorageSubNavTabsProps) {
  const options = React.useMemo<readonly SegmentedOption<StorageActiveTab>[]>(
    () => [
      {
        value: 'nodes',
        label: '节点配置',
        icon: NodesTabIcon,
      },
      {
        value: 'sync',
        label: '同步队列',
        icon: SyncTabIcon,
        ...(typeof syncAlertCount === 'number' && syncAlertCount > 0
          ? { count: syncAlertCount, countTone: 'danger' as const }
          : {}),
      },
      {
        value: 'maintenance',
        label: '清理与核验',
        icon: MaintenanceTabIcon,
      },
    ],
    [syncAlertCount],
  )

  return (
    <SegmentedControl
      value={value}
      onValueChange={onChange}
      options={options}
      ariaLabel="存储管理子视图切换"
      variant="page"
      disabled={disabled}
      className={className}
    />
  )
}
