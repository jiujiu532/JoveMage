import { Eye, EyeOff } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'

export interface PrivacyToggleButtonProps {
  /** 当前是否开启隐私脱敏。 */
  readonly masked: boolean
  readonly onToggle: () => void
  readonly maskLabel?: string
  readonly unmaskLabel?: string
  readonly disabled?: boolean
  readonly className?: string
}

/**
 * 表级无框脱敏眼睛按钮（28×28 严格对齐 Row 2 维护簇）：
 * 点击切换表级 data-privacy="masked"，同步更新 aria-pressed 与 Eye / EyeOff 图标。
 */
export function PrivacyToggleButton({
  masked,
  onToggle,
  maskLabel = '开启隐私脱敏',
  unmaskLabel = '关闭隐私脱敏',
  disabled = false,
  className,
}: PrivacyToggleButtonProps) {
  const label = masked ? unmaskLabel : maskLabel

  return (
    <Button
      type="button"
      variant="ghost"
      size="icon-sm"
      data-slot="privacy-mask-toggle"
      data-masked={masked ? 'true' : 'false'}
      aria-pressed={masked}
      aria-label={label}
      title={label}
      disabled={disabled}
      onClick={onToggle}
      className={cn(
        'size-7 shrink-0 rounded-lg text-[var(--muted-foreground)] hover:text-[var(--foreground)] pointer-coarse:min-w-10',
        masked && 'text-[var(--primary-text)]',
        className,
      )}
    >
      {masked ? (
        <EyeOff className="size-4" strokeWidth={1.75} aria-hidden="true" />
      ) : (
        <Eye className="size-4" strokeWidth={1.75} aria-hidden="true" />
      )}
    </Button>
  )
}
