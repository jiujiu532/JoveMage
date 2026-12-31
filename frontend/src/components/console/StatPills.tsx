import { useDelayedLoading } from '@/hooks/useDelayedLoading'
import { cn } from '@/lib/utils'

export type StatPillTone = 'primary' | 'ok' | 'warn' | 'err' | 'info' | 'neutral'

export interface StatPillItem {
  readonly id: string
  readonly label: string
  readonly value: string | number | undefined
  readonly tone?: StatPillTone
  readonly title?: string
}

export interface StatPillsProps {
  readonly items: readonly StatPillItem[]
  /** 矩形微圆角变体（rounded-lg）；默认 rounded-full 独立胶囊 */
  readonly rect?: boolean
  /** 加载中：结合 150ms 延迟渲染同形胶囊骨架，绝不伪造 0 */
  readonly loading?: boolean
  readonly ariaLabel?: string
  readonly dataSlot?: string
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
 * DawmUI v4.4 顶部只读彩色竖条统计胶囊（<dl> 语义 + .dk-stat-pills / .dk-stat-pill）：
 * - 严格只读展示实时汇总，绝不绑定点击筛选或 aria-pressed；
 * - 数值采用 --jm-font-sans + tabular-nums + 自动千分位，绝不使用等宽字族；
 * - 移动端（≤640px）自动单行横滑不换行，桌面端自然折行。
 */
export function StatPills({
  items,
  rect = false,
  loading = false,
  ariaLabel,
  dataSlot = 'stat-pills',
  className,
}: StatPillsProps) {
  const showSkeleton = useDelayedLoading(loading, 150)

  if (items.length === 0) return null

  return (
    <dl
      role={ariaLabel ? 'group' : undefined}
      data-slot={dataSlot}
      aria-label={ariaLabel}
      className={cn(
        'dk-stat-pills dk-no-scrollbar flex max-w-full items-center gap-2 max-[640px]:flex-nowrap max-[640px]:overflow-x-auto min-[641px]:flex-wrap',
        className,
      )}
    >
      {items.map((item) => (
        <div
          key={item.id}
          data-slot="stat-pill"
          title={item.title}
          className={cn(
            'dk-stat-pill inline-flex h-7 shrink-0 cursor-default items-center gap-[7px] border border-[var(--border)] bg-[var(--card)] px-[11px] text-[12.5px] leading-none font-normal whitespace-nowrap text-[var(--muted-foreground)] select-none',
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
          <dt>{item.label}</dt>
          <dd className="dk-stat-val num-tabular font-semibold text-[var(--foreground)]">
            {loading ? (
              showSkeleton ? (
                <span
                  data-slot="stat-pill-skeleton"
                  aria-hidden="true"
                  className="console-skeleton inline-block h-3.5 w-7 rounded align-middle"
                />
              ) : (
                <span
                  aria-hidden="true"
                  className="inline-block h-3.5 w-7 align-middle"
                />
              )
            ) : typeof item.value === 'number' ? (
              item.value.toLocaleString('en-US')
            ) : (
              (item.value ?? '—')
            )}
          </dd>
        </div>
      ))}
    </dl>
  )
}
