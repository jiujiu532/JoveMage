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
  /** 同 icon，兼容 JoverReg SelectTrigger 属性名 */
  indicator?: 'chevron' | 'chevrons'
  size?: 'sm' | 'default'
  /** 非默认筛选激活态：点亮品牌细边并前置 6px 品牌主色圆点 */
  filtered?: boolean
}

export const SelectTrigger = React.forwardRef<
  React.ComponentRef<typeof SelectPrimitive.Trigger>,
  SelectTriggerProps
>(
  (
    {
      className,
      children,
      icon = 'chevron',
      indicator,
      size = 'default',
      filtered = false,
      ...props
    },
    ref,
  ) => {
    const resolvedIcon = indicator ?? icon
    return (
      <SelectPrimitive.Trigger
        ref={ref}
        data-slot="select-trigger"
        data-size={size}
        data-filtered={filtered ? 'true' : undefined}
        className={cn(
          'group/select-trigger inline-flex items-center justify-between gap-2 rounded-lg border border-[var(--border)] bg-[var(--card)] px-2.5 text-[13px] whitespace-nowrap text-[var(--foreground)] shadow-[var(--elevation-sm)] transition-[border-color,background-color,box-shadow] duration-150 outline-none cursor-pointer',
          'data-[size=default]:h-9 data-[size=sm]:h-8',
          'hover:border-[var(--border-strong)] data-[placeholder]:text-[var(--muted-foreground)]',
          'data-[filtered=true]:border-[var(--primary-ring)] data-[filtered=true]:bg-[var(--popover)]',
          'focus-visible:border-[var(--primary)] focus-visible:outline-none focus-visible:ring-[3px] focus-visible:ring-[var(--focus-soft)]',
          'data-[state=open]:border-[var(--primary)] data-[state=open]:bg-[var(--popover)] data-[state=open]:shadow-[0_0_0_3px_var(--focus-soft)]',
          'forced-colors:focus-visible:[outline:2px_solid_Highlight]',
          'disabled:cursor-not-allowed disabled:opacity-50 [&>span:not([data-slot=filter-dot])]:truncate',
          className,
        )}
        {...props}
      >
        {filtered && (
          <span
            aria-hidden="true"
            data-slot="filter-dot"
            className="size-1.5 shrink-0 rounded-full bg-[var(--primary)]"
          />
        )}
        {children}
        <SelectPrimitive.Icon asChild>
          {resolvedIcon === 'chevrons' ? (
            <ChevronsUpDown
              className="h-3.5 w-3.5 shrink-0 text-[var(--muted-foreground)] transition-colors group-hover/select-trigger:text-[var(--foreground)]"
              strokeWidth={1.75}
              aria-hidden="true"
            />
          ) : (
            <ChevronDown
              className="h-3.5 w-3.5 shrink-0 text-[var(--muted-foreground)] transition-[transform,color] duration-200 ease-out group-hover/select-trigger:text-[var(--foreground)] group-data-[state=open]/select-trigger:rotate-180 group-data-[state=open]/select-trigger:text-[var(--primary)]"
              strokeWidth={1.75}
              aria-hidden="true"
            />
          )}
        </SelectPrimitive.Icon>
      </SelectPrimitive.Trigger>
    )
  },
)
SelectTrigger.displayName = 'SelectTrigger'

export const SelectContent = React.forwardRef<
  React.ComponentRef<typeof SelectPrimitive.Content>,
  React.ComponentPropsWithoutRef<typeof SelectPrimitive.Content>
>(({ className, children, position = 'popper', sideOffset = 6, ...props }, ref) => (
  <SelectPrimitive.Portal>
    <SelectPrimitive.Content
      ref={ref}
      data-slot="select-content"
      position={position}
      sideOffset={sideOffset}
      className={cn(
        'z-[70] max-h-72 min-w-[var(--radix-select-trigger-width)] origin-[var(--radix-select-content-transform-origin)] overflow-hidden rounded-xl border border-[var(--border-strong)] bg-[var(--popover)] p-1 text-[var(--popover-foreground)] shadow-[var(--elevation-pop)] dark:border-white/[0.10] dark:ring-1 dark:ring-inset dark:ring-white/[0.04]',
        className,
      )}
      {...props}
    >
      <SelectPrimitive.Viewport className="dawm-scroll max-h-64 overflow-y-auto p-0.5">
        {children}
      </SelectPrimitive.Viewport>
    </SelectPrimitive.Content>
  </SelectPrimitive.Portal>
))
SelectContent.displayName = 'SelectContent'

export const SelectLabel = React.forwardRef<
  React.ComponentRef<typeof SelectPrimitive.Label>,
  React.ComponentPropsWithoutRef<typeof SelectPrimitive.Label>
>(({ className, ...props }, ref) => (
  <SelectPrimitive.Label
    ref={ref}
    data-slot="select-label"
    className={cn(
      'px-2.5 py-1.5 text-[11px] font-medium text-[var(--muted-foreground)]',
      className,
    )}
    {...props}
  />
))
SelectLabel.displayName = 'SelectLabel'

export const SelectItem = React.forwardRef<
  React.ComponentRef<typeof SelectPrimitive.Item>,
  React.ComponentPropsWithoutRef<typeof SelectPrimitive.Item>
>(({ className, children, ...props }, ref) => (
  <SelectPrimitive.Item
    ref={ref}
    data-slot="select-item"
    className={cn(
      'relative flex w-full cursor-pointer select-none items-center rounded-lg py-1.5 pl-2.5 pr-8 text-[13px] text-[var(--foreground)] outline-none transition-colors duration-100',
      'focus:bg-[var(--elevated)] focus:text-[var(--foreground)]',
      'data-[state=checked]:bg-[var(--primary-soft)] data-[state=checked]:font-medium data-[state=checked]:text-[var(--primary-text)]',
      'data-[disabled]:pointer-events-none data-[disabled]:opacity-40',
      className,
    )}
    {...props}
  >
    <SelectPrimitive.ItemText>{children}</SelectPrimitive.ItemText>
    <span className="pointer-events-none absolute right-2 flex h-4 w-4 items-center justify-center">
      <SelectPrimitive.ItemIndicator>
        <Check
          className="h-3.5 w-3.5 text-[var(--primary)]"
          strokeWidth={1.75}
        />
      </SelectPrimitive.ItemIndicator>
    </span>
  </SelectPrimitive.Item>
))
SelectItem.displayName = 'SelectItem'

export const SelectSeparator = React.forwardRef<
  React.ComponentRef<typeof SelectPrimitive.Separator>,
  React.ComponentPropsWithoutRef<typeof SelectPrimitive.Separator>
>(({ className, ...props }, ref) => (
  <SelectPrimitive.Separator
    ref={ref}
    data-slot="select-separator"
    className={cn('pointer-events-none -mx-1 my-1 h-px bg-[var(--border)]', className)}
    {...props}
  />
))
SelectSeparator.displayName = 'SelectSeparator'
