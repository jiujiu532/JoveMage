import type { MouseEvent } from 'react'
import { Moon, Sun } from 'lucide-react'
import { useTheme } from '@/hooks/useTheme'
import { cn } from '@/lib/utils'

function getClickOrigin(event: MouseEvent<HTMLButtonElement>) {
  if (event.clientX !== 0 || event.clientY !== 0) {
    return { x: event.clientX, y: event.clientY }
  }
  const rect = event.currentTarget.getBoundingClientRect()
  return { x: rect.left + rect.width / 2, y: rect.top + rect.height / 2 }
}

export function ThemeControl({ className }: { className?: string }) {
  const { resolved, setMode } = useTheme()
  const dark = resolved === 'dark'
  const label = dark ? '切换到暖棉纸浅色主题' : '切换到黑曜石暗色主题'
  const Icon = dark ? Sun : Moon

  return (
    <button
      type="button"
      onClick={(event) => setMode(dark ? 'light' : 'dark', getClickOrigin(event))}
      aria-label={label}
      title={label}
      className={cn(
        'inline-flex size-[34px] shrink-0 cursor-pointer items-center justify-center rounded-lg text-[var(--muted-foreground)] transition-colors hover:bg-[var(--hover)] hover:text-[var(--foreground)] pointer-coarse:size-10',
        className,
      )}
    >
      <Icon className="size-[17px]" aria-hidden="true" />
    </button>
  )
}
