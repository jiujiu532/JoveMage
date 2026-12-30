import * as React from 'react'
import { Check, ChevronDown, ChevronsUpDown } from 'lucide-react'
import { Select as SelectPrimitive } from 'radix-ui'
import { cn } from '@/lib/utils'

export const Select = SelectPrimitive.Root
export const SelectGroup = SelectPrimitive.Group
export const SelectValue = SelectPrimitive.Value

export interface SelectTriggerProps
  extends React.ComponentPropsWithoutRef<typeof SelectPrimitive.Trigger> {
  /** 右侧指示图标：默认 chevron 展开旋转 180°，chevrons 用于分页页长等稳态上下双箭头 */
  icon?: 'chevron' | 'chevrons'
}

export const SelectTrigger = React.forwardRef<
  React.ComponentRef<typeof SelectPrimitive.Trigger>,
  SelectTriggerProps
>(({ className, children, icon = 'chevron', ...props }, ref) => (
  <SelectPrimitive.Trigger
    ref={ref}
    className={cn(
      'inline-flex h-9 items-center justify-between gap-2 rounded-lg border border-[var(--border)] bg-[var(--card)] px-3 text-[13px] text-[var(--foreground)] transition-colors cursor-pointer',
      'hover:border-[var(--border-strong)] data-[placeholder]:text-[var(--muted-foreground)]',
      'disabled:cursor-not-allowed disabled:opacity-50 [&>span]:truncate',
      className,
    )}
    {...props}
  >
    {children}
    <SelectPrimitive.Icon asChild>
      {icon === 'chevrons' ? (
        <ChevronsUpDown
          className="h-3.5 w-3.5 shrink-0 text-[var(--muted-foreground)]"
          aria-hidden="true"
        />
      ) : (
        <ChevronDown
          className="h-3.5 w-3.5 shrink-0 text-[var(--muted-foreground)] transition-transform duration-150 [[data-state=open]>&]:rotate-180"
          aria-hidden="true"
        />
      )}
    </SelectPrimitive.Icon>
  </SelectPrimitive.Trigger>
))
SelectTrigger.displayName = 'SelectTrigger'

export const SelectContent = React.forwardRef<
  React.ComponentRef<typeof SelectPrimitive.Content>,
  React.ComponentPropsWithoutRef<typeof SelectPrimitive.Content>
>(({ className, children, position = 'popper', ...props }, ref) => (
  <SelectPrimitive.Portal>
    <SelectPrimitive.Content
      ref={ref}
      position={position}
      sideOffset={6}
      className={cn(
        'z-[70] max-h-72 min-w-[var(--radix-select-trigger-width)] overflow-hidden rounded-xl border border-[var(--border-strong)] bg-[var(--popover)] p-1 text-[var(--foreground)] shadow-[var(--shadow-md)]',
        'origin-[var(--radix-select-content-transform-origin)] data-[state=open]:animate-[dk-pop-in_160ms_var(--dk-ease)_both] data-[state=closed]:animate-[dk-pop-out_120ms_ease-in_both]',
        className,
      )}
      {...props}
    >
      <SelectPrimitive.Viewport className="console-scroll max-h-64 overflow-y-auto p-0.5">
        {children}
      </SelectPrimitive.Viewport>
    </SelectPrimitive.Content>
  </SelectPrimitive.Portal>
))
SelectContent.displayName = 'SelectContent'

export const SelectItem = React.forwardRef<
  React.ComponentRef<typeof SelectPrimitive.Item>,
  React.ComponentPropsWithoutRef<typeof SelectPrimitive.Item>
>(({ className, children, ...props }, ref) => (
  <SelectPrimitive.Item
    ref={ref}
    className={cn(
      'relative flex w-full cursor-pointer select-none items-center rounded-md py-1.5 pl-2.5 pr-8 text-[13px] text-[var(--foreground)] outline-none transition-colors',
      'focus:bg-[var(--elevated)] data-[state=checked]:font-medium data-[state=checked]:text-[var(--primary-text)]',
      'data-[disabled]:pointer-events-none data-[disabled]:opacity-40',
      className,
    )}
    {...props}
  >
    <SelectPrimitive.ItemText>{children}</SelectPrimitive.ItemText>
    <span className="pointer-events-none absolute right-2 flex h-4 w-4 items-center justify-center">
      <SelectPrimitive.ItemIndicator>
        <Check className="h-3.5 w-3.5 text-[var(--primary)]" />
      </SelectPrimitive.ItemIndicator>
    </span>
  </SelectPrimitive.Item>
))
SelectItem.displayName = 'SelectItem'
