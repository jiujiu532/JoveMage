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

/**
 * 顶栏主题一键直切按钮（34×34 无框通透热区，悬停微边框）：
 * 太阳 ↔ 月亮双图标叠放 + 弹簧旋转缩放过渡，点击从光标位置触发 View Transitions 圆形扩散。
 */
export function ThemeControl({ className }: { className?: string }) {
  const { resolved, setMode } = useTheme()
  const dark = resolved === 'dark'
  const label = dark ? '切换到暖棉纸浅色主题' : '切换到黑曜石暗色主题'

  return (
    <button
      type="button"
      data-slot="theme-toggle"
      onClick={(event) =>
        setMode(dark ? 'light' : 'dark', getClickOrigin(event))
      }
      aria-label={label}
      aria-pressed={dark}
      title={label}
      className={cn(
        'relative inline-flex size-[34px] shrink-0 cursor-pointer items-center justify-center rounded-lg border border-transparent text-[var(--muted-foreground)] transition-colors hover:border-[var(--border)] hover:bg-[var(--hover)] hover:text-[var(--foreground)] pointer-coarse:size-10',
        className,
      )}
    >
      <Sun
        strokeWidth={1.75}
        aria-hidden="true"
        className={cn(
          'size-4 transition-transform duration-200 ease-[var(--dk-spring,cubic-bezier(0.34,1.56,0.64,1))]',
          dark ? '-rotate-90 scale-0' : 'rotate-0 scale-100',
        )}
      />
      <Moon
        strokeWidth={1.75}
        aria-hidden="true"
        className={cn(
          'absolute size-4 transition-transform duration-200 ease-[var(--dk-spring,cubic-bezier(0.34,1.56,0.64,1))]',
          dark ? 'rotate-0 scale-100' : 'rotate-90 scale-0',
        )}
      />
    </button>
  )
}
