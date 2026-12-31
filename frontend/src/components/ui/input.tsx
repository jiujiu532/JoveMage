import * as React from 'react'
import { cn } from '@/lib/utils'

export type InputProps = React.InputHTMLAttributes<HTMLInputElement>

export const Input = React.forwardRef<HTMLInputElement, InputProps>(
  ({ className, type = 'text', ...props }, ref) => {
    return (
      <input
        ref={ref}
        type={type}
        data-slot="input"
        className={cn(
          'flex h-9 w-full min-w-0 rounded-lg border border-[var(--border)] bg-[var(--canvas)]/55 px-3 py-1.5 text-[13px] text-[var(--foreground)] shadow-[var(--elevation-sm)] transition-[border-color,background-color,box-shadow] duration-150 outline-none dark:bg-[var(--input-bg,rgba(242,243,247,0.05))]',
          'placeholder:text-[var(--subtle-foreground)] selection:bg-[var(--primary)] selection:text-[var(--primary-foreground)]',
          'file:inline-flex file:h-7 file:border-0 file:bg-transparent file:text-[13px] file:font-medium file:text-[var(--foreground)]',
          'hover:border-[var(--border-strong)] focus-visible:border-[var(--primary)] focus-visible:outline-none focus-visible:ring-[3px] focus-visible:ring-[var(--focus-soft)] forced-colors:focus-visible:[outline:2px_solid_Highlight]',
          'aria-invalid:border-[var(--err)] aria-invalid:ring-[var(--err-soft)]',
          'disabled:pointer-events-none disabled:cursor-not-allowed disabled:opacity-50',
          className,
        )}
        {...props}
      />
    )
  },
)
Input.displayName = 'Input'
