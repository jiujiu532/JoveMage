import { X } from 'lucide-react'
import { useEffect, type ReactNode } from 'react'
import { cn } from '@/lib/utils'

export interface BulkDockAction {
  readonly key: string
  readonly label: string
  readonly icon?: ReactNode
  readonly onClick: () => void
  readonly danger?: boolean
  readonly disabled?: boolean
}

export interface BulkActionDockProps {
  /** 已选条数；≤ 0 时不渲染浮层。 */
  readonly count: number
  /** 屏幕阅读器可读计数，省略时默认「已选 N 项」。 */
  readonly countLabel?: string
  /** 清空勾选按钮可读名称，省略时默认「取消勾选」。 */
  readonly clearLabel?: string
  readonly onClear: () => void
  readonly actions: readonly BulkDockAction[]
  readonly ariaLabel?: string
  readonly className?: string
}

/**
 * DawmUI v4.4 抬高轻透圆角浮岛批量操作条（.dk-bulk-dock）：
 * - 44px 高、13px 圆角微磨砂，悬浮于主画布视觉居中（依赖 --dk-sidebar-inset），0px 挤压表体；
 * - 四段分区：[实色小数字块 + 项已选] │ 去“批量”前缀正向动词 │ 竖线隔离高危删除 │ × [Esc]；
 * - Esc 键监听自动避让更高层 dialog / alertdialog / menu / listbox，绝不穿透关闭。
 */
export function BulkActionDock({
  count,
  countLabel,
  clearLabel = '取消勾选',
  onClear,
  actions,
  ariaLabel,
  className,
}: BulkActionDockProps) {
  useEffect(() => {
    if (count <= 0) return
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key !== 'Escape' || event.defaultPrevented) return
      if (
        document.querySelector(
          '[role="dialog"], [role="alertdialog"], [role="menu"], [role="listbox"], [data-slot="popover-content"][data-state="open"], [data-slot="select-content"][data-state="open"]',
        )
      ) {
        return
      }
      event.preventDefault()
      onClear()
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [count, onClear])

  if (count <= 0) return null

  const resolvedCountLabel = countLabel ?? `已选 ${count} 项`
  const normalActions = actions.filter((action) => !action.danger)
  const dangerActions = actions.filter((action) => action.danger)

  const renderAction = (action: BulkDockAction) => (
    <button
      key={action.key}
      type="button"
      disabled={action.disabled}
      onClick={action.onClick}
      className={cn(
        'inline-flex h-[30px] cursor-pointer items-center gap-1.5 rounded-lg border border-transparent bg-transparent px-2.5 text-[12.5px] font-medium whitespace-nowrap transition-colors outline-none',
        'focus-visible:ring-2 focus-visible:ring-[var(--focus-ring)] disabled:pointer-events-none disabled:opacity-45',
        action.danger
          ? 'text-[var(--err-text,var(--status-abnormal))] hover:border-[var(--status-abnormal-border)] hover:bg-[var(--err-soft,var(--status-abnormal-bg))]'
          : 'text-[var(--foreground)] hover:border-[var(--border)] hover:bg-[var(--elevated)]',
      )}
    >
      {action.icon ? (
        <span aria-hidden="true" className="shrink-0">
          {action.icon}
        </span>
      ) : null}
      <span>{action.label}</span>
    </button>
  )

  return (
    <div
      role="region"
      aria-label={ariaLabel ?? resolvedCountLabel}
      data-slot="bulk-action-dock"
      className={cn('dk-bulk-dock', className)}
    >
      {/* ① 实色小数字块 + 轻字「项已选」（内含 sr-only 完整可读计数） */}
      <span aria-live="polite" className="inline-flex shrink-0 items-center">
        <span className="sr-only">{resolvedCountLabel}</span>
        <span aria-hidden="true" className="dk-bulk-num">
          {count}
        </span>
        <span aria-hidden="true" className="dk-bulk-label">
          项已选
        </span>
      </span>

      <span aria-hidden="true" className="dk-bulk-sep" />

      {/* ② 正向动词 │ ③ 竖线隔离高危动词 */}
      <div className="flex flex-wrap items-center justify-center gap-0.5 md:flex-nowrap">
        {normalActions.map(renderAction)}
        {normalActions.length > 0 && dangerActions.length > 0 ? (
          <span aria-hidden="true" className="dk-bulk-sep" />
        ) : null}
        {dangerActions.map(renderAction)}
      </div>

      <span aria-hidden="true" className="dk-bulk-sep" />

      {/* ④ 极简 × 配 Esc 键帽 */}
      <button
        type="button"
        onClick={onClear}
        aria-label={clearLabel}
        title={`${clearLabel} (Esc)`}
        className="inline-flex h-[30px] shrink-0 cursor-pointer items-center gap-1.5 rounded-lg border border-transparent px-2 text-[var(--muted-foreground)] transition-colors outline-none hover:border-[var(--border)] hover:bg-[var(--elevated)] hover:text-[var(--foreground)] focus-visible:ring-2 focus-visible:ring-[var(--focus-ring)]"
      >
        <X className="size-3.5" strokeWidth={1.75} aria-hidden="true" />
        <kbd aria-hidden="true" className="dk-bulk-kbd">
          Esc
        </kbd>
      </button>
    </div>
  )
}
