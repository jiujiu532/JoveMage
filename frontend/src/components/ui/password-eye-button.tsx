import * as React from 'react'
import { cn } from '@/lib/utils'

export interface PasswordEyeIconProps {
  revealed: boolean
  blinking: boolean
  className?: string
}

/**
 * DawmUI 05-22 密码显隐眼睛图标：
 * 切换瞬间触发眼部瞬时眨眼缩放，斜线通过 stroke-dashoffset 平滑收回/划出。
 */
export function PasswordEyeIcon({
  revealed,
  blinking,
  className,
}: PasswordEyeIconProps) {
  return (
    <svg
      viewBox="0 0 24 24"
      aria-hidden="true"
      className={cn('size-4 fill-none stroke-current', className)}
      strokeWidth={1.85}
      strokeLinecap="round"
      strokeLinejoin="round"
    >
      <g
        className={cn(
          'origin-center transition-transform duration-150 ease-out',
          blinking ? 'scale-y-[0.15]' : 'scale-y-100',
        )}
      >
        <path d="M2.5 12S6.2 5.5 12 5.5 21.5 12 21.5 12 17.8 18.5 12 18.5 2.5 12 2.5 12Z" />
        <circle cx="12" cy="12" r="3" />
      </g>
      <line
        x1="4"
        y1="4"
        x2="20"
        y2="20"
        strokeDasharray={24}
        strokeDashoffset={revealed ? 24 : 0}
        className="transition-[stroke-dashoffset] duration-[250ms] ease-out"
      />
    </svg>
  )
}

export interface PasswordEyeButtonProps
  extends Omit<React.ButtonHTMLAttributes<HTMLButtonElement>, 'children'> {
  revealed: boolean
  onToggle?: () => void
  showLabel?: string
  hideLabel?: string
  iconClassName?: string
}

/**
 * DawmUI 05-22 眨眼 + 斜线划出密码显隐按钮（复刻 JoverReg LoginPage 交互细节）。
 */
export const PasswordEyeButton = React.forwardRef<
  HTMLButtonElement,
  PasswordEyeButtonProps
>(
  (
    {
      revealed,
      onToggle,
      showLabel = '显示密码',
      hideLabel = '隐藏密码',
      iconClassName,
      className,
      onClick,
      'aria-label': ariaLabel,
      title,
      type = 'button',
      ...props
    },
    ref,
  ) => {
    const [blinking, setBlinking] = React.useState(false)

    React.useEffect(() => {
      if (!blinking) return
      const timer = window.setTimeout(() => setBlinking(false), 140)
      return () => window.clearTimeout(timer)
    }, [blinking])

    const resolvedLabel = revealed ? hideLabel : showLabel

    const handleClick = (event: React.MouseEvent<HTMLButtonElement>) => {
      setBlinking(true)
      onClick?.(event)
      if (!event.defaultPrevented) {
        onToggle?.()
      }
    }

    return (
      <button
        ref={ref}
        type={type}
        data-slot="password-visibility-toggle"
        aria-label={ariaLabel ?? resolvedLabel}
        title={title ?? resolvedLabel}
        aria-pressed={revealed}
        onClick={handleClick}
        className={cn(
          'inline-grid size-7 cursor-pointer place-items-center rounded-md text-[var(--muted-foreground)] transition-colors outline-none hover:bg-[var(--elevated)] hover:text-[var(--foreground)] focus-visible:ring-2 focus-visible:ring-[var(--focus-soft)] disabled:pointer-events-none disabled:opacity-45',
          className,
        )}
        {...props}
      >
        <PasswordEyeIcon
          revealed={revealed}
          blinking={blinking}
          className={iconClassName}
        />
      </button>
    )
  },
)
PasswordEyeButton.displayName = 'PasswordEyeButton'
