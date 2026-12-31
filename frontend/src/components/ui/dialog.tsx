import * as React from 'react'
import { X } from 'lucide-react'
import { Dialog as DialogPrimitive } from 'radix-ui'
import { cn } from '@/lib/utils'

export const Dialog = DialogPrimitive.Root
export const DialogTrigger = DialogPrimitive.Trigger
export const DialogPortal = DialogPrimitive.Portal
export const DialogClose = DialogPrimitive.Close

export const DialogOverlay = React.forwardRef<
  React.ComponentRef<typeof DialogPrimitive.Overlay>,
  React.ComponentPropsWithoutRef<typeof DialogPrimitive.Overlay>
>(({ className, ...props }, ref) => (
  <DialogPrimitive.Overlay
    ref={ref}
    data-slot="dialog-overlay"
    className={cn(
      'fixed inset-0 z-50 bg-[var(--dialog-overlay)] backdrop-blur-[3px]',
      className,
    )}
    {...props}
  />
))
DialogOverlay.displayName = 'DialogOverlay'

export type DialogSide = 'center' | 'right' | 'left' | 'bottom' | 'top'

const sideClasses: Record<DialogSide, string> = {
  center:
    'fixed left-1/2 top-1/2 z-50 w-[min(480px,calc(100vw-24px))] -translate-x-1/2 -translate-y-1/2 rounded-2xl border border-[var(--border)]/90 bg-[var(--popover)] p-5 text-[var(--popover-foreground)] shadow-[var(--elevation-dialog)] dark:border-white/[0.10] dark:ring-1 dark:ring-inset dark:ring-white/[0.04]',
  right:
    'fixed inset-y-0 right-0 z-50 flex h-dvh w-[min(460px,100vw)] flex-col border-l border-[var(--border)]/90 bg-[var(--popover)] text-[var(--popover-foreground)] shadow-[var(--elevation-dialog)] dark:border-white/[0.10] dark:ring-1 dark:ring-inset dark:ring-white/[0.04]',
  left:
    'fixed inset-y-0 left-0 z-50 flex h-dvh w-[min(272px,84vw)] flex-col border-r border-[var(--border)]/90 bg-[var(--popover)] text-[var(--popover-foreground)] shadow-[var(--elevation-dialog)] dark:border-white/[0.10] dark:ring-1 dark:ring-inset dark:ring-white/[0.04]',
  bottom:
    'fixed inset-x-0 bottom-0 z-50 flex max-h-[85dvh] w-full flex-col rounded-t-2xl border-t border-[var(--border)]/90 bg-[var(--popover)] pb-[env(safe-area-inset-bottom,0px)] text-[var(--popover-foreground)] shadow-[var(--elevation-dialog)] dark:border-white/[0.10] dark:ring-1 dark:ring-inset dark:ring-white/[0.04]',
  top:
    'fixed inset-x-0 top-0 z-50 flex max-h-[85dvh] w-full flex-col rounded-b-2xl border-b border-[var(--border)]/90 bg-[var(--popover)] text-[var(--popover-foreground)] shadow-[var(--elevation-dialog)] dark:border-white/[0.10] dark:ring-1 dark:ring-inset dark:ring-white/[0.04]',
}

export interface DialogContentProps
  extends React.ComponentPropsWithoutRef<typeof DialogPrimitive.Content> {
  side?: DialogSide
  overlayClassName?: string
  /** 移动端 bottom 抽屉顶部拖拽把柄，默认在 side="bottom" 时展示 */
  showHandle?: boolean
  hideCloseButton?: boolean
  showCloseButton?: boolean
}

export const DialogContent = React.forwardRef<
  React.ComponentRef<typeof DialogPrimitive.Content>,
  DialogContentProps
>(
  (
    {
      className,
      overlayClassName,
      children,
      side = 'center',
      showHandle = side === 'bottom',
      hideCloseButton = false,
      showCloseButton = true,
      ...props
    },
    ref,
  ) => {
    const shouldRenderClose = !hideCloseButton && showCloseButton
    return (
      <DialogPortal data-slot="dialog-portal">
        <DialogOverlay className={overlayClassName} />
        <DialogPrimitive.Content
          ref={ref}
          data-slot="dialog-content"
          data-side={side}
          className={cn(sideClasses[side], 'outline-none', className)}
          {...props}
        >
          {side === 'bottom' && showHandle && (
            <div
              aria-hidden="true"
              data-slot="dialog-handle"
              className="mx-auto mt-2.5 mb-1 h-1 w-10 shrink-0 rounded-full bg-[var(--border-strong)]"
            />
          )}
          {children}
          {shouldRenderClose && (
            <DialogPrimitive.Close
              data-slot="dialog-close"
              aria-label="关闭弹窗"
              className="absolute right-3.5 top-3.5 inline-flex size-7 cursor-pointer items-center justify-center rounded-lg text-[var(--muted-foreground)]/85 transition-colors outline-none hover:bg-[var(--elevated)] hover:text-[var(--foreground)] focus-visible:ring-2 focus-visible:ring-[var(--focus-soft)] disabled:pointer-events-none"
            >
              <X className="size-4" strokeWidth={1.75} aria-hidden="true" />
            </DialogPrimitive.Close>
          )}
        </DialogPrimitive.Content>
      </DialogPortal>
    )
  },
)
DialogContent.displayName = 'DialogContent'

export function DialogHeader({
  className,
  ...props
}: React.HTMLAttributes<HTMLDivElement>) {
  return (
    <div
      data-slot="dialog-header"
      className={cn('flex flex-col gap-1.5 text-left', className)}
      {...props}
    />
  )
}

export function DialogFooter({
  className,
  ...props
}: React.HTMLAttributes<HTMLDivElement>) {
  return (
    <div
      data-slot="dialog-footer"
      className={cn(
        'flex flex-col-reverse gap-2 sm:flex-row sm:justify-end',
        className,
      )}
      {...props}
    />
  )
}

export const DialogTitle = React.forwardRef<
  React.ComponentRef<typeof DialogPrimitive.Title>,
  React.ComponentPropsWithoutRef<typeof DialogPrimitive.Title>
>(({ className, ...props }, ref) => (
  <DialogPrimitive.Title
    ref={ref}
    data-slot="dialog-title"
    className={cn(
      'text-[16px] leading-snug font-semibold tracking-[-0.01em] text-[var(--foreground)]',
      className,
    )}
    {...props}
  />
))
DialogTitle.displayName = 'DialogTitle'

export const DialogDescription = React.forwardRef<
  React.ComponentRef<typeof DialogPrimitive.Description>,
  React.ComponentPropsWithoutRef<typeof DialogPrimitive.Description>
>(({ className, ...props }, ref) => (
  <DialogPrimitive.Description
    ref={ref}
    data-slot="dialog-description"
    className={cn(
      'text-[12.5px] leading-relaxed text-[var(--muted-foreground)]',
      className,
    )}
    {...props}
  />
))
DialogDescription.displayName = 'DialogDescription'
