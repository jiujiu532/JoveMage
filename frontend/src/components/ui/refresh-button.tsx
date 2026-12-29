import { useState } from 'react'
import { RefreshCw } from 'lucide-react'

interface RefreshButtonProps {
  label: string
  disabled?: boolean
  onRefresh: () => Promise<unknown>
}

/** 只反馈用户发起的读刷新；后台加载不驱动图标。 */
export function RefreshButton({ label, disabled, onRefresh }: RefreshButtonProps) {
  const [refreshing, setRefreshing] = useState(false)

  async function refresh() {
    if (refreshing || disabled) return
    setRefreshing(true)
    try {
      await onRefresh()
    } finally {
      setRefreshing(false)
    }
  }

  return (
    <button
      type="button"
      aria-label={label}
      title={label}
      aria-busy={refreshing}
      disabled={disabled || refreshing}
      onClick={refresh}
      className="inline-flex size-[28px] shrink-0 cursor-pointer items-center justify-center rounded-[8px] text-[var(--muted-foreground)] transition-colors enabled:hover:bg-[var(--hover)] enabled:hover:text-[var(--foreground)] disabled:cursor-default"
    >
      <RefreshCw size={14} aria-hidden="true" className={refreshing ? 'motion-safe:animate-[spin_780ms_linear_infinite]' : undefined} />
    </button>
  )
}
