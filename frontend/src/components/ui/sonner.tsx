import type { CSSProperties } from 'react'
import {
  CircleCheckIcon,
  InfoIcon,
  Loader2Icon,
  OctagonXIcon,
  TriangleAlertIcon,
} from 'lucide-react'
import { Toaster as Sonner, type ToasterProps } from 'sonner'
import { useTheme } from '@/hooks/useTheme'

/**
 * 全局统一 Toast 容器（对齐 JoverReg / DawmUI v4.4）：
 * 顶部居中 40px 自适应微磨砂胶囊浮层 + 20px 语义圆环图标 + 语义细边框。
 */
export function Toaster({ position = 'top-center', ...props }: ToasterProps) {
  const { resolved } = useTheme()

  return (
    <Sonner
      theme={resolved}
      position={position}
      offset={12}
      mobileOffset={12}
      gap={8}
      visibleToasts={3}
      className="toaster group"
      duration={2800}
      icons={{
        success: (
          <span className="inline-flex size-5 shrink-0 items-center justify-center rounded-full bg-status-success-bg text-status-success-text">
            <CircleCheckIcon className="size-3.5" strokeWidth={2} />
          </span>
        ),
        info: (
          <span className="inline-flex size-5 shrink-0 items-center justify-center rounded-full bg-status-running-bg text-status-running-text">
            <InfoIcon className="size-3.5" strokeWidth={2} />
          </span>
        ),
        warning: (
          <span className="inline-flex size-5 shrink-0 items-center justify-center rounded-full bg-status-warning-bg text-status-warning-text">
            <TriangleAlertIcon className="size-3.5" strokeWidth={2} />
          </span>
        ),
        error: (
          <span className="inline-flex size-5 shrink-0 items-center justify-center rounded-full bg-status-danger-bg text-status-danger-text">
            <OctagonXIcon className="size-3.5" strokeWidth={2} />
          </span>
        ),
        loading: (
          <span className="inline-flex size-5 shrink-0 items-center justify-center rounded-full bg-primary/12 text-primary">
            <Loader2Icon className="size-3.5 animate-spin" strokeWidth={2} />
          </span>
        ),
      }}
      toastOptions={{
        classNames: {
          toast:
            'dawm-toast w-fit! min-w-0! max-w-[min(27rem,calc(100vw-24px))]! min-h-[40px]! mx-auto! flex! items-center! gap-2.5! rounded-xl! border! border-border/90! bg-popover/95! px-4! py-2! text-popover-foreground! shadow-lg! backdrop-blur-md!',
          title: 'text-[13px]! leading-5! font-medium! text-foreground!',
          description: 'text-[12px]! leading-4! text-muted-foreground!',
          icon: 'm-0! size-5! shrink-0! flex! items-center! justify-center!',
          success: 'border-status-success/30!',
          info: 'border-status-running/30!',
          warning: 'border-status-warning/35!',
          error: 'border-status-danger/35!',
          actionButton:
            'h-7! rounded-lg! bg-primary! px-2.5! text-[12px]! font-medium! text-primary-foreground!',
          cancelButton:
            'h-7! rounded-lg! bg-muted! px-2.5! text-[12px]! font-medium! text-muted-foreground!',
        },
      }}
      style={
        {
          '--normal-bg': 'var(--popover)',
          '--normal-text': 'var(--popover-foreground)',
          '--normal-border': 'var(--border)',
          '--border-radius': '12px',
          '--width': 'min(27rem, calc(100vw - 24px))',
        } as CSSProperties
      }
      {...props}
    />
  )
}
