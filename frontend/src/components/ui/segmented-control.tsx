import * as React from 'react'
import { cn } from '@/lib/utils'

export interface SegmentedOption<T extends string> {
  value: T
  label: string
  icon?: React.ComponentType<{ className?: string }>
  /** 可选数量徽标（严格使用无衬线 tabular-nums，杜绝等宽斜杠零混排） */
  count?: number
  /** 可选数量徽标语义色（如待核验积压时使用 warning） */
  countTone?: 'neutral' | 'warning' | 'danger'
  disabled?: boolean
}

export interface SegmentedControlProps<T extends string> {
  value: T
  onValueChange: (next: T) => void
  options: readonly SegmentedOption<T>[]
  ariaLabel: string
  size?: 'sm' | 'xs'
  /** 整体禁用（真实传递原生 disabled，防止键盘 Tab+Space 穿透） */
  disabled?: boolean
  /**
   * 视觉模态：
   * - surface（默认）：浅面浮起滑块（工具栏/图表/模式切换）；
   * - solid：高对比深暖炭/柔白实体滑块（对象属性开关）；
   * - page：38px 吸顶页头专用页面级 Tabs 变体（.dk-seg-page）。
   */
  variant?: 'surface' | 'solid' | 'page'
  /** 等宽网格分布，令多组 2/3/4 项分段选择器左右齐平 */
  equal?: boolean
  className?: string
}

/**
 * DawmUI v4.4 三模态物理弹簧分段选择器（.dk-seg / .dk-seg-solid / .dk-seg-page）：
 * - 独立 .dk-seg-slider 测量激活按钮 offsetLeft/offsetWidth 实现真实滑动与换档果冻微拉伸；
 * - 首帧测量写入 data-animate="false" 杜绝首屏飞入；
 * - 无布局尺寸（SSR / jsdom）自动回落静态激活态；
 * - 镜像 .dk-seg-label::after 预留 600 字重宽度，切换激活项零抖动。
 */
