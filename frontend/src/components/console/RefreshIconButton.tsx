import { RefreshCw } from 'lucide-react'
import type { Ref } from 'react'
import { Button } from '@/components/ui/button'
import { useRefreshSpin } from '@/hooks/useRefreshSpin'
import { cn } from '@/lib/utils'

export interface RefreshIconButtonProps {
  /** 是否处于查询在途态；内部通过 useRefreshSpin 解耦手动点击与后台轮询，避免无故闪灰。 */
  readonly fetching: boolean
  readonly onRefresh: () => void | Promise<unknown>
  /** 按钮无障碍名称与静态提示，默认「刷新」。 */
  readonly label?: string
  /** 手动刷新进行中的提示文案，默认「刷新中…」。 */
  readonly loadingLabel?: string
  /** 同范围刷新失败导致当前展示过期数据时点亮轻量异常标识（点击重试后恢复）。 */
  readonly stale?: boolean
  /** 过期异常提示文案。 */
  readonly staleLabel?: string
  /** 业务层额外禁用条件。 */
  readonly disabled?: boolean
  /** 紧凑尺寸：28×28（用于双行工具栏下行），默认 32×32（用于单行 h-8 工具栏）。 */
  readonly compact?: boolean
  readonly className?: string
  readonly ref?: Ref<HTMLButtonElement>
}

/**
 * 全站统一无文字刷新图标按钮（ghost 柔和态 + 06-06 防幽灵棘轮 + 过期异常小圆点）：
 * - 始终保持无障碍名称稳定与固定外框尺寸，零布局跳动；
 * - 后台轮询静默不转圈；手动点击快速完成播完单次棘轮，慢请求无缝衔接持续旋转且防连点；
 * - 刷新失败保留旧数据时，右上角持续展示轻量异常点直至再次刷新成功。
 */
export function RefreshIconButton({
  fetching,
  onRefresh,
  label = '刷新',
  loadingLabel = '刷新中…',
  stale = false,
  staleLabel = '刷新失败，当前显示上次加载的数据，点击重试',
  disabled = false,
  compact = false,
  className,
  ref,
}: RefreshIconButtonProps) {
  const spin = useRefreshSpin(fetching)
  const showStale = stale && !spin.busy
  const state = spin.busy ? 'busy' : showStale ? 'stale' : 'idle'

  return (
    <Button
      ref={ref}
      type="button"
      variant="ghost"
      size="icon-sm"
      data-slot="refresh-icon-button"
      data-state={state}
      aria-label={label}
      aria-busy={spin.busy || undefined}
      title={spin.busy ? loadingLabel : showStale ? staleLabel : label}
      disabled={disabled || spin.busy}
      onClick={() => spin.trigger(onRefresh)}
      className={cn(
        'relative shrink-0 rounded-lg text-[var(--muted-foreground)] hover:text-[var(--foreground)] pointer-coarse:min-w-10',
        showStale &&
          'text-[var(--status-limited)] hover:text-[var(--status-limited)]',
        spin.busy && 'motion-reduce:ring-1 motion-reduce:ring-[var(--primary)]/50',
        compact ? 'size-7' : 'size-8',
        className,
      )}
    >
      <span
        key={spin.ratchetKey}
        onAnimationEnd={spin.onAnimationEnd}
        className="inline-flex items-center justify-center"
      >
        <RefreshCw
          className={cn(
            'size-3.5',
            spin.spinning
              ? 'animate-spin'
              : spin.ratcheting && 'animate-dawm-ratchet',
          )}
          strokeWidth={1.75}
          aria-hidden="true"
        />
      </span>
      {showStale ? (
        <>
          <span
            data-slot="refresh-stale-indicator"
            aria-hidden="true"
            className="pointer-events-none absolute top-1 right-1 size-1.5 rounded-full bg-[var(--status-limited-bar)] ring-2 ring-[var(--card)]"
          />
          <span className="sr-only">{staleLabel}</span>
        </>
      ) : null}
    </Button>
  )
}
