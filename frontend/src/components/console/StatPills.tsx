import { cn } from '@/lib/utils'

export type StatPillTone = 'primary' | 'ok' | 'warn' | 'err' | 'info' | 'neutral'

export interface StatPillItem {
  readonly id: string
  readonly label: string
  readonly value: string | number
  readonly tone?: StatPillTone
  readonly title?: string
}

export interface StatPillsProps {
  readonly items: readonly StatPillItem[]
  /** 矩形微圆角变体（rounded-lg）；默认 rounded-full 独立胶囊 */
  readonly rect?: boolean
  readonly ariaLabel?: string
  readonly className?: string
}

const TONE_BAR_CLASS: Record<StatPillTone, string> = {
  primary: 'bg-[var(--primary)]',
  ok: 'bg-[var(--status-normal-bar)]',
  warn: 'bg-[var(--status-limited-bar)]',
  err: 'bg-[var(--status-abnormal-bar)]',
  info: 'bg-[var(--status-info-bar)]',
  neutral: 'bg-[var(--status-disabled-bar)]',
}

/**
 * DawmUI v4.4 顶部只读彩色竖条统计胶囊（.dk-stat-pills / .dk-stat-pill）：
 * - 严格只读展示实时汇总，绝不绑定点击筛选或 aria-pressed；
 * - 数值采用 --jm-font-sans + tabular-nums，绝不使用等宽字族。
 */
export function StatPills({
  items,
  rect = false,
  ariaLabel,
  className,
}: StatPillsProps) {
  if (items.length === 0) return null

  return (
    <div
      role={ariaLabel ? 'group' : undefined}
      aria-label={ariaLabel}
      className={cn('dk-stat-pills flex flex-wrap items-center gap-2', className)}
    >
      {items.map((item) => (
        <div
          key={item.id}
          title={item.title}
          className={cn(
            'dk-stat-pill inline-flex h-7 cursor-default items-center gap-[7px] border border-[var(--border)] bg-[var(--card)] px-[11px] text-[12.5px] leading-none font-normal text-[var(--muted-foreground)]',
            rect ? 'rounded-lg' : 'rounded-full',
          )}
        >
          <span
            aria-hidden="true"
            className={cn(
              'dk-stat-bar h-3 w-[2.5px] shrink-0 rounded-full',
              TONE_BAR_CLASS[item.tone ?? 'primary'],
            )}
          />
          <span>{item.label}</span>
          <span className="dk-stat-val num-tabular font-semibold text-[var(--foreground)]">
            {item.value}
          </span>
        </div>
      ))}
    </div>
  )
}
