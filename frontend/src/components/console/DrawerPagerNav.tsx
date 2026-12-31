import { ArrowDown, ArrowUp } from 'lucide-react'
import type { DrawerPagerState } from '@/hooks/useDrawerPager'
import { cn } from '@/lib/utils'

export interface DrawerPagerNavProps {
  /** 本页连续翻阅状态；为空或无有效位置时不渲染。 */
  readonly pager: DrawerPagerState | null | undefined
  readonly className?: string
}

/**
 * 抽屉顶部轻量本页连续翻阅控件：
 * 展示「当前/总数」位置指示（tabular-nums）与上一条/下一条图标按钮（提示 Alt+↑ / Alt+↓）。
 */
export function DrawerPagerNav({ pager, className }: DrawerPagerNavProps) {
  if (!pager || pager.index < 0 || pager.total <= 0) return null

  const prevLabel = '上一条 (Alt+↑)'
  const nextLabel = '下一条 (Alt+↓)'

  return (
    <div
      role="group"
      aria-label="翻阅本页记录"
      data-slot="drawer-pager-nav"
      className={cn(
        'inline-flex shrink-0 items-center gap-0.5 rounded-lg border border-[var(--border)] bg-[var(--elevated)]/55 px-1 py-0.5',
        className,
      )}
    >
      <span
        data-slot="drawer-pager-position"
        className="num-tabular px-1.5 text-[11.5px] font-medium text-[var(--muted-foreground)] select-none"
      >
        {pager.index + 1}/{pager.total}
      </span>
      <button
        type="button"
        disabled={!pager.canPrev}
        onClick={pager.goPrev}
        aria-label={prevLabel}
        title={prevLabel}
        className="inline-flex size-6 cursor-pointer items-center justify-center rounded-md text-[var(--muted-foreground)] transition-colors outline-none hover:bg-[var(--hover)] hover:text-[var(--foreground)] focus-visible:ring-2 focus-visible:ring-[var(--focus-ring)] disabled:pointer-events-none disabled:opacity-35"
      >
        <ArrowUp className="size-3.5" strokeWidth={1.75} aria-hidden="true" />
      </button>
      <button
        type="button"
        disabled={!pager.canNext}
        onClick={pager.goNext}
        aria-label={nextLabel}
        title={nextLabel}
        className="inline-flex size-6 cursor-pointer items-center justify-center rounded-md text-[var(--muted-foreground)] transition-colors outline-none hover:bg-[var(--hover)] hover:text-[var(--foreground)] focus-visible:ring-2 focus-visible:ring-[var(--focus-ring)] disabled:pointer-events-none disabled:opacity-35"
      >
        <ArrowDown className="size-3.5" strokeWidth={1.75} aria-hidden="true" />
      </button>
    </div>
  )
}