export function SegmentedControl<T extends string>({
  value,
  onValueChange,
  options,
  ariaLabel,
  size = 'sm',
  disabled = false,
  variant = 'surface',
  equal = false,
  className,
}: SegmentedControlProps<T>) {
  const containerRef = React.useRef<HTMLDivElement>(null)
  const sliderRef = React.useRef<HTMLSpanElement>(null)
  const buttonRefs = React.useRef<Map<string, HTMLButtonElement>>(new Map())
  const hasMeasuredRef = React.useRef(false)
  const prevValueRef = React.useRef<T>(value)
  const hopTimerRef = React.useRef<number | null>(null)
  const lastMetricsRef = React.useRef<{ left: number; width: number } | null>(
    null,
  )

  const optionsSignature = options
    .map(
      (opt) =>
        `${opt.value}:${opt.label}:${opt.count ?? ''}:${opt.disabled ? '1' : '0'}`,
    )
    .join('\0')

  const syncSlider = React.useCallback(
    (animate: boolean, triggerHop: boolean) => {
      const container = containerRef.current
      const slider = sliderRef.current
      const activeBtn = buttonRefs.current.get(value)
      if (!container || !slider || !activeBtn) {
        lastMetricsRef.current = null
        if (container) delete container.dataset.ready
        if (slider) slider.style.opacity = '0'
        return
      }

      const width = activeBtn.offsetWidth
      const left = activeBtn.offsetLeft

      if (width <= 0) {
        lastMetricsRef.current = null
        delete container.dataset.ready
        slider.style.opacity = '0'
        return
      }

      const isFirstMeasure = !hasMeasuredRef.current
      const shouldAnimate = animate && !isFirstMeasure

      lastMetricsRef.current = { left, width }
      slider.dataset.animate = shouldAnimate ? 'true' : 'false'
      slider.style.width = `${width}px`
      slider.style.transform = `translate3d(${left}px, 0, 0)`
      slider.style.opacity = '1'
      container.dataset.ready = 'true'
      hasMeasuredRef.current = true

      if (shouldAnimate && triggerHop) {
        if (hopTimerRef.current !== null) {
          window.clearTimeout(hopTimerRef.current)
        }
        slider.classList.remove('is-hopping')
        // 触发回流，确保快速连续切换也能重播果冻微拉伸动画
        void slider.offsetWidth
        slider.classList.add('is-hopping')
        hopTimerRef.current = window.setTimeout(() => {
          slider.classList.remove('is-hopping')
          hopTimerRef.current = null
        }, 290)
      }
    },
    [value],
  )

  const syncSliderRef = React.useRef(syncSlider)
  const valueRef = React.useRef(value)

  React.useLayoutEffect(() => {
    syncSliderRef.current = syncSlider
    valueRef.current = value
    const valueChanged = prevValueRef.current !== value
    prevValueRef.current = value
    syncSlider(valueChanged, valueChanged)
  }, [value, optionsSignature, size, equal, variant, syncSlider])

  // 稳定 ResizeObserver 生命周期：仅选项数量变化时重建，跳过 observe() 首次初始回调，
  // 且仅在观测尺寸与当前激活项位置/宽度真实变化时无动画重测，避免抹杀 data-animate="true"。
  React.useLayoutEffect(() => {
    const container = containerRef.current
    if (!container || typeof ResizeObserver === 'undefined') return
    const observedSizes = new WeakMap<Element, string>()
    const observer = new ResizeObserver((entries) => {
      let sizeChanged = entries.length === 0
      for (const entry of entries) {
        const { width, height } = entry.contentRect
        const nextSize = `${Math.round(width)}x${Math.round(height)}`
        const prevSize = observedSizes.get(entry.target)
        observedSizes.set(entry.target, nextSize)
        if (prevSize !== undefined && prevSize !== nextSize) {
          sizeChanged = true
        }
      }
      if (hasMeasuredRef.current && !sizeChanged) return

      const activeBtn = buttonRefs.current.get(valueRef.current)
      const prevMetrics = lastMetricsRef.current
      if (
        hasMeasuredRef.current &&
        activeBtn &&
        prevMetrics &&
        activeBtn.offsetLeft === prevMetrics.left &&
        activeBtn.offsetWidth === prevMetrics.width
      ) {
        return
      }
      syncSliderRef.current(false, false)
    })
    observer.observe(container)
    buttonRefs.current.forEach((btn) => observer.observe(btn))
    return () => observer.disconnect()
  }, [options.length])

  React.useEffect(() => {
    return () => {
      if (hopTimerRef.current !== null) {
        window.clearTimeout(hopTimerRef.current)
        hopTimerRef.current = null
      }
    }
  }, [])

  return (
    <div
      ref={containerRef}
      role="group"
      data-slot="segmented-control"
      data-variant={variant}
      aria-label={ariaLabel}
      className={cn(
        'dk-seg w-fit',
        variant === 'solid' && 'dk-seg-solid',
        variant === 'page' && 'dk-seg-page',
        equal && 'dk-seg-equal',
        size === 'xs' && variant !== 'page' && 'dk-seg-xs',
        className,
      )}
    >
      <span
        ref={sliderRef}
        aria-hidden="true"
        data-animate="false"
        className="dk-seg-slider"
        style={{ opacity: 0 }}
      />
      {options.map((option) => {
        const active = option.value === value
        const Icon = option.icon
        return (
          <button
            key={option.value}
            ref={(node) => {
              if (node) {
                buttonRefs.current.set(option.value, node)
              } else {
                buttonRefs.current.delete(option.value)
              }
            }}
            type="button"
            disabled={disabled || option.disabled}
            aria-pressed={active}
            aria-label={
              option.count === undefined
                ? undefined
                : `${option.label} ${option.count}`
            }
            onClick={() => {
              if (disabled || option.disabled) return
              onValueChange(option.value)
            }}
            className="dk-seg-btn"
          >
            {Icon && (
              <Icon className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
            )}
            <span className="dk-seg-label" data-text={option.label}>
              {option.label}
            </span>
            {option.count !== undefined && (
              <span
                className={cn(
                  'dk-seg-count font-sans tabular-nums',
                  option.countTone === 'warning' &&
                    'rounded-full bg-[var(--status-limited-bg)] px-1.5 py-0.5 text-[11px] font-semibold text-[#7a4604] dark:text-[var(--status-limited)]',
                  option.countTone === 'danger' &&
                    'rounded-full bg-[var(--status-abnormal-bg)] px-1.5 py-0.5 text-[11px] font-semibold text-[#9c211b] dark:text-[var(--status-abnormal)]',
                )}
              >
                {option.count}
              </span>
            )}
          </button>
        )
      })}
    </div>
  )
}
