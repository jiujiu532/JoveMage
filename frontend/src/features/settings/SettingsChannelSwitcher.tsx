import {
  SegmentedControl,
  type SegmentedOption,
} from '@/components/ui/segmented-control'
import type { SettingsChannelTabId } from './settingsHelpers'

export interface SettingsChannelSwitcherProps {
  value: SettingsChannelTabId
  onChange: (next: SettingsChannelTabId) => void
  disabled?: boolean
}

const CHANNEL_OPTIONS: readonly SegmentedOption<SettingsChannelTabId>[] = [
  { value: 'chatgpt', label: 'ChatGPT' },
  { value: 'vivify', label: 'Vivify' },
  { value: 'igly', label: 'igly' },
]

/**
 * 渠道设置页内顶部分段切换（`.dk-seg`）：
 * 在 `/settings/channels/chatgpt`、`/settings/channels/vivify`、`/settings/channels/igly`
 * 之间平滑切换并保留共享配置草稿。
 */
export function SettingsChannelSwitcher({
  value,
  onChange,
  disabled = false,
}: SettingsChannelSwitcherProps) {
  return (
    <div className="flex flex-wrap items-center justify-between gap-3">
      <SegmentedControl
        value={value}
        onValueChange={onChange}
        options={CHANNEL_OPTIONS}
        ariaLabel="切换配置渠道"
        variant="surface"
        disabled={disabled}
      />
      <span className="text-[12px] text-[var(--muted-foreground)]">
        三渠道共享统一草稿，切换渠道不会丢失未保存修改
      </span>
    </div>
  )
}
