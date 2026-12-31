import { FunnelX } from 'lucide-react'
import type { RefObject } from 'react'
import { Button } from '@/components/ui/button'
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from '@/components/ui/tooltip'
import { cn } from '@/lib/utils'

export interface ClearFiltersButtonProps {
  /** 是否存在可清除的筛选条件；false 时完全隐藏，不占工具栏宽度。 */
  readonly visible: boolean
  readonly onClear: () => void
  /** 可访问名称与悬停提示文案，默认「清除全部筛选」。 */
  readonly label?: string
  /** 清除后按钮卸载时接管键盘焦点的安全目标（如搜索框或日期触发器），避免焦点回落 body。 */
  readonly focusAfterClearRef?: RefObject<HTMLElement | null>
  readonly disabled?: boolean
  readonly dataSlot?: string
  readonly className?: string
}

/**
 * 全站统一的动态清除筛选图标按钮：
 * - 采用 FunnelX（漏斗×）与刷新 RefreshCw / 表单重置 RotateCcw 严格区隔；
 * - 32×32 无框中性态按钮，仅在存在筛选条件时出现，悬停向下展示 Tooltip，卸载自动移交焦点。
 */
export function ClearFiltersButton({
  visible,
  onClear,
  label = '清除全部筛选',
  focusAfterClearRef,
  disabled = false,
  dataSlot = 'clear-filters-button',
  className,
}: ClearFiltersButtonProps) {
  if (!visible) return null

  const handleClick = () => {
    onClear()
    const target = focusAfterClearRef?.current
    if (target) {
      window.requestAnimationFrame(() => {
        if (target.isConnected) target.focus({ preventScroll: true })
      })
    }
  }

  return (
    <Tooltip>
      <TooltipTrigger asChild>
        <Button
          type="button"
          variant="ghost"
          size="icon-sm"
          data-slot={dataSlot}
          aria-label={label}
          disabled={disabled}
          onClick={handleClick}
          className={cn(
            'size-8 shrink-0 rounded-lg text-[var(--muted-foreground)] transition-colors hover:bg-[var(--elevated)] hover:text-[var(--foreground)] pointer-coarse:min-w-10',
            className,
          )}
        >
          <FunnelX
            className="size-3.5"
            strokeWidth={1.75}
            aria-hidden="true"
          />
        </Button>
      </TooltipTrigger>
      <TooltipContent side="bottom" sideOffset={6}>
        {label}
      </TooltipContent>
    </Tooltip>
  )
}
