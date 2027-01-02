import * as React from 'react'
import { cn } from '@/lib/utils'

export interface SettingsSectionProps {
  readonly title: string
  readonly description?: string
  readonly badge?: React.ReactNode
  readonly action?: React.ReactNode
  readonly children: React.ReactNode
  readonly className?: string
}

/**
 * DawmUI v4.4 设置分节容器：
 * - 单层轻边界卡片，绝不卡片套卡片；
 * - 组标题使用 <h2>（连续标题层级），左侧名称说明、右侧控件的行式排布在内部由 SettingsRow 承载。
 */
export function SettingsSection({
  title,
  description,
  badge,
  action,
  children,
  className,
}: SettingsSectionProps) {
  return (
    <section
      aria-label={title}
      className={cn(
        'rounded-xl border border-[var(--border)] bg-[var(--card)] shadow-[var(--shadow-sm)]',
        className,
      )}
    >
      <header className="flex flex-wrap items-start justify-between gap-3 border-b border-[var(--border)] px-5 py-3.5">
        <div className="min-w-0 space-y-0.5">
          <div className="flex flex-wrap items-center gap-2">
            <h2 className="text-[14.5px] font-semibold tracking-[-0.01em] text-[var(--foreground)]">
              {title}
            </h2>
            {badge}
          </div>
          {description && (
            <p className="text-[12px] leading-relaxed text-[var(--muted-foreground)]">
              {description}
            </p>
          )}
        </div>
        {action && <div className="shrink-0">{action}</div>}
      </header>
      <div className="divide-y divide-[var(--border)]/75 px-5">{children}</div>
    </section>
  )
}

export interface SettingsRowProps {
  readonly htmlFor?: string
  readonly label: string
  readonly description?: string
  readonly hint?: string
  readonly error?: string
  readonly restartRequired?: boolean
  readonly stacked?: boolean
  readonly children: React.ReactNode
}

/**
 * DawmUI v4.4 设置项行原语：
 * - 桌面端采用「左侧名称与说明、右侧控件」双栏对齐；窄屏自动上下堆叠；
 * - 多行文本或宽列表传 `stacked` 占满行宽；
 * - 仅对需重启生效字段呈现克制的文字提示，不滥用「即时生效」徽章。
 */
export function SettingsRow({
  htmlFor,
  label,
  description,
  hint,
  error,
  restartRequired = false,
  stacked = false,
  children,
}: SettingsRowProps) {
  return (
    <div
      className={cn(
        'py-4',
        stacked
          ? 'space-y-2.5'
          : 'grid grid-cols-1 items-start gap-3 sm:grid-cols-[minmax(0,1fr)_minmax(220px,320px)] sm:gap-6',
      )}
    >
      <div className="min-w-0 space-y-1">
        <div className="flex flex-wrap items-center gap-2">
          {htmlFor ? (
            <label
              htmlFor={htmlFor}
              className="text-[13.5px] font-medium text-[var(--foreground)]"
            >
              {label}
            </label>
          ) : (
            <span className="text-[13.5px] font-medium text-[var(--foreground)]">
              {label}
            </span>
          )}
          {restartRequired && (
            <span className="rounded border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/60 px-1.5 py-0.5 text-[11px] font-medium text-[var(--foreground)]">
              需重启生效
            </span>
          )}
        </div>
        {description && (
          <p className="text-[12px] leading-relaxed text-[var(--muted-foreground)]">
            {description}
          </p>
        )}
        {hint && (
          <p className="text-[11.5px] leading-relaxed text-[var(--subtle-foreground)]">
            {hint}
          </p>
        )}
      </div>

      <div className="min-w-0 space-y-1.5">
        {children}
        {error && (
          <p
            id={htmlFor ? `${htmlFor}-error` : undefined}
            role="alert"
            className="text-[12px] leading-snug text-[var(--status-abnormal)]"
          >
            {error}
          </p>
        )}
      </div>
    </div>
  )
}
