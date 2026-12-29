import * as React from 'react'
import { cva, type VariantProps } from 'class-variance-authority'
import { cn } from '@/lib/utils'

/**
 * DawmUI 表内/行内语义徽章（.dk-badge 规范）：
 * 22px 高度、6px 轻圆角、无边框柔底 + ≥4.5:1 语义深字，消除冗余外框杂讯。
 */
const badgeVariants = cva(
  'inline-flex h-[22px] w-fit shrink-0 items-center gap-1 rounded-[6px] px-2 text-[12px] font-medium leading-none whitespace-nowrap num-tabular',
  {
    variants: {
      variant: {
        neutral: 'bg-[var(--status-disabled-bg)] text-[var(--status-disabled)]',
        primary: 'bg-[var(--primary-soft)] text-[var(--primary-text)]',
        info: 'bg-[var(--status-info-bg)] text-[var(--status-info)]',
        normal: 'bg-[var(--status-normal-bg)] text-[var(--status-normal)]',
        limited: 'bg-[var(--status-limited-bg)] text-[var(--status-limited)]',
        abnormal: 'bg-[var(--status-abnormal-bg)] text-[var(--status-abnormal)]',
        disabled:
          'bg-[var(--status-disabled-bg)] text-[var(--status-disabled)]',
      },
    },
    defaultVariants: {
      variant: 'neutral',
    },
  },
)

export interface BadgeProps
  extends React.HTMLAttributes<HTMLSpanElement>,
    VariantProps<typeof badgeVariants> {}

export function Badge({ className, variant, ...props }: BadgeProps) {
  return (
    <span className={cn(badgeVariants({ variant }), className)} {...props} />
  )
}
