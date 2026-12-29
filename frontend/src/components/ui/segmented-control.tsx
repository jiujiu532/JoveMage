import * as React from 'react'
import { cn } from '@/lib/utils'

export interface SegmentedOption<T extends string> {
  value: T
  label: string
  icon?: React.ComponentType<{ className?: string }>
}

export interface SegmentedControlProps<T extends string> {
  value: T
  onValueChange: (next: T) => void
  options: readonly SegmentedOption<T>[]
  ariaLabel: string
  size?: 'sm' | 'xs'
  className?: string
}

/**
 * DawmUI 浅面滑块分段选择器（.dk-seg surface 变体）：
 * 内凹暖石轨道 + 浮起浅面选中块 + 品牌主色激活态，全站周期/图表/视图切换统一复用。
 */
export function SegmentedControl<T extends string>({
  value,
  onValueChange,
  options,
  ariaLabel,
  size = 'sm',
  className,
}: SegmentedControlProps<T>) {
  return (
    <div
      role="group"
      aria-label={ariaLabel}
      className={cn(
        'inline-flex w-fit items-center rounded-[9px] border border-[var(--border)] bg-[var(--seg-track)] p-[2.5px]',
        className,
      )}
    >
      {options.map((option) => {
        const active = option.value === value
        const Icon = option.icon
        return (
          <button
            key={option.value}
            type="button"
            aria-pressed={active}
            onClick={() => onValueChange(option.value)}
            className={cn(
              'inline-flex items-center justify-center gap-1.5 rounded-[6.5px] font-medium transition-all duration-150 cursor-pointer select-none whitespace-nowrap',
              size === 'xs' ? 'h-[24px] px-2.5 text-[12px]' : 'h-[27px] px-3 text-[12.5px]',
              active
                ? 'border border-[var(--seg-thumb-border)] bg-[var(--seg-thumb)] text-[var(--primary-text)] shadow-[var(--shadow-sm)]'
                : 'border border-transparent text-[var(--muted-foreground)] hover:text-[var(--foreground)]',
            )}
          >
            {Icon && (
              <Icon
                className={cn(
                  'h-3.5 w-3.5 shrink-0',
                  active && 'text-[var(--primary)]',
                )}
                aria-hidden="true"
              />
            )}
            <span>{option.label}</span>
          </button>
        )
      })}
    </div>
  )
}
