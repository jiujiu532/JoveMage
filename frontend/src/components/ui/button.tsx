import * as React from 'react'
import { cva, type VariantProps } from 'class-variance-authority'
import { Slot } from 'radix-ui'
import { cn } from '@/lib/utils'

const buttonVariants = cva(
  'inline-flex items-center justify-center gap-2 whitespace-nowrap rounded-lg text-[13px] font-medium transition-colors cursor-pointer select-none disabled:pointer-events-none disabled:opacity-50 [&_svg]:pointer-events-none [&_svg]:shrink-0',
  {
    variants: {
      variant: {
        primary:
          'bg-[var(--primary-solid)] text-[var(--primary-solid-foreground)] shadow-[var(--shadow-sm)] hover:bg-[var(--primary-solid-hover)]',
        secondary:
          'bg-[var(--elevated)] text-[var(--foreground)] border border-[var(--border)] hover:bg-[var(--hover)] hover:border-[var(--border-strong)]',
        outline:
          'bg-transparent text-[var(--foreground)] border border-[var(--border)] hover:bg-[var(--elevated)] hover:border-[var(--border-strong)]',
        ghost:
          'bg-transparent text-[var(--muted-foreground)] hover:bg-[var(--elevated)] hover:text-[var(--foreground)]',
        subtle:
          'bg-[var(--primary-soft)] text-[var(--primary-text)] border border-[var(--primary-soft-border)] hover:bg-[var(--primary-soft)]/80',
        destructive:
          'bg-[var(--status-abnormal-bg)] text-[var(--status-abnormal)] border border-[var(--status-abnormal-border)] hover:opacity-90',
      },
      size: {
        sm: 'h-8 px-2.5 text-[12px] rounded-md',
        md: 'h-9 px-3.5 text-[13px]',
        lg: 'h-10 px-4 text-[14px]',
        icon: 'h-9 w-9 p-0',
        'icon-sm': 'h-8 w-8 p-0 rounded-md',
      },
    },
    defaultVariants: {
      variant: 'secondary',
      size: 'md',
    },
  },
)

export interface ButtonProps
  extends React.ButtonHTMLAttributes<HTMLButtonElement>,
    VariantProps<typeof buttonVariants> {
  asChild?: boolean
}

export const Button = React.forwardRef<HTMLButtonElement, ButtonProps>(
  ({ className, variant, size, asChild = false, type = 'button', ...props }, ref) => {
    const Comp = asChild ? Slot.Root : 'button'
    return (
      <Comp
        ref={ref}
        type={asChild ? undefined : type}
        className={cn(buttonVariants({ variant, size, className }))}
        {...props}
      />
    )
  },
)
Button.displayName = 'Button'
