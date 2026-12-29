import * as React from 'react'
import { Check, Minus } from 'lucide-react'
import { Checkbox as CheckboxPrimitive } from 'radix-ui'
import { cn } from '@/lib/utils'

export type CheckboxProps = React.ComponentPropsWithoutRef<
  typeof CheckboxPrimitive.Root
>

export const Checkbox = React.forwardRef<
  React.ComponentRef<typeof CheckboxPrimitive.Root>,
  CheckboxProps
>(({ className, checked, ...props }, ref) => (
  <CheckboxPrimitive.Root
    ref={ref}
    checked={checked}
    className={cn(
      'peer inline-flex h-4 w-4 shrink-0 items-center justify-center rounded-[5px] border border-[var(--border-strong)] bg-[var(--card)] transition-colors cursor-pointer',
      'data-[state=checked]:border-[var(--primary-solid)] data-[state=checked]:bg-[var(--primary-solid)] data-[state=checked]:text-[var(--primary-solid-foreground)]',
      'data-[state=indeterminate]:border-[var(--primary-solid)] data-[state=indeterminate]:bg-[var(--primary-solid)] data-[state=indeterminate]:text-[var(--primary-solid-foreground)]',
      'disabled:cursor-not-allowed disabled:opacity-50',
      className,
    )}
    {...props}
  >
    <CheckboxPrimitive.Indicator className="flex items-center justify-center text-current">
      {checked === 'indeterminate' ? (
        <Minus className="h-3 w-3 stroke-[2.75]" />
      ) : (
        <Check className="h-3 w-3 stroke-[2.75]" />
      )}
    </CheckboxPrimitive.Indicator>
  </CheckboxPrimitive.Root>
))
Checkbox.displayName = 'Checkbox'
