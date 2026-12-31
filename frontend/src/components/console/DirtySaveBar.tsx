import type { ReactNode } from 'react'
import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'

export interface DirtySaveBarProps {
  /** 仅在表单存在未保存改动时展示。 */
  readonly dirty: boolean
  /** 未保存更改项数；传入正整数时默认生成「有 N 项未保存的更改」。 */
  readonly count?: number
  /** 正在提交保存时禁用所有操作。 */
  readonly pending?: boolean
  /** 存在校验错误阻塞保存时禁用保存按钮，但仍允许放弃更改。 */
  readonly disabled?: boolean
  /** 可选禁用放弃更改按钮（如外部只读维护态或重置中）。 */
  readonly resetDisabled?: boolean
  readonly tone?: 'warning' | 'danger'
  /** 自定义提示文案；省略时按 count 自动生成。 */
  readonly message?: ReactNode
  readonly resetLabel?: string
  readonly submitLabel?: string
  readonly onReset: () => void
  /** 显式提交回调：传入后保存按钮使用 type="button" 并触发 onSubmit；省略时使用 type="submit"。 */
  readonly onSubmit?: () => void
  /** 可选附加辅助动作（如预览变更）。 */
  readonly extra?: ReactNode
  readonly className?: string
}

function defaultDirtyMessage(count: number | undefined): string {
  if (typeof count === 'number' && count > 0) {
    return `有 ${count} 项未保存的更改`
  }
  return '有未保存的更改'
}

/**
 * DawmUI v4.4 底部居中微磨砂未保存条（.dk-dirty-bar）：
 * - 仅在存在未保存改动时呈现，依托 --dk-sidebar-inset 始终按主画布视觉居中；
 * - 仅包含改动计数提示、轻量「放弃更改」与唯一实心保存按钮。
 */
export function DirtySaveBar({
  dirty,
  count,
  pending = false,
  disabled = false,
  resetDisabled = false,
  tone = 'warning',
  message,
  resetLabel = '放弃更改',
  submitLabel,
  onReset,
  onSubmit,
  extra,
  className,
}: DirtySaveBarProps) {
  if (!dirty) return null
  if (count !== undefined && count <= 0 && message === undefined) return null

  const isDanger = tone === 'danger'
  const resolvedMessage = message ?? defaultDirtyMessage(count)
  const resolvedSubmit = submitLabel ?? (pending ? '保存中…' : '保存更改')

  return (
    <div
      role="status"
      data-slot="dirty-save-bar"
      data-count={count}
      className={cn('dk-dirty-bar', className)}
    >
      <span
        aria-live="polite"
        className={cn(
          'num-tabular inline-flex items-center gap-2 text-[13px] font-medium',
          isDanger
            ? 'text-[var(--err-text,var(--status-abnormal))]'
            : 'text-[var(--foreground)]',
        )}
      >
        <span
          aria-hidden="true"
          className={cn(
            'size-2 shrink-0 rounded-full',
            isDanger
              ? 'bg-[var(--status-abnormal-bar)]'
              : 'bg-[var(--primary)]',
          )}
        />
        <span>{resolvedMessage}</span>
      </span>

      <span
        aria-hidden="true"
        className="hidden h-4 w-px bg-[var(--border)] sm:block"
      />

      <div className="flex flex-wrap items-center gap-1">
        {extra}
        <Button
          type="button"
          variant="ghost"
          size="sm"
          className="h-8 rounded-lg px-2.5 text-[12.5px] text-[var(--muted-foreground)] hover:text-[var(--foreground)]"
          onClick={onReset}
          disabled={pending || resetDisabled}
        >
          {resetLabel}
        </Button>
        <Button
          type={onSubmit ? 'button' : 'submit'}
          variant="primary"
          size="sm"
          className="h-8 rounded-lg bg-[var(--primary)] px-3.5 text-[12.5px] text-[var(--primary-foreground,var(--primary-solid-foreground))] shadow-[var(--shadow-sm)] hover:bg-[var(--primary)]/90 active:scale-[0.98]"
          onClick={onSubmit}
          disabled={pending || disabled}
        >
          {resolvedSubmit}
        </Button>
      </div>
    </div>
  )
}
