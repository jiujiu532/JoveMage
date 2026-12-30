import * as React from 'react'
import { Popover as PopoverPrimitive } from 'radix-ui'
import { cn } from '@/lib/utils'

export const Popover = PopoverPrimitive.Root
export const PopoverTrigger = PopoverPrimitive.Trigger
export const PopoverAnchor = PopoverPrimitive.Anchor

export const PopoverContent = React.forwardRef<
  React.ComponentRef<typeof PopoverPrimitive.Content>,
  React.ComponentPropsWithoutRef<typeof PopoverPrimitive.Content>
>(({ className, align = 'end', sideOffset = 8, ...props }, ref) => (
  <PopoverPrimitive.Portal>
    <PopoverPrimitive.Content
      ref={ref}
      align={align}
      sideOffset={sideOffset}
      className={cn(
        'z-[65] w-72 rounded-xl border border-[var(--border-strong)] bg-[var(--popover)] p-3 text-[var(--foreground)] shadow-[var(--shadow-md)] outline-none',
        'origin-[var(--radix-popover-content-transform-origin)] data-[state=open]:animate-[dk-pop-in_160ms_var(--dk-ease)_both] data-[state=closed]:animate-[dk-pop-out_120ms_ease-in_both]',
        className,
      )}
      {...props}
    />
  </PopoverPrimitive.Portal>
))
PopoverContent.displayName = 'PopoverContent'
