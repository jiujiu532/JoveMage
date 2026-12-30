import * as React from 'react'
import { cn } from '@/lib/utils'

export interface StretchSwitchProps
  extends Omit<
    React.ButtonHTMLAttributes<HTMLButtonElement>,
    'onChange' | 'role' | 'aria-checked'
  > {
  /** 当前开启态（原地更新 aria-checked，绝不重建 DOM） */
  checked: boolean
  /** 开关状态变更回调 */
  onCheckedChange: (checked: boolean) => void
  /** 尺寸规格：md 为 54×24px 黄金行程，sm 为 44×22px 紧凑行内 */
  size?: 'md' | 'sm'
  /** 乐观同步等待中脉冲环 */
  pending?: boolean
}

/**
 * DawmUI 04-18 真版双边异步蠕虫拉伸开关：
 * - 前导边 0.26s 冲刺、后随边延迟 0.11s 以 0.54s 弹簧追回；
 * - 始终保持同一 button 与 knob DOM 节点，仅原地更新 aria-checked；
 * - 原生 button 完整支持鼠标点击及键盘 Space / Enter 切换。
 */
export const StretchSwitch = React.forwardRef<
  HTMLButtonElement,
  StretchSwitchProps
>(
  (
    {
      checked,
      onCheckedChange,
      size = 'md',
      pending = false,
      disabled = false,
      className,
      onClick,
      ...props
    },
    ref,
  ) => {
    const [ready, setReady] = React.useState(false)

    // 首帧通过 data-init="true" 禁用初始位移动画，双层 rAF 后以声明式状态放开，
    // 避免父组件重渲染时重新把 data-init="true" 写回 DOM。
    React.useEffect(() => {
      let raf2: number | null = null
      const raf1 = window.requestAnimationFrame(() => {
        raf2 = window.requestAnimationFrame(() => {
          setReady(true)
        })
      })
      return () => {
        window.cancelAnimationFrame(raf1)
        if (raf2 !== null) {
          window.cancelAnimationFrame(raf2)
        }
      }
    }, [])

    const handleClick = (event: React.MouseEvent<HTMLButtonElement>) => {
      if (disabled) return
      if (!ready) {
        setReady(true)
      }
      onClick?.(event)
      if (!event.defaultPrevented) {
        onCheckedChange(!checked)
      }
    }

    return (
      <button
        ref={ref}
        type="button"
        role="switch"
        aria-checked={checked}
        data-init={ready ? undefined : 'true'}
        disabled={disabled}
        onClick={handleClick}
        className={cn(
          'dk-stretch-sw',
          size === 'sm' && 'dk-stretch-sw-sm',
          pending && 'is-pending',
          className,
        )}
        {...props}
      >
        <span aria-hidden="true" className="dk-stretch-knob" />
      </button>
    )
  },
)
StretchSwitch.displayName = 'StretchSwitch'
