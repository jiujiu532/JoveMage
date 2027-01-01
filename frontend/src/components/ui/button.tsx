import * as React from 'react'
import { cva, type VariantProps } from 'class-variance-authority'
import { Slot } from 'radix-ui'
import { cn } from '@/lib/utils'

const buttonVariants = cva(
  'inline-flex shrink-0 items-center justify-center gap-2 whitespace-nowrap rounded-lg text-[13px] font-medium transition-[color,background-color,border-color,box-shadow,transform] duration-150 cursor-pointer select-none outline-none focus-visible:border-[var(--ring)] focus-visible:ring-[3px] focus-visible:ring-[var(--focus-soft)] enabled:active:scale-[0.98] disabled:cursor-not-allowed disabled:opacity-50 aria-invalid:border-[var(--err)] aria-invalid:ring-[var(--err-soft)] [&_svg]:pointer-events-none [&_svg]:shrink-0',
  {
    variants: {
      variant: {
        primary:
          'border border-transparent bg-[var(--primary)] text-[var(--primary-foreground)] shadow-[var(--elevation-sm)] enabled:hover:bg-[var(--primary-hover)] disabled:opacity-100 disabled:border-[var(--border-strong)]/70 disabled:bg-[color-mix(in_srgb,var(--muted)_78%,var(--canvas))] disabled:text-[var(--muted-foreground)] disabled:shadow-none',
        default:
          'border border-transparent bg-[var(--primary)] text-[var(--primary-foreground)] shadow-[var(--elevation-sm)] enabled:hover:bg-[var(--primary-hover)] disabled:opacity-100 disabled:border-[var(--border-strong)]/70 disabled:bg-[color-mix(in_srgb,var(--muted)_78%,var(--canvas))] disabled:text-[var(--muted-foreground)] disabled:shadow-none',
        secondary:
          'bg-[var(--card)] text-[var(--foreground)] border border-[var(--border)] shadow-[var(--elevation-sm)] enabled:hover:bg-[var(--elevated)] enabled:hover:border-[var(--border-strong)]',
        outline:
          'bg-[var(--card)] text-[var(--foreground)] border border-[var(--border)] shadow-[var(--elevation-sm)] enabled:hover:bg-[var(--elevated)] enabled:hover:border-[var(--border-strong)]',
        ghost:
          'bg-transparent text-[var(--muted-foreground)] enabled:hover:bg-[var(--elevated)] enabled:hover:text-[var(--foreground)]',
        subtle:
          'bg-[var(--primary-soft)] text-[var(--primary-text)] border border-[var(--primary-soft-border)] enabled:hover:bg-[var(--primary-soft)]/80',
        destructive:
          'bg-[var(--destructive)] text-[var(--destructive-foreground)] shadow-[var(--elevation-sm)] enabled:hover:bg-[var(--destructive)]/90 focus-visible:ring-[var(--err-soft)]',
        'danger-ghost':
          'bg-transparent border border-transparent text-[var(--err-text)] enabled:hover:bg-[var(--err-soft)] enabled:hover:border-[var(--err)]/25',
        link: 'text-[var(--primary)] underline-offset-4 enabled:hover:underline active:scale-100',
      },
      size: {
        default: 'h-9 px-3.5 text-[13px]',
        xs: 'h-6 gap-1 rounded-md px-2 text-[11.5px]',
        sm: 'h-8 px-2.5 text-[12px] rounded-md',
        md: 'h-9 px-3.5 text-[13px]',
        lg: 'h-10 px-4 text-[14px]',
        icon: 'h-9 w-9 p-0 pointer-coarse:min-w-10',
        'icon-xs': 'h-6 w-6 p-0 rounded-md pointer-coarse:min-w-10',
        'icon-sm': 'h-8 w-8 p-0 rounded-md pointer-coarse:min-w-10',
        'icon-lg': 'h-10 w-10 p-0 pointer-coarse:min-w-10',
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
  (
    {
      className,
      variant = 'secondary',
      size = 'md',
      asChild = false,
      type = 'button',
      ...props
    },
    ref,
  ) => {
    const Comp = asChild ? Slot.Root : 'button'
    return (
      <Comp
        ref={ref}
        data-slot="button"
        data-variant={variant}
        data-size={size}
        type={asChild ? undefined : type}
        className={cn(buttonVariants({ variant, size, className }))}
        {...props}
      />
    )
  },
)
Button.displayName = 'Button'
