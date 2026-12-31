import * as React from 'react'
import { Tooltip as TooltipPrimitive } from 'radix-ui'
import { cn } from '@/lib/utils'

const TooltipProviderPresenceContext = React.createContext(false)

export function TooltipProvider({
  children,
  ...props
}: React.ComponentPropsWithoutRef<typeof TooltipPrimitive.Provider>) {
  return (
    <TooltipProviderPresenceContext.Provider value={true}>
      <TooltipPrimitive.Provider {...props}>{children}</TooltipPrimitive.Provider>
    </TooltipProviderPresenceContext.Provider>
  )
}

/**
 * 复用外层全局 TooltipProvider（如 App.tsx），零嵌套；
 * 仅在未包裹 Provider 的孤立测试场景下透明兜底，避免 Radix 抛错。
 */
export function Tooltip(
  props: React.ComponentPropsWithoutRef<typeof TooltipPrimitive.Root>,
) {
  const hasProvider = React.useContext(TooltipProviderPresenceContext)
  if (hasProvider) {
    return <TooltipPrimitive.Root {...props} />
  }
  return (
    <TooltipPrimitive.Provider delayDuration={0}>
      <TooltipPrimitive.Root {...props} />
    </TooltipPrimitive.Provider>
  )
}

export const TooltipTrigger = TooltipPrimitive.Trigger

export const TooltipContent = React.forwardRef<
  React.ComponentRef<typeof TooltipPrimitive.Content>,
  React.ComponentPropsWithoutRef<typeof TooltipPrimitive.Content>
>(({ className, sideOffset = 6, ...props }, ref) => (
  <TooltipPrimitive.Portal>
    <TooltipPrimitive.Content
      ref={ref}
      sideOffset={sideOffset}
      className={cn(
        'z-[80] rounded-lg border border-[var(--border-strong)] bg-[var(--popover)] px-2.5 py-1 text-[12px] font-medium text-[var(--foreground)] shadow-[var(--shadow-sm)]',
        className,
      )}
      {...props}
    />
  </TooltipPrimitive.Portal>
))
TooltipContent.displayName = 'TooltipContent'
