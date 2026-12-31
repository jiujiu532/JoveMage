import * as React from 'react'
import { X } from 'lucide-react'
import { Dialog as SheetPrimitive } from 'radix-ui'
import { cn } from '@/lib/utils'

export const Sheet = SheetPrimitive.Root
export const SheetTrigger = SheetPrimitive.Trigger
export const SheetClose = SheetPrimitive.Close
export const SheetPortal = SheetPrimitive.Portal

export type SheetSide = 'top' | 'right' | 'bottom' | 'left'

export const SheetOverlay = React.forwardRef<
  React.ComponentRef<typeof SheetPrimitive.Overlay>,
  React.ComponentPropsWithoutRef<typeof SheetPrimitive.Overlay>
>(({ className, ...props }, ref) => (
  <SheetPrimitive.Overlay
    ref={ref}
    data-slot="sheet-overlay"
    className={cn(
      'fixed inset-0 z-50 bg-[var(--dialog-overlay)] backdrop-blur-[3px]',
      className,
    )}
    {...props}
  />
))
SheetOverlay.displayName = 'SheetOverlay'

const sheetSideClasses: Record<SheetSide, string> = {
  right:
    'inset-y-0 right-0 h-dvh w-[min(480px,100vw)] border-l border-[var(--border)]/90',
  left:
    'inset-y-0 left-0 h-dvh w-[min(280px,84vw)] border-r border-[var(--border)]/90',
  top:
    'inset-x-0 top-0 max-h-[85dvh] w-full rounded-b-2xl border-b border-[var(--border)]/90',
  bottom:
    'inset-x-0 bottom-0 max-h-[88dvh] w-full rounded-t-2xl border-t border-[var(--border)]/90 pb-[env(safe-area-inset-bottom,0px)]',
}

export interface SheetContentProps
  extends React.ComponentPropsWithoutRef<typeof SheetPrimitive.Content> {
  side?: SheetSide
  overlayClassName?: string
  showCloseButton?: boolean
  hideCloseButton?: boolean
  /** 移动端 bottom 抽屉顶部拖拽把柄，默认在 side="bottom" 时展示 */
  showHandle?: boolean
  closeLabel?: string
}

export const SheetContent = React.forwardRef<
  React.ComponentRef<typeof SheetPrimitive.Content>,
  SheetContentProps
>(
  (
    {
      className,
      overlayClassName,
      children,
      side = 'right',
      showCloseButton = true,
      hideCloseButton = false,
      showHandle = side === 'bottom',
      closeLabel = '关闭抽屉',
      ...props
    },
    ref,
  ) => {
    const shouldRenderClose = !hideCloseButton && showCloseButton
    return (
      <SheetPortal data-slot="sheet-portal">
        <SheetOverlay className={overlayClassName} />
        <SheetPrimitive.Content
          ref={ref}
          data-slot="sheet-content"
          data-side={side}
          className={cn(
            'fixed z-50 flex flex-col bg-[var(--popover)] text-[var(--popover-foreground)] shadow-[var(--elevation-dialog)] outline-none dark:border-white/[0.10] dark:ring-1 dark:ring-inset dark:ring-white/[0.04]',
            sheetSideClasses[side],
            className,
          )}
          {...props}
        >
          {side === 'bottom' && showHandle && (
            <div
              aria-hidden="true"
              data-slot="sheet-handle"
              className="mx-auto mt-2.5 mb-1 h-1 w-10 shrink-0 rounded-full bg-[var(--border-strong)]/80"
            />
          )}
          {children}
          {shouldRenderClose && (
            <SheetPrimitive.Close
              data-slot="sheet-close"
              aria-label={closeLabel}
              className="absolute right-3.5 top-3.5 inline-flex size-7 cursor-pointer items-center justify-center rounded-lg text-[var(--muted-foreground)]/85 transition-colors outline-none hover:bg-[var(--elevated)] hover:text-[var(--foreground)] focus-visible:ring-2 focus-visible:ring-[var(--focus-soft)] disabled:pointer-events-none"
            >
              <X className="size-4" strokeWidth={1.75} aria-hidden="true" />
            </SheetPrimitive.Close>
          )}
        </SheetPrimitive.Content>
      </SheetPortal>
    )
  },
)
SheetContent.displayName = 'SheetContent'

export function SheetHeader({
  className,
  ...props
}: React.HTMLAttributes<HTMLDivElement>) {
  return (
    <div
      data-slot="sheet-header"
      className={cn('flex flex-col gap-1.5 px-5 pt-4 pb-3', className)}
      {...props}
    />
  )
}

export function SheetFooter({
  className,
  ...props
}: React.HTMLAttributes<HTMLDivElement>) {
  return (
    <div
      data-slot="sheet-footer"
      className={cn(
        'mt-auto flex flex-col-reverse gap-2 border-t border-[var(--border)] px-5 py-3.5 pb-[calc(0.875rem+env(safe-area-inset-bottom,0px))] sm:flex-row sm:justify-end',
        className,
      )}
      {...props}
    />
  )
}

export const SheetTitle = React.forwardRef<
  React.ComponentRef<typeof SheetPrimitive.Title>,
  React.ComponentPropsWithoutRef<typeof SheetPrimitive.Title>
>(({ className, ...props }, ref) => (
  <SheetPrimitive.Title
    ref={ref}
    data-slot="sheet-title"
    className={cn(
      'text-[16px] leading-snug font-semibold tracking-[-0.01em] text-[var(--foreground)]',
      className,
    )}
    {...props}
  />
))
SheetTitle.displayName = 'SheetTitle'

export const SheetDescription = React.forwardRef<
  React.ComponentRef<typeof SheetPrimitive.Description>,
  React.ComponentPropsWithoutRef<typeof SheetPrimitive.Description>
>(({ className, ...props }, ref) => (
  <SheetPrimitive.Description
    ref={ref}
    data-slot="sheet-description"
    className={cn(
      'text-[12.5px] leading-relaxed text-[var(--muted-foreground)]',
      className,
    )}
    {...props}
  />
))
SheetDescription.displayName = 'SheetDescription'
