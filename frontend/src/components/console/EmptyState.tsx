import { CheckCircle2, Inbox, SearchX } from 'lucide-react'
import type { ReactNode } from 'react'
import { cn } from '@/lib/utils'

export type EmptyStateVariant = 'box' | 'table' | 'fill' | 'quiet'
export type EmptyStateTone = 'primary' | 'ok' | 'neutral'

export interface EmptyStateProps {
  /** 一句话说明：这里为什么是空的。 */
  readonly title: string
  /** 可选的一句话补充。 */
  readonly description?: string
  /** 矢量语义图标；省略时按 tone 自动提供默认图标，杜绝裸文字孤悬。 */
  readonly icon?: ReactNode
  /** 默认零动作按钮；仅确需显式引导入口时按需传入。 */
  readonly action?: ReactNode
  /** 四级语义空态：box（轻量盒装）/ table（表内透明无套框）/ fill（整区纯净卡）/ quiet（行内静默）。 */
  readonly variant?: EmptyStateVariant
  /** 图标光晕色系：primary（品牌陶土）/ ok（健康零告警）/ neutral（筛选无匹配或纯信息）。 */
  readonly tone?: EmptyStateTone
  /** 已处于外层圆角卡片内部时可传 false，避免框中套框。 */
  readonly framed?: boolean
  /** 默认 data-slot="empty-state"；图表等局部空占位可传专属 slot。 */
  readonly slot?: string
  readonly className?: string
}

const VARIANT_CLASS: Record<EmptyStateVariant, string> = {
  box: 'dk-empty',
  table: 'dk-empty is-table',
  fill: 'dk-empty is-fill',
  quiet: 'dk-empty is-quiet',
}

function defaultIconFor(tone: EmptyStateTone): ReactNode {
  if (tone === 'ok') return <CheckCircle2 strokeWidth={1.75} />
  if (tone === 'neutral') return <SearchX strokeWidth={1.75} />
  return <Inbox strokeWidth={1.75} />
}

/**
 * DawmUI v4.4 四级语义空态原语（.dk-empty + .dk-empty-ico-ring 三色柔光环）：
 * - 统一主视觉锚点（圆形 4px 柔光环图标 + 15px/600 标题 + 13px 说明），默认零动作按钮；
 * - 支持 box / table / fill / quiet 四级形态与 primary / ok / neutral 三色语义。
 */
export function EmptyState({
  title,
  description,
  icon,
  action,
  variant = 'table',
  tone = 'primary',
  framed,
  slot = 'empty-state',
  className,
}: EmptyStateProps) {
  const isQuiet = variant === 'quiet'
  const showFrame = framed ?? variant !== 'table'
  const glyph = icon ?? defaultIconFor(tone)

  return (
    <div
      data-slot={slot}
      data-variant={variant}
      data-tone={tone}
      data-framed={showFrame ? 'true' : 'false'}
      className={cn(
        VARIANT_CLASS[variant],
        !isQuiet && 'min-h-48',
        (variant === 'fill' || variant === 'table') && 'w-full flex-1',
        className,
      )}
    >
      <div
        data-tone={tone}
        className={cn(
          'dk-empty-ico-ring',
          !isQuiet && 'mb-1',
          '[&>svg]:size-[18px]',
        )}
        aria-hidden="true"
      >
        {glyph}
      </div>
      <div
        className={cn(
          'min-w-0',
          isQuiet
            ? 'flex-1 space-y-0.5'
            : 'flex flex-col items-center gap-1.5',
        )}
      >
        <p
          className={cn(
            'font-semibold tracking-tight text-[var(--foreground)]',
            isQuiet ? 'text-[13.5px] leading-5' : 'text-[15px] leading-6',
          )}
        >
          {title}
        </p>
        {description ? (
          <p
            className={cn(
              'text-[13px] leading-relaxed text-[var(--muted-foreground)]',
              !isQuiet && 'max-w-md',
            )}
          >
            {description}
          </p>
        ) : null}
      </div>
      {action ? (
        <div
          className={cn(
            isQuiet
              ? 'shrink-0'
              : 'mt-2.5 flex flex-wrap items-center justify-center gap-2',
          )}
        >
          {action}
        </div>
      ) : null}
    </div>
  )
}
