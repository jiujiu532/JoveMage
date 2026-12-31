import { Info } from 'lucide-react'
import type { ReactNode } from 'react'
import {
  Popover,
  PopoverContent,
  PopoverTrigger,
} from '@/components/ui/popover'
import { cn } from '@/lib/utils'

export interface ProxyInfoTipProps {
  readonly label: string
  readonly children: ReactNode
  readonly className?: string
}

/**
 * 代理页轻量说明气泡（可聚焦、可触达、按需展开）：
 * 收纳非显然的业务边界说明，避免在卡片标题或表单行堆积长段说明书。
 */
export function ProxyInfoTip({
  label,
  children,
  className,
}: ProxyInfoTipProps) {
  return (
    <Popover>
      <PopoverTrigger asChild>
        <button
          type="button"
          aria-label={label}
          title={label}
          className={cn(
            'inline-flex size-5 shrink-0 cursor-pointer items-center justify-center rounded-md text-[var(--muted-foreground)] transition-colors outline-none hover:bg-[var(--elevated)] hover:text-[var(--foreground)] focus-visible:ring-2 focus-visible:ring-[var(--focus-ring)]',
            className,
          )}
        >
          <Info className="size-3.5" strokeWidth={1.75} aria-hidden="true" />
        </button>
      </PopoverTrigger>
      <PopoverContent
        align="start"
        sideOffset={6}
        className="w-72 text-[12px] leading-relaxed text-[var(--muted-foreground)]"
      >
        {children}
      </PopoverContent>
    </Popover>
  )
}
